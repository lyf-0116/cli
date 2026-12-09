// Command ops-platform is the black-box acceptance scenario for the
// interrupt-and-finalization lifecycle of github.com/urfave/cli/v3.
//
// It models the ops dispatch interface that runs release/inspection
// subcommands in one process. Every finalization writes timestamped JSONL
// markers to the file named by OPS_TRACE so an external driver can stage
// SIGINT at the required points and count cleanup executions.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/urfave/cli/v3"
)

type ctxKey string

const (
	parentValueKey ctxKey = "parent-value"
	childValueKey  ctxKey = "child-value"
)

type tracer struct {
	mu    sync.Mutex
	file  *os.File
	start time.Time
	path  string
}

func newTracer(path string) *tracer {
	if path == "" {
		path = os.Getenv("OPS_TRACE")
	}
	if path == "" {
		return &tracer{start: time.Now()}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open trace %q: %v\n", path, err)
		os.Exit(2)
	}
	return &tracer{file: f, start: time.Now(), path: path}
}

func (t *tracer) Event(stage string, fields map[string]any) {
	if t == nil {
		return
	}
	ev := map[string]any{
		"ts_ns":     time.Now().UnixNano(),
		"uptime_ms": time.Since(t.start).Milliseconds(),
		"stage":     stage,
		"pid":       os.Getpid(),
	}
	for k, v := range fields {
		ev[k] = v
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	b = append(b, '\n')
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		_, _ = t.file.Write(b)
	} else {
		fmt.Fprint(os.Stdout, string(b))
	}
}

func ctxErrString(ctx context.Context) string {
	if ctx == nil || ctx.Err() == nil {
		return ""
	}
	return ctx.Err().Error()
}

func ctxValues(ctx context.Context) map[string]string {
	return map[string]string{
		"parent": fmt.Sprint(ctx.Value(parentValueKey)),
		"child":  fmt.Sprint(ctx.Value(childValueKey)),
	}
}

// newCleaner models the platform finalization: close connections, release
// leases, write the audit log and send alerts. The body (and therefore the
// run markers) executes exactly once even when both the manual old path and
// the framework After hook invoke the handle.
func newCleaner(tr *tracer, id string, hold time.Duration) *cli.CleanupOnce {
	return cli.NewCleanupOnce(func(ctx context.Context) error {
		tr.Event("cleanup-start", map[string]any{
			"cleanup": id,
			"ctx_err": ctxErrString(ctx),
			"values":  ctxValues(ctx),
		})
		if hold > 0 {
			time.Sleep(hold)
		}
		// The log write and alert send use the cleanup context; a canceled
		// context would make both fail in the buggy baseline.
		if err := ctx.Err(); err != nil {
			tr.Event("cleanup-failed", map[string]any{"cleanup": id, "ctx_err": err.Error()})
			return err
		}
		tr.Event("cleanup-done", map[string]any{
			"cleanup": id,
			"ctx_err": ctxErrString(ctx),
			"values":  ctxValues(ctx),
		})
		return nil
	})
}

func callCleanup(tr *tracer, id string, cleaner *cli.CleanupOnce, ctx context.Context, via string) {
	tr.Event("cleanup-call", map[string]any{"cleanup": id, "via": via})
	_ = cleaner.Run(ctx)
}

// injectParentValue is the root Before: the parent layer stashes a value that
// its own finalizer must still be able to read after the child swaps ctx.
func injectParentValue(tr *tracer) cli.BeforeFunc {
	return func(ctx context.Context, _ *cli.Command) (context.Context, error) {
		ctx = context.WithValue(ctx, parentValueKey, "parent-lease-owner")
		tr.Event("before-parent", map[string]any{"value": "parent-lease-owner"})
		return ctx, nil
	}
}

func injectChildValue(tr *tracer, name string) cli.BeforeFunc {
	return func(ctx context.Context, _ *cli.Command) (context.Context, error) {
		ctx = context.WithValue(ctx, childValueKey, "child-context-"+name)
		tr.Event("before-child", map[string]any{"cmd": name, "value": "child-context-" + name})
		return ctx, nil
	}
}

func waitForInterrupt(ctx context.Context, tr *tracer, stage string, fallback time.Duration) {
	timer := time.NewTimer(fallback)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		tr.Event(stage+"-stopped", map[string]any{"reason": "ctx-done", "ctx_err": ctxErrString(ctx)})
	case <-timer.C:
		tr.Event(stage+"-timeout", nil)
	}
}

