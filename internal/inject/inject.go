// Package inject runs user-configured commands and captures their output for
// injection into outgoing requests (see the inject rules in karl/internal/config).
package inject

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/mchlumsky/karl/internal/config"
)

// DefaultTimeout bounds how long a single command may run. Commands that need
// longer should be wrapped accordingly (e.g. with coreutils' timeout) once a
// per-rule timeout becomes configurable.
const DefaultTimeout = 30 * time.Second

// Run executes command and returns its output with leading and trailing
// whitespace trimmed. command is an argv slice: command[0] is the program and
// the rest are its arguments. The command runs without a shell; rules whose
// command was declared as a single string are normalized to an sh -c
// invocation by the configuration layer (see karl/internal/config).
//
// Run returns an error when the command cannot be started, exits non-zero,
// exceeds timeout (when positive), or produces no output. A failure's stderr
// is included in the error when the command wrote any.
func Run(ctx context.Context, command []string, timeout time.Duration) (string, error) {
	if len(command) == 0 {
		return "", errors.New("empty command")
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	display := strings.Join(command, " ")
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if runErr := cmd.Run(); runErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("command %q timed out after %s: %w", display, timeout, ctxErr)
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("command %q failed: %v: %s", display, runErr, msg)
		}
		return "", fmt.Errorf("command %q failed: %w", display, runErr)
	}

	out := strings.TrimSpace(stdout.String())
	if out == "" {
		return "", fmt.Errorf("command %q produced no output", display)
	}
	return out, nil
}

// Values runs each rule's command and returns the values to inject, keyed by
// the rule's header name. A rule whose command fails, times out, or produces
// multi-line output makes Values fail. It is used both when sending requests to
// an API (see karl/internal/commands) and when fetching a remote specification
// (see main).
func Values(ctx context.Context, rules []config.InjectRule) (map[string]string, error) {
	values := make(map[string]string, len(rules))
	for _, rule := range rules {
		out, err := Run(ctx, rule.Command, DefaultTimeout)
		if err != nil {
			return nil, fmt.Errorf("injecting header %q: %w", rule.Name, err)
		}
		if strings.ContainsAny(out, "\r\n") {
			return nil, fmt.Errorf("command output for header %q contains a newline", rule.Name)
		}
		values[rule.Name] = out
	}
	return values, nil
}

// SensitiveHeaders returns the set of header names that the rules declare
// sensitive, canonicalized the way net/http stores header names so lookups are
// case-insensitive. It names the headers whose values must be masked in karl's
// diagnostic output (e.g. the --verbose request dump).
func SensitiveHeaders(rules []config.InjectRule) map[string]bool {
	sensitive := make(map[string]bool)
	for _, rule := range rules {
		if rule.Sensitive {
			sensitive[http.CanonicalHeaderKey(rule.Name)] = true
		}
	}
	return sensitive
}
