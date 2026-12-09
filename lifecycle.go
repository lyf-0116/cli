package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"time"
)

// ErrInterrupted is returned by a command run that was stopped by a
// termination signal (SIGINT/SIGTERM). It is a plain error so the existing
// exit-code mapping for ExitCoder values is untouched: an action that maps
// the cancellation to its own ExitCoder still wins.
var ErrInterrupted = errors.New("cli: command run interrupted by signal")

// runLifecycle coordinates a single outermost [Command.Run] invocation.
//
// The signal context is derived from the caller context and is canceled as
// soon as a termination signal is delivered, so long-running actions that
// select on ctx.Done return promptly. The interrupted flag is tracked
// separately from context cancellation: a test timeout or a caller-canceled
// context must not be mistaken for an operator interrupt.
type runLifecycle struct {
	sigCtx context.Context
	cancel context.CancelFunc

	signals   chan os.Signal
	done      chan struct{}
	closeOnce sync.Once

	interrupted  atomic.Bool
	signalAtNano atomic.Int64
}

func newRunLifecycle(parent context.Context) *runLifecycle {
	if parent == nil {
		parent = context.Background()
	}

	lc := &runLifecycle{
		signals: make(chan os.Signal, 1),
		done:    make(chan struct{}),
	}
	lc.sigCtx, lc.cancel = context.WithCancel(parent)

	signal.Notify(lc.signals, terminationSignals()...)
	go lc.watchSignals()

	return lc
}

func (lc *runLifecycle) watchSignals() {
	select {
	case sig := <-lc.signals:
		lc.signalAtNano.Store(time.Now().UnixNano())
		lc.interrupted.Store(true)
		lc.cancel()
		tracef("received termination signal %v; canceling run context", sig)

		// Keep absorbing further signals until the run tears the watcher
		// down, so a burst of Ctrl-C does not block the signal channel.
		for {
			select {
			case <-lc.signals:
			case <-lc.done:
				return
			}
		}
	case <-lc.done:
	}
}

// Context is the context handed to the command chain: it is canceled when a
// termination signal arrives (or when the caller context is canceled).
func (lc *runLifecycle) Context() context.Context {
	if lc == nil {
		return context.Background()
	}
	return lc.sigCtx
}

// Interrupted reports whether a termination signal was delivered to this run.
func (lc *runLifecycle) Interrupted() bool {
	return lc != nil && lc.interrupted.Load()
}

// SignalAt returns the wall-clock time (Unix nanoseconds) of the first
// received signal, or zero when no signal arrived.
func (lc *runLifecycle) SignalAt() time.Time {
	if lc == nil {
		return time.Time{}
	}
	if nano := lc.signalAtNano.Load(); nano != 0 {
		return time.Unix(0, nano)
	}
	return time.Time{}
}

// Close unregisters the signal channel and stops the watcher. It is safe to
// call more than once.
func (lc *runLifecycle) Close() {
	if lc == nil {
		return
	}
	lc.closeOnce.Do(func() {
		signal.Stop(lc.signals)
		close(lc.done)
		lc.cancel()
	})
}

// interruptError returns [ErrInterrupted] when a signal has stopped the run
// at a stage boundary. Without this check the pipeline would keep walking
// into required-flag/argument validation and report usage errors whose exit
// code would mask the interruption.
func (lc *runLifecycle) interruptError() error {
	if lc.Interrupted() {
		return fmt.Errorf("%w", ErrInterrupted)
	}
	return nil
}

// normalizeTerminalError decides the error returned to the caller after the
// chain unwound and every finalizer ran. Explicit exit codes are preserved;
// cancellation caused by the signal is reported as [ErrInterrupted]; other
// business errors are left untouched so the action's own result stands.
func (lc *runLifecycle) normalizeTerminalError(err error) error {
	if !lc.Interrupted() {
		return err
	}
	if err == nil {
		return ErrInterrupted
	}

	var exitCoder ExitCoder
	if errors.As(err, &exitCoder) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrInterrupted, err)
	}
	return err
}

// cleanupContext returns a context that keeps every value reachable from ctx
// (including values added by nested commands) but is never canceled and has
// no deadline. Finalizers such as Command.After must keep writing logs,
// closing connections and sending alerts after the run context was canceled
// by an interrupt or a failed stage.
func cleanupContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return context.WithoutCancel(ctx)
}

// CleanupFunc is a finalization action: closing connections, releasing
// leases, flushing logs or sending alerts.
type CleanupFunc func(context.Context) error

// CleanupOnce wraps a [CleanupFunc] so its body executes at most once per
// CleanupOnce value.
//
// It is the dedup primitive for deployments that migrated a manually invoked
// cleanup (for example a defer inside an Action) onto the framework's unified
// finalization hook: calling Run from both paths still releases every
// resource exactly once. The function always receives the cancellation-free
// cleanup context (see [cleanupContext]), so logging and alerting keep working
// after an interrupt.
type CleanupOnce struct {
	once sync.Once
	fn   CleanupFunc
	err  error
}

// NewCleanupOnce wraps fn for exactly-once execution.
func NewCleanupOnce(fn CleanupFunc) *CleanupOnce {
	return &CleanupOnce{fn: fn}
}

// Run executes the wrapped cleanup on the first call and returns its error.
// Subsequent calls are no-ops and return the error from the first execution.
func (c *CleanupOnce) Run(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.once.Do(func() {
		c.err = c.fn(cleanupContext(ctx))
	})
	return c.err
}
