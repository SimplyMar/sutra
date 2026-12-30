package payloadgc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/debrajrout/sutra/internal/metrics"
	"github.com/debrajrout/sutra/internal/payload"
	"github.com/debrajrout/sutra/internal/safego"
	"github.com/debrajrout/sutra/internal/store"
)

// ---- verify: which stored references point at objects that are missing ----

// Exister checks objects (payload.Store in production).
type Exister interface {
	Exists(ctx context.Context, name string) (bool, error)
}

// VerifyResult is the outcome of Verify.
type VerifyResult struct {
	Refs       int64                 // references checked
	Objects    int64                 // distinct objects checked
	Missing    []store.PayloadRefRow // references whose object does not exist, by run
	Errors     int64                 // objects that could not be checked (kept out of Missing)
	FirstError string                `json:",omitempty"` // why the first of them could not be checked
	Duration   time.Duration
}

// Verify walks every payload reference of ns ("" = all namespaces) straight from the
// tables and checks that its object exists. Use it after a database restore
// (docs/guides/restore-runbook.md). It only reads.
func Verify(ctx context.Context, db *store.DB, objs Exister, ns string, concurrency int, progress func(VerifyResult)) (*VerifyResult, error) {
	began := time.Now()
	res := &VerifyResult{}
	checked := map[string]bool{} // object -> exists (one check per object)
	concurrency = max(concurrency, 1)
	check := func(refs []store.PayloadRefRow) error {
		var todo []string
		for _, r := range refs {
			if _, ok := checked[r.Object]; !ok {
				checked[r.Object] = false
				todo = append(todo, r.Object)
			}
		}
		var mu sync.Mutex
		var firstErr error
		sem := make(chan struct{}, concurrency)
		var wg sync.WaitGroup
		for _, name := range todo {
			wg.Add(1)
			sem <- struct{}{}
			safego.Go("payload-verify-check", func() { // bounded by sem; one metadata read each
				defer wg.Done()
				defer func() { <-sem }()
				ok, err := objs.Exists(ctx, name)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					if res.Errors == 0 {
						res.FirstError = fmt.Sprintf("%s: %v", name, err)
					}
					res.Errors++
					checked[name] = true // unknown: not reported as missing
					if firstErr == nil && ctx.Err() != nil {
						firstErr = ctx.Err()
					}
					return
				}
				checked[name] = ok
			})
		}
		wg.Wait()
		if firstErr != nil {
			return firstErr
		}
		res.Objects += int64(len(todo))
		for _, r := range refs {
			res.Refs++
			if !checked[r.Object] {
				res.Missing = append(res.Missing, r)
			}
		}
		return nil
	}
	cursor := ""
	for {
		refs, next, err := db.ScanPayloadRefs(ctx, ns, cursor, 500)
		if err != nil {
			return res, err
		}
		if err := check(refs); err != nil {
			return res, err
		}
		if next == "" {
			break
		}
		cursor = next
		if progress != nil {
			progress(*res)
		}
		if len(checked) > 1_000_000 { // bound memory on huge databases: forget objects already checked
			checked = map[string]bool{}
		}
	}
	bulk, err := db.BulkPayloadRefs(ctx, ns)
	if err != nil {
		return res, err
	}
	if err := check(bulk); err != nil {
		return res, err
	}
	res.Duration = time.Since(began)
	return res, nil
}

// ---- periodic check: GCS soft delete vs. the database restore window ----

// SoftDeleteReader reads the bucket's soft-delete retention.
type SoftDeleteReader interface {
	SoftDeleteRetention(ctx context.Context) (time.Duration, error)
}

// WatchSoftDelete checks the bucket immediately and hourly until shutdown.
func WatchSoftDelete(ctx context.Context, b SoftDeleteReader, pitr time.Duration, log *slog.Logger) {
	var last softDeleteStatus
	if pitr <= 0 {
		metrics.PayloadSoftDeleteShort.Set(0)
		return
	}
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for ctx.Err() == nil {
		last.check(ctx, b, pitr, log)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Distinguish a missing permission from a transient read failure.
type softDeleteStatus struct {
	checked   bool
	retention time.Duration
	denied    bool
}

// check compares the bucket's soft-delete retention with the database's
// point-in-time-recovery window. After a restore to time T, objects deleted after T
// (by namespace deletion, or by hand) can only be brought back from soft delete, so
// the retention should be at least the restore window. Only logs when the result changes.
// Returns the retention (-1 if unknown).
func (last *softDeleteStatus) check(ctx context.Context, b SoftDeleteReader, pitr time.Duration, log *slog.Logger) time.Duration {
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ret, err := b.SoftDeleteRetention(readCtx)
	if ctx.Err() != nil {
		return -1
	}
	if err != nil {
		ret = -1
	}
	next := softDeleteStatus{checked: true, retention: ret, denied: errors.Is(err, payload.ErrNoBucketAccess)}
	if next == *last {
		return ret
	}
	*last = next
	if err != nil {
		metrics.PayloadSoftDeleteRetention.Set(-1)
		metrics.PayloadSoftDeleteShort.Set(1)
		msg := "could not read the payload bucket's soft-delete policy; check it by hand (docs/guides/restore-runbook.md)"
		if next.denied {
			msg = "the server may not read the payload bucket's settings (storage.buckets.get), so its soft-delete retention is unknown; check it by hand (docs/guides/restore-runbook.md)"
		}
		log.Warn(msg, "error", err, "pitr_window", pitr)
		return -1
	}
	metrics.PayloadSoftDeleteRetention.Set(ret.Seconds())
	if ret < pitr {
		metrics.PayloadSoftDeleteShort.Set(1)
		log.Warn("the payload bucket's soft-delete retention is shorter than the database restore window: after a restore, objects deleted since the restore point may be gone for good (docs/guides/restore-runbook.md)",
			"soft_delete_retention", ret, "pitr_window", pitr)
		return ret
	}
	metrics.PayloadSoftDeleteShort.Set(0)
	log.Info("payload bucket soft-delete retention covers the restore window", "soft_delete_retention", ret, "pitr_window", pitr)
	return ret
}
