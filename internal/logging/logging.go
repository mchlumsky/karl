// Package logging provides karl's verbose-gated diagnostic output.
//
// When verbose mode is enabled (the --verbose flag), every diagnostic message
// karl emits is written to stderr; when it is disabled, nothing is written and
// karl emits only the response body on stdout.
package logging

import (
	"fmt"
	"io"
	"os"
	"sync"
)

// verbose is whether diagnostic messages are emitted, and out is where they are
// written. Both are guarded by mu so tests can swap them concurrently.
var (
	mu      sync.RWMutex
	verbose bool
	out     io.Writer = os.Stderr
)

// SetVerbose sets whether diagnostic messages are emitted to stderr.
func SetVerbose(v bool) {
	mu.Lock()
	verbose = v
	mu.Unlock()
}

// Verbose reports whether diagnostic messages are emitted.
func Verbose() bool {
	mu.RLock()
	defer mu.RUnlock()
	return verbose
}

// SetOutput redirects diagnostic output to w. It exists primarily so tests can
// capture log output; production code leaves the default (os.Stderr) in place.
func SetOutput(w io.Writer) {
	mu.Lock()
	out = w
	mu.Unlock()
}

// Printf writes a diagnostic message when verbose mode is enabled.
func Printf(format string, args ...any) {
	mu.RLock()
	w := out
	enabled := verbose
	mu.RUnlock()
	if !enabled {
		return
	}
	// The write error is intentionally ignored: logging must never fail the
	// command it is reporting on.
	_, _ = fmt.Fprintf(w, format, args...)
}
