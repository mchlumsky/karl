package highlight

import "testing"

// FuzzJSON checks the lenient JSON colorizer: it must not panic, and non-empty
// input must never produce empty output (every input byte is accounted for,
// colored or not).
func FuzzJSON(f *testing.F) {
	for _, seed := range []string{
		"", "{}", `{"a": 1, "b": [true, null]}`, `not json at all`,
		`"unterminated`, `123abc`, `"key": "value"`, "true fals null",
		"\x00\x01", "[[[", `-1.5e+10`,
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		if got := JSON(data); len(got) == 0 {
			t.Fatalf("JSON(%q) returned empty output", data)
		}
	})
}

// FuzzYAML checks the line-based YAML colorizer: it must not panic, and
// non-empty input must never produce empty output.
func FuzzYAML(f *testing.F) {
	for _, seed := range []string{
		"", "a: 1\nb: two\n", "|\n  block\n  content\n", ">\n  folded\n",
		"# comment\nkey: value", "\t# tab comment\n", "list:\n  - one\n  - two",
		"\x00", "key: |\n", "a: 'unterminated", "null\ntrue\nfalse\n",
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		if got := YAML(data); len(got) == 0 {
			t.Fatalf("YAML(%q) returned empty output", data)
		}
	})
}
