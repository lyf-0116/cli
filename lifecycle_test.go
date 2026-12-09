package cli

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

type lifecycleTestKey string

func TestCleanupContextDetachesCancellationButKeepsValues(t *testing.T) {
	key := lifecycleTestKey("values")
	parentCtx, cancel := context.WithCancel(context.WithValue(context.Background(), key, "kept"))
	cancel()

	cleanupCtx := cleanupContext(parentCtx)

	require.NoError(t, cleanupCtx.Err())
	require.Nil(t, cleanupCtx.Done())
	_, hasDeadline := cleanupCtx.Deadline()
	require.False(t, hasDeadline)
	require.Equal(t, "kept", cleanupCtx.Value(key))
}

func TestCleanupOnceRunsBodyExactlyOnceWithLiveContext(t *testing.T) {
	key := lifecycleTestKey("cleanup-value")
	canceledCtx, cancel := context.WithCancel(context.WithValue(context.Background(), key, "lease-owner"))
	cancel()

	var executions int
	var observedErr error
	var observedValue string
	cleanup := NewCleanupOnce(func(ctx context.Context) error {
		executions++
		observedErr = ctx.Err()
		observedValue, _ = ctx.Value(key).(string)
		return nil
	})

	require.NoError(t, cleanup.Run(canceledCtx))
	require.NoError(t, cleanup.Run(context.Background()))
	require.Equal(t, 1, executions)
	require.NoError(t, observedErr)
	require.Equal(t, "lease-owner", observedValue)
}

func TestRunFinalizersKeepChainValuesWithCanceledCallerContext(t *testing.T) {
	parentKey := lifecycleTestKey("parent")
	childKey := lifecycleTestKey("child")

	runCtx, cancel := context.WithCancel(context.WithValue(context.Background(), parentKey, "parent-value"))
	cancel()

	var parentAfterErr, childAfterErr error
	var parentSawParent, parentSawChild, childSawParent, childSawChild string

	cmd := &Command{
		Name:      "root",
		Writer:    io.Discard,
		ErrWriter: io.Discard,
		After: func(ctx context.Context, _ *Command) error {
			parentAfterErr = ctx.Err()
			parentSawParent, _ = ctx.Value(parentKey).(string)
			parentSawChild, _ = ctx.Value(childKey).(string)
			return nil
		},
		Commands: []*Command{
			{
				Name: "child",
				Before: func(ctx context.Context, _ *Command) (context.Context, error) {
					return context.WithValue(ctx, childKey, "child-value"), nil
				},
				Action: func(context.Context, *Command) error { return nil },
				After: func(ctx context.Context, _ *Command) error {
					childAfterErr = ctx.Err()
					childSawParent, _ = ctx.Value(parentKey).(string)
					childSawChild, _ = ctx.Value(childKey).(string)
					return nil
				},
				Writer:    io.Discard,
				ErrWriter: io.Discard,
			},
		},
	}

	err := cmd.Run(runCtx, []string{"testprog", "child"})
	require.NoError(t, err)

	require.NoError(t, parentAfterErr, "parent After must not see a canceled context")
	require.NoError(t, childAfterErr, "child After must not see a canceled context")
	require.Equal(t, "parent-value", parentSawParent)
	require.Equal(t, "child-value", parentSawChild, "parent After must still see child-stuffed values")
	require.Equal(t, "parent-value", childSawParent)
	require.Equal(t, "child-value", childSawChild)
}

func TestRunLifecycleInterruptBoundaryAndErrorNormalization(t *testing.T) {
	lc := newRunLifecycle(context.Background())
	defer lc.Close()

	require.False(t, lc.Interrupted())
	require.NoError(t, lc.interruptError())

	lc.interrupted.Store(true)
	require.True(t, lc.Interrupted())
	require.ErrorIs(t, lc.interruptError(), ErrInterrupted)

	require.ErrorIs(t, lc.normalizeTerminalError(nil), ErrInterrupted)
	require.ErrorIs(t, lc.normalizeTerminalError(context.Canceled), ErrInterrupted)

	exitErr := Exit("keep my code", 42)
	normalized := lc.normalizeTerminalError(exitErr)
	var exitCoder ExitCoder
	require.True(t, errors.As(normalized, &exitCoder))
	require.Equal(t, 42, exitCoder.ExitCode(), "explicit exit-code mapping must survive interrupt normalization")

	businessErr := errors.New("release failed")
	require.Same(t, businessErr, lc.normalizeTerminalError(businessErr))
}

func TestRunAfterRunsOnceOnActionError(t *testing.T) {
	var afterCalls int
	cmd := &Command{
		Name:      "failing",
		Writer:    io.Discard,
		ErrWriter: io.Discard,
		Action: func(context.Context, *Command) error {
			return errors.New("action boom")
		},
		After: func(context.Context, *Command) error {
			afterCalls++
			return nil
		},
	}

	err := cmd.Run(context.Background(), []string{"testprog"})
	require.ErrorContains(t, err, "action boom")
	require.Equal(t, 1, afterCalls)
}

func TestRunExitCoderStillRunsAfterBeforeExitDispatch(t *testing.T) {
	origExiter := OsExiter
	t.Cleanup(func() { OsExiter = origExiter })

	exitCode := 0
	OsExiter = func(code int) { exitCode = code }

	var afterCalls int
	cmd := &Command{
		Name:      "exitcmd",
		Writer:    io.Discard,
		ErrWriter: io.Discard,
		Action: func(context.Context, *Command) error {
			return Exit("coded failure", 9)
		},
		After: func(context.Context, *Command) error {
			afterCalls++
			return nil
		},
	}

	err := cmd.Run(context.Background(), []string{"testprog"})
	require.Error(t, err)
	require.Equal(t, 9, exitCode, "exit-code mapping unchanged")
	require.Equal(t, 1, afterCalls, "After must run before the exit handler dispatches OsExiter")
}
