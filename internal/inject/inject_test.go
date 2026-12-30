package inject

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mchlumsky/karl/internal/config"
)

// sh returns the argv that runs command through the shell, mirroring the
// normalization the configuration layer applies to the string command form.
func sh(command string) []string {
	return []string{"sh", "-c", command}
}

func TestRun(t *testing.T) {
	t.Run("returns trimmed stdout", func(t *testing.T) {
		got, err := Run(context.Background(), sh("echo '  token-value  '"), DefaultTimeout)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "token-value" {
			t.Errorf("Run = %q, want %q", got, "token-value")
		}
	})

	t.Run("non-zero exit surfaces stderr", func(t *testing.T) {
		_, err := Run(context.Background(), sh("echo oops >&2; exit 3"), DefaultTimeout)
		if err == nil {
			t.Fatal("expected an error for a non-zero exit")
		}
		if !strings.Contains(err.Error(), "oops") {
			t.Errorf("error %q should include the command's stderr", err)
		}
	})

	t.Run("empty output is an error", func(t *testing.T) {
		_, err := Run(context.Background(), sh("true"), DefaultTimeout)
		if err == nil {
			t.Fatal("expected an error when the command produces no output")
		}
		if !strings.Contains(err.Error(), "produced no output") {
			t.Errorf("error %q should say the command produced no output", err)
		}
	})

	t.Run("empty command is an error", func(t *testing.T) {
		_, err := Run(context.Background(), nil, DefaultTimeout)
		if err == nil {
			t.Fatal("expected an error for an empty command")
		}
	})

	t.Run("timeout kills the command", func(t *testing.T) {
		_, err := Run(context.Background(), sh("sleep 5"), 50*time.Millisecond)
		if err == nil {
			t.Fatal("expected a timeout error")
		}
		if !strings.Contains(err.Error(), "timed out") {
			t.Errorf("error %q should report a timeout", err)
		}
	})
}

func TestValues(t *testing.T) {
	t.Run("maps each rule's output to its header", func(t *testing.T) {
		rules := []config.InjectRule{
			{Command: sh("echo 'Bearer token-value'"), Name: "Authorization"},
			{Command: sh("echo tenant-1"), Name: "X-Tenant"},
		}
		got, err := Values(context.Background(), rules)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got["Authorization"] != "Bearer token-value" {
			t.Errorf("Authorization = %q, want %q", got["Authorization"], "Bearer token-value")
		}
		if got["X-Tenant"] != "tenant-1" {
			t.Errorf("X-Tenant = %q, want %q", got["X-Tenant"], "tenant-1")
		}
	})

	t.Run("no rules yields an empty map", func(t *testing.T) {
		got, err := Values(context.Background(), nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("Values = %v, want an empty map", got)
		}
	})

	t.Run("a failing command is an error naming the header", func(t *testing.T) {
		rules := []config.InjectRule{
			{Command: sh("echo oops >&2; exit 3"), Name: "Authorization"},
		}
		_, err := Values(context.Background(), rules)
		if err == nil {
			t.Fatal("expected an error for a failing command")
		}
		if !strings.Contains(err.Error(), "injecting header") || !strings.Contains(err.Error(), "Authorization") {
			t.Errorf("error %q should mention the header injection", err)
		}
	})

	t.Run("multi-line output is an error", func(t *testing.T) {
		rules := []config.InjectRule{
			{Command: sh("printf 'line1\nline2\n'"), Name: "Authorization"},
		}
		_, err := Values(context.Background(), rules)
		if err == nil {
			t.Fatal("expected an error for multi-line output")
		}
		if !strings.Contains(err.Error(), "contains a newline") {
			t.Errorf("error %q should report the newline", err)
		}
	})
}
