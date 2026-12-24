package commands

import (
	"strings"
	"testing"
)

// FuzzToKebabCase checks the hand-rolled case converter against arbitrary
// input: it must not panic, must never leave ASCII uppercase in its output,
// and must be idempotent (kebab-casing an already kebab-cased string is a
// no-op, because the output contains no ASCII uppercase for the dash logic
// to act on).
func FuzzToKebabCase(f *testing.F) {
	for _, seed := range []string{
		"", "a", "A", "getUserProfile", "petID", "ABC", "a1B2c3",
		"hélloWörld", "with spaces", "trailing-", "-leading", "snake_case",
		"HTTP2Server", "x", "XMLHttpRequest",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, s string) {
		got := toKebabCase(s)

		if strings.ContainsFunc(got, func(r rune) bool { return r >= 'A' && r <= 'Z' }) {
			t.Fatalf("toKebabCase(%q) = %q, contains ASCII uppercase", s, got)
		}
		if again := toKebabCase(got); again != got {
			t.Fatalf("toKebabCase is not idempotent: %q -> %q -> %q", s, got, again)
		}
	})
}

// FuzzSanitizeFlagName checks that the flag-name sanitizer only ever emits
// characters safe for a flag name ([a-zA-Z0-9-]), never grows its input, and
// is idempotent.
func FuzzSanitizeFlagName(f *testing.F) {
	for _, seed := range []string{
		"", "X-Api-Key", "my_param", "with spaces", "ünicode", "dots.and.dashes",
		"__double__under__", "mixed123", "a", "-",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, s string) {
		got := sanitizeFlagName(s)

		for _, r := range got {
			ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
				(r >= '0' && r <= '9') || r == '-'
			if !ok {
				t.Fatalf("sanitizeFlagName(%q) = %q, contains unsafe character %q", s, got, r)
			}
		}
		if len(got) > len(s) {
			t.Fatalf("sanitizeFlagName(%q) = %q, longer than the input", s, got)
		}
		if again := sanitizeFlagName(got); again != got {
			t.Fatalf("sanitizeFlagName is not idempotent: %q -> %q -> %q", s, got, again)
		}
	})
}
