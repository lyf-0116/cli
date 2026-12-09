//go:build windows

package cli

import "os"

// terminationSignals on Windows only covers the console interrupt event;
// SIGTERM-style termination is delivered through process termination rather
// than a catchable signal.
func terminationSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
