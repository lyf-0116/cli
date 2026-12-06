package cli

import (
	"bytes"
	"context"
	"flag"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandSetBeforeRunParticipatesInRun(t *testing.T) {
	var actionValues []string
	var out bytes.Buffer
	t.Setenv("CLI_STATE_VALUE", "from-env")

	valueFlag := &StringFlag{
		Name:       "value",
		Sources:    EnvVars("CLI_STATE_VALUE"),
		Deprecated: "use --new-value instead",
		Action: func(_ context.Context, _ *Command, value string) error {
			actionValues = append(actionValues, value)
			return nil
		},
	}
	cmd := &Command{
		Name:      "app",
		Flags:     []Flag{valueFlag},
		ErrWriter: &out,
		Action:    func(context.Context, *Command) error { return nil },
	}

	require.NoError(t, cmd.Set("value", "from-code"))
	require.NoError(t, cmd.Run(t.Context(), []string{"app"}))
	require.Equal(t, []string{"from-code"}, actionValues)
	require.Equal(t, "from-code", cmd.String("value"))
	require.True(t, cmd.IsSet("value"))
	require.Contains(t, out.String(), `Flag --value has been deprecated, use --new-value instead`)
}

func TestCommandSetBeforeRunDoesNotOverrideCommandLine(t *testing.T) {
	var actionValues []string
	cmd := &Command{
		Name: "app",
		Flags: []Flag{&StringFlag{
			Name: "value",
			Action: func(_ context.Context, _ *Command, value string) error {
				actionValues = append(actionValues, value)
				return nil
			},
		}},
		Action: func(context.Context, *Command) error { return nil },
	}

	require.NoError(t, cmd.Set("value", "from-code"))
	require.NoError(t, cmd.Run(t.Context(), []string{"app", "--value", "from-argv"}))
	require.Equal(t, []string{"from-argv"}, actionValues)
	require.Equal(t, "from-argv", cmd.String("value"))
}

func TestCommandSetRunsSourceSetFlagActionWithSkipFlagParsing(t *testing.T) {
	t.Setenv("CLI_STATE_SKIP", "from-env")
	var calls []string
	cmd := &Command{
		Name:            "app",
		SkipFlagParsing: true,
		Flags: []Flag{&StringFlag{
			Name:    "value",
			Sources: EnvVars("CLI_STATE_SKIP"),
			Action: func(_ context.Context, _ *Command, value string) error {
				calls = append(calls, value)
				return nil
			},
		}},
		Action: func(context.Context, *Command) error { return nil },
	}

	require.NoError(t, cmd.Run(t.Context(), []string{"app", "arg"}))
	require.Equal(t, []string{"from-env"}, calls)
	require.True(t, cmd.IsSet("value"))
}

func TestMutuallyExclusiveFlagsSeeCommandLineAndSourceValues(t *testing.T) {
	t.Setenv("CLI_STATE_SECOND", "from-env")
	var actionRan bool
	first := &StringFlag{Name: "first"}
	second := &StringFlag{Name: "second", Sources: EnvVars("CLI_STATE_SECOND")}
	cmd := &Command{
		Name: "app",
		MutuallyExclusiveFlags: []MutuallyExclusiveFlags{{
			Flags: [][]Flag{{first}, {second}},
		}},
		Action: func(context.Context, *Command) error {
			actionRan = true
			return nil
		},
	}

	err := cmd.Run(t.Context(), []string{"app", "--first", "from-argv"})
	require.ErrorContains(t, err, "option first cannot be set along with option second")
	require.False(t, actionRan)
}

func TestBoolWithInverseAccessAndSetBeforeRun(t *testing.T) {
	destination := false
	valueFlag := &BoolWithInverseFlag{
		Name:        "color",
		Aliases:     []string{"c"},
		Value:       true,
		Destination: &destination,
	}
	cmd := &Command{Flags: []Flag{valueFlag}}

	require.Equal(t, true, valueFlag.Get())
	require.True(t, cmd.Bool("color"))
	require.False(t, valueFlag.IsSet())
	require.Zero(t, valueFlag.Count())
	require.False(t, destination)

	require.NoError(t, cmd.Set("no-color", "true"))
	require.False(t, cmd.Bool("color"))
	require.False(t, destination)
	require.True(t, valueFlag.IsSet())
	require.Equal(t, 1, valueFlag.Count())
}

func TestExtFlagKeepsConfigChangedAfterRun(t *testing.T) {
	newTestCommandLine(t)
	ext := flag.Int("ext", 2, "")

	cmd := &Command{
		AllowExtFlags: true,
		Action:        func(context.Context, *Command) error { return nil },
	}

	require.NoError(t, cmd.Run(t.Context(), []string{"app", "--ext", "5"}))
	require.NoError(t, flag.Set("ext", "7"))

	require.NoError(t, cmd.Run(t.Context(), []string{"app"}))
	assert.Equal(t, 7, *ext)
	assert.Equal(t, 7, cmd.Value("ext"))
}
