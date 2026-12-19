package inject

import (
	"context"
	"strings"
	"testing"
	"time"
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
