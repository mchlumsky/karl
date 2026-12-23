package logging

import (
	"bytes"
	"os"
	"testing"
)

// TestPrintfGating verifies the verbose gating: with verbose mode off nothing
// is emitted, with it on every message is written to the output.
func TestPrintfGating(t *testing.T) {
	var buf bytes.Buffer
	SetOutput(&buf)
	t.Cleanup(func() {
		SetOutput(os.Stderr)
		SetVerbose(false)
	})

	SetVerbose(false)
	Printf("hidden %s\n", "message")
	if buf.Len() != 0 {
		t.Errorf("verbose=false should suppress diagnostics, got:\n%s", buf.String())
	}

	SetVerbose(true)
	Printf("shown %s\n", "message")
	if got := buf.String(); got != "shown message\n" {
		t.Errorf("verbose=true should emit diagnostics, got:\n%q", got)
	}
}

func TestVerbose(t *testing.T) {
	orig := Verbose()
	t.Cleanup(func() { SetVerbose(orig) })

	SetVerbose(true)
	if !Verbose() {
		t.Error("Verbose() = false after SetVerbose(true)")
	}
	SetVerbose(false)
	if Verbose() {
		t.Error("Verbose() = true after SetVerbose(false)")
	}
}
