//go:build !windows

package cli

import (
	"context"
	"io"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestRun_SIGINTStopsBeforeRequiredChecksAndRunsAfterOnce delivers a real
// SIGINT to the test process while a Before hook is parked in the
// pre-required-check stage. The library-owned signal handling must cancel
// the run, short-circuit the pipeline, run After exactly once with a live
// cleanup context, and surface ErrInterrupted.
func TestRun_SIGINTStopsBeforeRequiredChecksAndRunsAfterOnce(t *testing.T) {
	var afterCalls int
	entered := make(chan struct{})

	cmd := &Command{
		Name:      "precheck",
		Writer:    io.Discard,
		ErrWriter: io.Discard,
		Flags: []Flag{
			&StringFlag{Name: "token", Required: true},
		},
		Before: func(ctx context.Context, _ *Command) (context.Context, error) {
			close(entered)
			<-ctx.Done()
			return ctx, ctx.Err()
		},
		After: func(ctx context.Context, _ *Command) error {
			afterCalls++
			require.NoError(t, ctx.Err(), "After context must not be canceled")
			return nil
		},
		Action: func(context.Context, *Command) error {
			t.Error("Action must not run after an interrupt before required checks")
			return nil
		},
	}

	runErr := make(chan error, 1)
	go func() {
		runErr <- cmd.Run(context.Background(), []string{"testprog", "--token", "abc"})
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Before hook never reached")
	}
	// Let the hook park on ctx.Done before delivering the signal.
	time.Sleep(50 * time.Millisecond)

	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGINT))

	select {
	case err := <-runErr:
		require.ErrorIs(t, err, ErrInterrupted)
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return promptly after SIGINT")
	}
	require.Equal(t, 1, afterCalls)
}

// TestRun_SIGINTDuringActionRunsParentAndChildAfter covers the nested chain:
// the signal lands inside the long Action; both the child and parent After
// finalizers run once and the parent cleanup still sees the child-stashed
// value on a non-canceled context.
func TestRun_SIGINTDuringActionRunsParentAndChildAfter(t *testing.T) {
	type ctxKey string
	const childKey ctxKey = "child-value"

	var parentAfterCalls, childAfterCalls int
	var parentSawChild string
	var parentCtxErr, childCtxErr error
	actionStarted := make(chan struct{})

	cmd := &Command{
		Name:      "root",
		Writer:    io.Discard,
		ErrWriter: io.Discard,
		After: func(ctx context.Context, _ *Command) error {
			parentAfterCalls++
			parentCtxErr = ctx.Err()
			parentSawChild, _ = ctx.Value(childKey).(string)
			return nil
		},
		Commands: []*Command{
			{
				Name: "release",
				Before: func(ctx context.Context, _ *Command) (context.Context, error) {
					return context.WithValue(ctx, childKey, "child-stashed"), nil
				},
				Action: func(ctx context.Context, _ *Command) error {
					close(actionStarted)
					<-ctx.Done()
					return ctx.Err()
				},
				After: func(ctx context.Context, _ *Command) error {
					childAfterCalls++
					childCtxErr = ctx.Err()
					return nil
				},
				Writer:    io.Discard,
				ErrWriter: io.Discard,
			},
		},
	}

	runErr := make(chan error, 1)
	go func() {
		runErr <- cmd.Run(context.Background(), []string{"testprog", "release"})
	}()

	select {
	case <-actionStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("action never started")
	}
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGINT))

	select {
	case err := <-runErr:
		require.ErrorIs(t, err, ErrInterrupted)
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return promptly after SIGINT")
	}
	require.Equal(t, 1, childAfterCalls)
	require.Equal(t, 1, parentAfterCalls)
	require.NoError(t, childCtxErr)
	require.NoError(t, parentCtxErr)
	require.Equal(t, "child-stashed", parentSawChild, "parent cleanup keeps child-stashed values")
}
