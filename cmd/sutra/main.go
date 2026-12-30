// Command sutra is the one Sutra binary.
//
//	sutra server    run the server (applies migrations first)
//	sutra migrate   apply database migrations and exit
//	sutra verify-payloads [-ns NAME] [-json] [-concurrency N]
//	                list stored payload references whose GCS object is missing (after a restore)
//	sutra version
//	sutra help | -h | --help
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // timezone data for schedules, so the binary works on images without tzdata

	"github.com/debrajrout/sutra/internal/config"
	"github.com/debrajrout/sutra/internal/payload"
	"github.com/debrajrout/sutra/internal/payloadgc"
	"github.com/debrajrout/sutra/internal/server"
	"github.com/debrajrout/sutra/internal/store"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "help", "-h", "--help":
		usage(os.Stdout)
		return
	case "version":
		fmt.Println(version)
		return
	case "server", "migrate", "verify-payloads":
		// These commands need the server configuration below.
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage(os.Stderr)
		os.Exit(2)
	}
	verifyOpts := parseArgs(os.Args[1], os.Args[2:])
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(2)
	}
	log := newLogger(cfg.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch os.Args[1] {
	case "server":
		warnUnknownSettings(log)
		server.Version = version
		err = server.Run(ctx, cfg, log)
	case "migrate":
		err = migrate(ctx, cfg, log)
	case "verify-payloads":
		var res *payloadgc.VerifyResult
		res, err = verifyPayloads(ctx, cfg, verifyOpts)
		if err == nil {
			if code := verifyExitCode(res); code != 0 {
				os.Exit(code)
			}
		}
	}
	if err != nil {
		log.Error("exit", "error", err)
		os.Exit(1)
	}
}

func migrate(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	db, err := store.Open(ctx, cfg.DatabaseURL, 2, cfg.DBNamespaceLockMaxConns)
	if err != nil {
		return err
	}
	defer db.Close()
	applied, err := db.MigrateWith(ctx, store.MigrateOptions{Log: log})
	if err != nil {
		return err
	}
	log.Info("migrations applied", "count", len(applied), "versions", applied)
	return nil
}

// warnUnknownSettings logs names only: a misspelled variable may hold a key.
func warnUnknownSettings(log *slog.Logger) {
	names := os.Environ()
	for i, v := range names {
		names[i], _, _ = strings.Cut(v, "=")
	}
	for _, warning := range config.UnknownSettings(names) {
		log.Warn(warning)
	}
}

func newLogger(level string) *slog.Logger {
	var l slog.Level
	_ = l.UnmarshalText([]byte(level))
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: l}))
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `usage: sutra <command> [options]

commands:
  server                                               Run the server (applies migrations first).
  migrate                                              Apply database migrations and exit.
  verify-payloads [-ns NAME] [-json] [-concurrency N]     Check for missing stored payload objects.
  version                                              Print the Sutra version.
  help | -h | --help                                    Show this help.`)
}

type verifyOptions struct {
	ns          string
	asJSON      bool
	concurrency int
}

// parseArgs handles everything after the command name. It runs before the settings are
// loaded, and exits for help or for an argument the command does not take.
func parseArgs(command string, args []string) (opts verifyOptions) {
	fs := flag.NewFlagSet("sutra "+command, flag.ExitOnError)
	if command == "verify-payloads" {
		fs.StringVar(&opts.ns, "ns", "", "only this namespace (default: all)")
		fs.BoolVar(&opts.asJSON, "json", false, "print the result as JSON")
		fs.IntVar(&opts.concurrency, "concurrency", 16, "object checks at once")
	}
	fs.Parse(args) //nolint:errcheck // ExitOnError
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "unexpected argument %q\n", fs.Arg(0))
		fs.Usage()
		os.Exit(2)
	}
	return opts
}

// verifyPayloads checks that every stored payload reference has its GCS object
// (docs/guides/restore-runbook.md). It only reads.
func verifyPayloads(ctx context.Context, cfg config.Config, opts verifyOptions) (*payloadgc.VerifyResult, error) {
	if cfg.GCSBucket == "" {
		return nil, fmt.Errorf("SUTRA_GCS_BUCKET is not set: there are no payload objects to check")
	}
	db, err := store.Open(ctx, cfg.DatabaseURL, int32(opts.concurrency+2), cfg.DBNamespaceLockMaxConns)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	payloads, err := payload.New(ctx, cfg.GCSBucket, cfg.PayloadInlineMax, cfg.PayloadMax)
	if err != nil {
		return nil, err
	}
	payloads.Compress = cfg.PayloadCompression == payload.CompressionZstd
	defer payloads.Close()
	res, err := payloadgc.Verify(ctx, db, payloads, opts.ns, opts.concurrency, func(r payloadgc.VerifyResult) {
		if !opts.asJSON {
			fmt.Fprintf(os.Stderr, "... %d references, %d objects checked, %d missing\n", r.Refs, r.Objects, len(r.Missing))
		}
	})
	if err != nil {
		return nil, err
	}
	if res.Errors > 0 {
		fmt.Fprintf(os.Stderr, "%d objects could not be checked; the first error: %s\n", res.Errors, res.FirstError)
	}
	if opts.asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return res, enc.Encode(res)
	}
	for _, m := range res.Missing {
		fmt.Printf("MISSING ns=%s workflow=%s run=%s at=%s object=%s\n", m.NS, m.WorkflowID, m.RunID, m.Where, m.Object)
	}
	fmt.Printf("checked %d references (%d objects) in %s: %d missing, %d could not be checked\n",
		res.Refs, res.Objects, res.Duration.Round(time.Millisecond), len(res.Missing), res.Errors)
	return res, nil
}

// verifyExitCode is the exit code for a finished check: 1 if objects are missing, 2 if
// none are but some could not be checked, 0 if every reference resolves.
func verifyExitCode(res *payloadgc.VerifyResult) int {
	switch {
	case len(res.Missing) > 0:
		return 1
	case res.Errors > 0:
		return 2
	}
	return 0
}
