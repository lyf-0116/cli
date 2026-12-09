//go:build !windows

package cli

import (
	"os"
	"syscall"
)

// terminationSignals are the signals that request a graceful stop of a run.
// SIGINT is the Ctrl-C interrupt exercised by operators; SIGTERM is the
// standard termination signal sent by process supervisors and containers.
func terminationSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}
