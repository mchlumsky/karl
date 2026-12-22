// Package logging provides karl's level-gated diagnostic output.
//
// The four levels, from most to least verbose:
//
//	debug  full request/response including headers
//	info   status line + response body (the default)
//	warn   non-fatal warnings
//	error  fatal errors only
//
// A message is emitted when its level is at or above the configured threshold,
// so a threshold of warn suppresses debug and info messages while still
// showing warnings and errors. The level can be set from three sources, in
// order of precedence: the --log-level command-line flag, the KARL_LOG_LEVEL
// environment variable, and the logLevel key in the configuration file.
package logging

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// EnvLogLevel names the environment variable that sets the log level. It is
// overridden by the --log-level command-line flag.
const EnvLogLevel = "KARL_LOG_LEVEL"

// levelNames lists the supported level names in increasing severity. ParseLevel
// and Level.String use these names; the config package validates the logLevel
// configuration key against them.
var levelNames = []string{"debug", "info", "warn", "error"}

// Level is a log level. Levels are ordered by severity: a message is emitted
// when its level is at or above the configured threshold.
type Level int

const (
	// LevelDebug logs full requests and responses, including headers.
	LevelDebug Level = iota
	// LevelInfo logs the status line and the response body contents.
	LevelInfo
	// LevelWarn logs non-fatal warnings.
	LevelWarn
	// LevelError logs fatal errors only.
	LevelError
)

// String returns the level's name ("debug", "info", "warn", or "error").
func (l Level) String() string {
	if l < LevelDebug || l > LevelError {
		return fmt.Sprintf("level(%d)", int(l))
	}
	return levelNames[l]
}

// LevelNames returns the supported level names in increasing severity.
func LevelNames() []string {
	return append([]string(nil), levelNames...)
}

// ParseLevel parses a level name. The name is matched case-insensitively and
// surrounding whitespace is ignored. An error naming the supported levels is
// returned for anything else.
func ParseLevel(s string) (Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return LevelDebug, nil
	case "info":
		return LevelInfo, nil
	case "warn":
		return LevelWarn, nil
	case "error":
		return LevelError, nil
	default:
		return LevelInfo, fmt.Errorf("unknown log level %q (supported: %s)", s, strings.Join(levelNames, ", "))
	}
}

// level is the current threshold; out is where log output is written. Both are
// guarded by mu so tests can swap them concurrently.
var (
	mu    sync.RWMutex
	level           = LevelInfo
	out   io.Writer = os.Stderr
)

// SetLevel sets the log-level threshold: messages below it are suppressed.
func SetLevel(l Level) {
	mu.Lock()
	level = l
	mu.Unlock()
}

// GetLevel returns the current log-level threshold.
func GetLevel() Level {
	mu.RLock()
	defer mu.RUnlock()
	return level
}

// SetOutput redirects log output to w. It exists primarily so tests can capture
// log output; production code leaves the default (os.Stderr) in place.
func SetOutput(w io.Writer) {
	mu.Lock()
	out = w
	mu.Unlock()
}

// Enabled reports whether messages at level l are emitted at the current
// threshold.
func Enabled(l Level) bool {
	mu.RLock()
	defer mu.RUnlock()
	return l >= level
}

func logf(l Level, format string, args ...any) {
	mu.RLock()
	w := out
	enabled := l >= level
	mu.RUnlock()
	if !enabled {
		return
	}
	// The write error is intentionally ignored: logging must never fail the
	// command it is reporting on.
	_, _ = fmt.Fprintf(w, format, args...)
}

// Debugf logs a message at debug level: full request/response detail including
// headers.
func Debugf(format string, args ...any) { logf(LevelDebug, format, args...) }

// Infof logs a message at info level: the status line and the response body
// contents.
func Infof(format string, args ...any) { logf(LevelInfo, format, args...) }

// Warnf logs a message at warn level: a non-fatal warning.
func Warnf(format string, args ...any) { logf(LevelWarn, format, args...) }

// Errorf logs a message at error level: a fatal error.
func Errorf(format string, args ...any) { logf(LevelError, format, args...) }
