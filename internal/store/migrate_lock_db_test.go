package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// A migration that needs a lock held by a long open transaction must not hold every
// writer of that table behind it in the lock queue: each attempt gives up after
// lock_timeout (releasing the queue) and retries, and the migration completes once
// the long transaction ends. (Mutation check: with a lock timeout of an hour, the
// writers wait for the whole long transaction and this test fails.)
func TestMigrationLockTimeoutRetriesDB(t *testing.T) {
	db := openTestDB(t, "store")
	ctx := context.Background()
	exec(t, db, `DROP TABLE IF EXISTS mig_lock_t, mig_lock_done`)
	exec(t, db, `CREATE TABLE mig_lock_t (id int)`)
	exec(t, db, `DELETE FROM schema_migrations WHERE version LIKE '9001_%'`)
	t.Cleanup(func() {
		exec(t, db, `DROP TABLE IF EXISTS mig_lock_t, mig_lock_done`)
		exec(t, db, `DELETE FROM schema_migrations WHERE version LIKE '9001_%'`)
	})

	// The long transaction: holds ROW EXCLUSIVE on mig_lock_t (an uncommitted insert).
	long, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer long.Rollback(ctx) //nolint:errcheck
	if _, err := long.Exec(ctx, `INSERT INTO mig_lock_t VALUES (0)`); err != nil {
		t.Fatal(err)
	}

	const lockTimeout = 200 * time.Millisecond
	files := fstest.MapFS{"9001_lock_test.sql": {Data: []byte(
		"LOCK TABLE mig_lock_t IN SHARE ROW EXCLUSIVE MODE;\nCREATE TABLE mig_lock_done (x int);\n")}}
	var logs lockedBuffer
	opts := MigrateOptions{LockTimeout: lockTimeout, Attempts: 100, Backoff: 50 * time.Millisecond,
		Log: slog.New(slog.NewTextHandler(&logs, nil))}
	migDone := make(chan error, 1)
	go func() { _, err := db.migrateFrom(ctx, files, opts); migDone <- err }()

	// Writers arrive for 2 seconds while the long transaction stays open.
	time.Sleep(50 * time.Millisecond)
	var worst time.Duration
	writes := 0
	for start := time.Now(); time.Since(start) < 2*time.Second; {
		t0 := time.Now()
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := db.Pool.Exec(wctx, `INSERT INTO mig_lock_t VALUES (1)`)
		cancel()
		if err != nil {
			t.Fatalf("writer: %v", err)
		}
		worst = max(worst, time.Since(t0))
		writes++
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case err := <-migDone:
		t.Fatalf("migration finished while the long transaction was open: %v", err)
	default:
	}
	if err := long.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-migDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("migration did not finish after the long transaction ended")
	}
	retries := strings.Count(logs.String(), "retrying")
	t.Logf("%d writes during the wait, slowest %s (lock timeout %s); migration retried %d times", writes, worst, lockTimeout, retries)
	if worst > lockTimeout+400*time.Millisecond {
		t.Fatalf("a writer waited %s behind the migration (lock timeout %s)", worst, lockTimeout)
	}
	if retries < 2 {
		t.Fatalf("want the migration to time out and retry while the long transaction was open, got %d retries", retries)
	}
	var applied bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = '9001_lock_test')
		AND to_regclass('mig_lock_done') IS NOT NULL`).Scan(&applied); err != nil || !applied {
		t.Fatalf("migration not applied: %v %v", applied, err)
	}
}

// When the lock never comes within the attempts, the migration fails with the lock
// error (the server's startup retry then tries again later) and applies nothing.
func TestMigrationLockGivesUpAfterAttemptsDB(t *testing.T) {
	db := openTestDB(t, "store")
	ctx := context.Background()
	exec(t, db, `DROP TABLE IF EXISTS mig_lock_t2, mig_lock_done2`)
	exec(t, db, `CREATE TABLE mig_lock_t2 (id int)`)
	t.Cleanup(func() {
		exec(t, db, `DROP TABLE IF EXISTS mig_lock_t2, mig_lock_done2`)
		exec(t, db, `DELETE FROM schema_migrations WHERE version LIKE '9002_%'`)
	})
	long, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer long.Rollback(ctx) //nolint:errcheck
	if _, err := long.Exec(ctx, `INSERT INTO mig_lock_t2 VALUES (0)`); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{"9002_lock_test.sql": {Data: []byte(
		"LOCK TABLE mig_lock_t2 IN SHARE ROW EXCLUSIVE MODE;\nCREATE TABLE mig_lock_done2 (x int);\n")}}
	_, err = db.migrateFrom(ctx, files, MigrateOptions{LockTimeout: 100 * time.Millisecond, Attempts: 3, Backoff: 10 * time.Millisecond})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" || !strings.Contains(err.Error(), "attempt 3 of 3") {
		t.Fatalf("want lock_not_available after 3 attempts, got %v", err)
	}
	var exists bool
	db.Pool.QueryRow(ctx, `SELECT to_regclass('mig_lock_done2') IS NOT NULL OR EXISTS (SELECT 1 FROM schema_migrations WHERE version = '9002_lock_test')`).Scan(&exists) //nolint:errcheck
	if exists {
		t.Fatal("a failed migration left changes behind")
	}
}

// An operator can follow a long upgrade in the log: which migration runs, how long each one took,
// and that a server waits for another one.
func TestMigrationLogDB(t *testing.T) {
	db := openTestDB(t, "store")
	ctx := context.Background()
	clean := func() {
		exec(t, db, `DROP TABLE IF EXISTS mig_log_t`)
		exec(t, db, `DELETE FROM schema_migrations WHERE version LIKE '9003_%'`)
	}
	clean()
	t.Cleanup(clean)
	files := fstest.MapFS{
		"9003_a_table.sql": {Data: []byte("CREATE TABLE mig_log_t (id int);\n")},
		"9003_b_index.sql": {Data: []byte(noTransaction + "\nCREATE INDEX CONCURRENTLY IF NOT EXISTS mig_log_i ON mig_log_t (id);\n")},
		"9003_c_fails.sql": {Data: []byte("SELECT no_such_column FROM mig_log_t;\n")},
	}
	// The messages in order, each with its migration.
	migrate := func(log *lockedBuffer) ([]string, error) {
		_, err := db.migrateFrom(ctx, files, MigrateOptions{Log: slog.New(slog.NewJSONHandler(log, nil))})
		return migrationLines(t, log), err
	}

	var logs lockedBuffer
	got, err := migrate(&logs)
	want := []string{
		"migration started 9003_a_table.sql", "migration finished 9003_a_table.sql",
		"migration started 9003_b_index.sql", "migration finished 9003_b_index.sql",
		"migration started 9003_c_fails.sql",
	}
	if err == nil || !strings.Contains(err.Error(), "9003_c_fails.sql") || !slices.Equal(got, want) {
		t.Fatalf("got %q, %v", got, err)
	}
	if strings.Count(logs.String(), `"took":`) != 2 {
		t.Errorf("want the time of both finished migrations: %s", logs.String())
	}

	// Nothing to apply: nothing to say.
	delete(files, "9003_c_fails.sql")
	if got, err := migrate(&lockedBuffer{}); err != nil || len(got) != 0 {
		t.Fatalf("got %q, %v", got, err)
	}

	// Another server holds the migration lock.
	other, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	if _, err := other.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrateLockID); err != nil {
		t.Fatal(err)
	}
	unlock := sync.OnceFunc(func() { other.Exec(ctx, `SELECT pg_advisory_unlock($1)`, migrateLockID) }) //nolint:errcheck
	defer unlock()
	var waiting lockedBuffer
	done := make(chan error, 1)
	go func() {
		_, err := db.migrateFrom(ctx, files, MigrateOptions{Log: slog.New(slog.NewJSONHandler(&waiting, nil))})
		done <- err
	}()
	for start := time.Now(); !strings.Contains(waiting.String(), "another server is running migrations"); {
		if time.Since(start) > 10*time.Second {
			t.Fatal("no message about the wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("did not wait for the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting after the lock was released")
	}
	// The lock was given back, so the next server does not wait.
	if got, err := migrate(&lockedBuffer{}); err != nil || len(got) != 0 {
		t.Fatalf("got %q, %v", got, err)
	}
}

// Two servers start together during an upgrade that builds an index concurrently. The one that
// waits for the migration lock must not hold up that build, or Postgres ends one of them.
func TestMigrationWaitDoesNotDeadlockDB(t *testing.T) {
	db := openTestDB(t, "store")
	ctx := context.Background()
	clean := func() {
		exec(t, db, `DROP TABLE IF EXISTS mig_wait_t`)
		exec(t, db, `DELETE FROM schema_migrations WHERE version LIKE '9004_%'`)
	}
	clean()
	t.Cleanup(clean)
	files := fstest.MapFS{
		"9004_a_table.sql": {Data: []byte("CREATE TABLE mig_wait_t (id int);\nSELECT pg_sleep(1);\n")},
		"9004_b_index.sql": {Data: []byte(noTransaction + "\nCREATE INDEX CONCURRENTLY IF NOT EXISTS mig_wait_i ON mig_wait_t (id);\n")},
	}
	type result struct {
		applied []string
		err     error
	}
	migrate := func(log *lockedBuffer) <-chan result {
		done := make(chan result, 1)
		go func() {
			applied, err := db.migrateFrom(ctx, files, MigrateOptions{Log: slog.New(slog.NewJSONHandler(log, nil))})
			done <- result{applied, err}
		}()
		return done
	}
	var first, second lockedBuffer
	migrating := migrate(&first)
	for start := time.Now(); !strings.Contains(first.String(), "migration started"); time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("the first server did not start to migrate")
		}
	}
	waiting := migrate(&second)
	if r := <-migrating; r.err != nil || len(r.applied) != 2 {
		t.Errorf("the server that migrates: applied %q, %v", r.applied, r.err)
	}
	if r := <-waiting; r.err != nil || len(r.applied) != 0 {
		t.Errorf("the server that waits: applied %q, %v", r.applied, r.err)
	}
	if n := strings.Count(second.String(), "another server is running migrations"); n != 1 {
		t.Errorf("want one line about the wait, got %d: %s", n, second.String())
	}
}

func migrationLines(t *testing.T, log *lockedBuffer) []string {
	t.Helper()
	var lines []string
	for line := range strings.Lines(log.String()) {
		var entry struct{ Msg, Migration string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, strings.TrimSpace(entry.Msg+" "+entry.Migration))
	}
	return lines
}

// A failed concurrent build leaves an invalid index. A different schema may
// already have a healthy index with the same name, earlier on search_path.
func TestMigrationIndexRecoveryDB(t *testing.T) {
	db := openTestDB(t, "store")
	ctx := context.Background()
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	run := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	run("CREATE SCHEMA mig_other")
	defer run("DROP SCHEMA mig_other CASCADE")
	run("CREATE TABLE mig_other.unrelated (id int)")
	run("CREATE INDEX mig_shared ON mig_other.unrelated (id)")
	run("CREATE TABLE public.mig_target (id int)")
	defer run("DROP TABLE public.mig_target")
	run("SET search_path TO mig_other, public")
	defer run("RESET search_path")
	run("INSERT INTO mig_target VALUES (1), (1)")
	const stmt = "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS mig_shared ON mig_target (id);"
	var pgErr *pgconn.PgError
	if _, err := conn.Exec(ctx, stmt); !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("expected unique violation during index creation, got %v", err)
	}
	run("TRUNCATE mig_target")
	for range 2 {
		if err := applyWithoutTransaction(ctx, conn, "test.sql", stmt); err != nil {
			t.Fatal(err)
		}
		var valid int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_index
		WHERE indexrelid IN (to_regclass('mig_other.mig_shared'), to_regclass('public.mig_shared'))
		AND indisvalid`).Scan(&valid); err != nil {
			t.Fatal(err)
		}
		if valid != 2 {
			t.Fatalf("expected both indexes to be valid after retry, got %d", valid)
		}
	}
}
