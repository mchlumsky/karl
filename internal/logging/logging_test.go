package logging

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestParseLevel(t *testing.T) {
	tests := []struct {
		input   string
		want    Level
		wantErr bool
	}{
		{input: "debug", want: LevelDebug},
		{input: "DEBUG", want: LevelDebug},
		{input: "  debug  ", want: LevelDebug},
		{input: "info", want: LevelInfo},
		{input: "Info", want: LevelInfo},
		{input: "warn", want: LevelWarn},
		{input: "WARN", want: LevelWarn},
		{input: "error", want: LevelError},
		{input: "Error", want: LevelError},
		{input: "verbose", wantErr: true},
		{input: "", wantErr: true},
		{input: "debugging", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := ParseLevel(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseLevel(%q) expected an error, got level %v", tt.input, got)
				}
				if !strings.Contains(err.Error(), "debug, info, warn, error") {
					t.Errorf("ParseLevel(%q) error %q should list the supported levels", tt.input, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseLevel(%q) unexpected error: %v", tt.input, err)
			}
			if got != tt.want {
				t.Errorf("ParseLevel(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestLevelString(t *testing.T) {
	tests := []struct {
		level Level
		want  string
	}{
		{LevelDebug, "debug"},
		{LevelInfo, "info"},
		{LevelWarn, "warn"},
		{LevelError, "error"},
		{Level(42), "level(42)"},
	}

	for _, tt := range tests {
		if got := tt.level.String(); got != tt.want {
			t.Errorf("Level(%d).String() = %q, want %q", tt.level, got, tt.want)
		}
	}
}

func TestLevelNames(t *testing.T) {
	got := LevelNames()
	want := []string{"debug", "info", "warn", "error"}
	if len(got) != len(want) {
		t.Fatalf("LevelNames() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("LevelNames()[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	// The returned slice must be a copy: mutating it must not affect the
	// package's internal list.
	got[0] = "mutated"
	if LevelNames()[0] != "debug" {
		t.Error("LevelNames() leaked the internal slice")
	}
}

// TestGating verifies the threshold semantics: a message is emitted when its
// level is at or above the configured threshold.
func TestGating(t *testing.T) {
	var buf bytes.Buffer
	SetOutput(&buf)
	t.Cleanup(func() {
		SetOutput(os.Stderr)
		SetLevel(LevelInfo)
	})

	tests := []struct {
		threshold Level
		visible   map[Level]bool
	}{
		{
			threshold: LevelDebug,
			visible:   map[Level]bool{LevelDebug: true, LevelInfo: true, LevelWarn: true, LevelError: true},
		},
		{
			threshold: LevelInfo,
			visible:   map[Level]bool{LevelDebug: false, LevelInfo: true, LevelWarn: true, LevelError: true},
		},
		{
			threshold: LevelWarn,
			visible:   map[Level]bool{LevelDebug: false, LevelInfo: false, LevelWarn: true, LevelError: true},
		},
		{
			threshold: LevelError,
			visible:   map[Level]bool{LevelDebug: false, LevelInfo: false, LevelWarn: false, LevelError: true},
		},
	}

	for _, tt := range tests {
		SetLevel(tt.threshold)
		for l := LevelDebug; l <= LevelError; l++ {
			buf.Reset()
			logf(l, "%s-message\n", l)
			got := buf.String()
			want := tt.visible[l]
			if want && got == "" {
				t.Errorf("threshold %v: %s message was suppressed", tt.threshold, l)
			}
			if !want && got != "" {
				t.Errorf("threshold %v: %s message was emitted: %q", tt.threshold, l, got)
			}
		}
	}
}

func TestGetLevel(t *testing.T) {
	orig := GetLevel()
	t.Cleanup(func() { SetLevel(orig) })

	SetLevel(LevelWarn)
	if GetLevel() != LevelWarn {
		t.Errorf("GetLevel() = %v, want warn", GetLevel())
	}
	if !Enabled(LevelWarn) || !Enabled(LevelError) {
		t.Error("warn threshold should enable warn and error messages")
	}
	if Enabled(LevelDebug) || Enabled(LevelInfo) {
		t.Error("warn threshold should suppress debug and info messages")
	}
}