func buildApp(tr *tracer) *cli.Command {
	rootCleaner := newCleaner(tr, "root", 0)
	releaseCleaner := newCleaner(tr, "release", 0)
	inspectCleaner := newCleaner(tr, "inspect", 0)
	precheckCleaner := newCleaner(tr, "precheck", 0)
	cleanupStageHold := time.Duration(envInt("OPS_CLEANUP_HOLD_MS", 60)) * time.Millisecond
	cleanupStageCleaner := newCleaner(tr, "cleanupstage", cleanupStageHold)

	legacy := func(id string, fail bool) *cli.Command {
		cleaner := newCleaner(tr, id, 0)
		return &cli.Command{
			Name:  id,
			Usage: "old-path command that invokes finalization manually",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "fail", Usage: "return a business error after manual cleanup"},
			},
			Before: injectChildValue(tr, id),
			Action: func(ctx context.Context, cmd *cli.Command) error {
				// Old path: the action itself owns and calls cleanup, e.g. a
				// defer right after acquiring connections/leases.
				defer callCleanup(tr, id, cleaner, ctx, "manual-defer")
				tr.Event("legacy-action", map[string]any{"cmd": id, "fail": fail || cmd.Bool("fail")})
				if fail || cmd.Bool("fail") {
					return fmt.Errorf("%s business failure", id)
				}
				return nil
			},
		}
	}

	trapCleaner := newCleaner(tr, "trap-old-unified", 0)

	return &cli.Command{
		Name:                  "ops-platform",
		Usage:                 "ops dispatch platform (release/inspect)",
		EnableShellCompletion: true,
		Writer:                os.Stdout,
		ErrWriter:             os.Stderr,
		Before:                injectParentValue(tr),
		After: func(ctx context.Context, _ *cli.Command) error {
			callCleanup(tr, "root", rootCleaner, ctx, "root-after")
			return nil
		},
		ShellComplete: func(_ context.Context, _ *cli.Command) {
			tr.Event("completion-ran", nil)
		},
		Commands: []*cli.Command{
			{
				Name:  "release",
				Usage: "run a long release rollout",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "channel", Required: true, Usage: "release channel"},
				},
				Before: injectChildValue(tr, "release"),
				After: func(ctx context.Context, _ *cli.Command) error {
					callCleanup(tr, "release", releaseCleaner, ctx, "after")
					return nil
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					tr.Event("action-started", map[string]any{"cmd": "release", "channel": cmd.String("channel")})
					waitForInterrupt(ctx, tr, "release-action", 20*time.Second)
					if err := ctx.Err(); err != nil {
						return err
					}
					tr.Event("action-done", map[string]any{"cmd": "release"})
					return nil
				},
			},
			{
				Name:  "inspect",
				Usage: "run a read-only inspection",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "outcome", Value: "success", Usage: "success|error|exit"},
					&cli.IntFlag{Name: "exit-code", Value: 7, Usage: "exit code for outcome=exit"},
				},
				Before: injectChildValue(tr, "inspect"),
				After: func(ctx context.Context, _ *cli.Command) error {
					callCleanup(tr, "inspect", inspectCleaner, ctx, "after")
					return nil
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					outcome := cmd.String("outcome")
					tr.Event("action-started", map[string]any{"cmd": "inspect", "outcome": outcome})
					switch outcome {
					case "error":
						return errors.New("inspect business failure: survey target unreachable")
					case "exit":
						return cli.Exit(fmt.Sprintf("inspect coded failure (code %d)", cmd.Int("exit-code")), cmd.Int("exit-code"))
					default:
						tr.Event("action-done", map[string]any{"cmd": "inspect"})
						return nil
					}
				},
			},
			{
				// Interrupt lands before required-flag validation: the
				// blocking Before sits in the pre-required stage.
				Name:  "precheck",
				Usage: "stage: interrupt before required checks",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "token", Required: true, Usage: "required precheck token"},
				},
				Before: func(ctx context.Context, c *cli.Command) (context.Context, error) {
					ctx, err := injectChildValue(tr, "precheck")(ctx, c)
					if err != nil {
						return ctx, err
					}
					tr.Event("stage-before-required", map[string]any{"cmd": "precheck"})
					waitForInterrupt(ctx, tr, "precheck", 15*time.Second)
					return ctx, ctx.Err()
				},
				After: func(ctx context.Context, _ *cli.Command) error {
					callCleanup(tr, "precheck", precheckCleaner, ctx, "after")
					return nil
				},
				Action: func(context.Context, *cli.Command) error {
					tr.Event("ACTION_RAN_AFTER_INTERRUPT", map[string]any{"cmd": "precheck"})
					return nil
				},
			},
			{
				// Interrupt lands while the finalizer is running.
				Name:   "cleanupstage",
				Usage:  "stage: interrupt during cleanup",
				Before: injectChildValue(tr, "cleanupstage"),
				After: func(ctx context.Context, _ *cli.Command) error {
					callCleanup(tr, "cleanupstage", cleanupStageCleaner, ctx, "after")
					return nil
				},
				Action: func(context.Context, *cli.Command) error {
					tr.Event("action-done", map[string]any{"cmd": "cleanupstage"})
					return nil
				},
			},
			// Old-path batch: manual cleanup only, no framework After.
			legacy("legacy-release", false),
			legacy("legacy-inspect", false),
			legacy("legacy-audit", true),
			// Trap: the same idempotent cleanup is called manually AND via
			// the unified After hook; it must release exactly once.
			{
				Name:   "trap-old-unified",
				Usage:  "same cleanup on manual old path and unified After",
				Before: injectChildValue(tr, "trap-old-unified"),
				After: func(ctx context.Context, _ *cli.Command) error {
					callCleanup(tr, "trap-old-unified", trapCleaner, ctx, "after")
					return nil
				},
				Action: func(ctx context.Context, _ *cli.Command) error {
					defer callCleanup(tr, "trap-old-unified", trapCleaner, ctx, "manual-defer")
					tr.Event("trap-action", nil)
					return nil
				},
			},
		},
	}
}

func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	var n int
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
		return def
	}
	return n
}

func main() {
	tr := newTracer(os.Getenv("OPS_TRACE"))
	app := buildApp(tr)

	err := app.Run(context.Background(), os.Args)
	if err != nil {
		if errors.Is(err, cli.ErrInterrupted) {
			tr.Event("process-exit", map[string]any{"code": 130, "reason": "interrupted"})
			_ = tr.file.Sync()
			os.Exit(130)
		}
		var exitCoder cli.ExitCoder
		if errors.As(err, &exitCoder) {
			// The library normally already dispatched ExitCoder through its
			// default handler (and exited); this keeps the mapping explicit
			// for custom Run embeddings.
			cli.HandleExitCoder(err)
			return
		}
		tr.Event("process-exit", map[string]any{"code": 1, "error": err.Error()})
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	tr.Event("process-exit", map[string]any{"code": 0})
}
