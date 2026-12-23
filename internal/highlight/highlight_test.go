package highlight

import (
	"strings"
	"testing"
)

// stripANSI removes ANSI escape sequences from s, so colorized output can be
// compared against the plain input.
func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && s[j] != 'm' {
				j++
			}
			if j < len(s) {
				j++ // skip the 'm'
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// wrap returns text wrapped in the given color and a reset sequence.
func wrap(color, text string) string {
	return color + text + resetCode
}

func TestJSONRoundTrip(t *testing.T) {
	inputs := []string{
		`{"hello":"world"}`,
		`{"name": "fido", "age": 30, "ok": true, "missing": null}`,
		`[1, 2.5, -3, 1e9, "two", ["nested", {"k": false}]]`,
		"{\n  \"greeting\": \"hi\",\n  \"tags\": [\"a\", \"b\"]\n}",
		`"just a string"`,
		`42`,
		"",
	}
	for _, input := range inputs {
		if got := stripANSI(string(JSON([]byte(input)))); got != input {
			t.Errorf("JSON(%q) stripped = %q, want the input unchanged", input, got)
		}
	}
}

func TestJSONColorizes(t *testing.T) {
	input := `{"name":"fido","age":30,"ok":true,"missing":null}`
	want := "{" +
		wrap(keyColor, `"name"`) + ":" +
		wrap(stringColor, `"fido"`) + "," +
		wrap(keyColor, `"age"`) + ":" +
		wrap(numberColor, `30`) + "," +
		wrap(keyColor, `"ok"`) + ":" +
		wrap(literalColor, `true`) + "," +
		wrap(keyColor, `"missing"`) + ":" +
		wrap(literalColor, `null`) +
		"}"
	if got := string(JSON([]byte(input))); got != want {
		t.Errorf("JSON(%q) = %q, want %q", input, got, want)
	}
}

func TestJSONColorizesPrettyPrinted(t *testing.T) {
	// A string followed by a colon (after whitespace) is a key; one followed
	// by anything else is a value.
	input := "{\n  \"a\" : \"b\"\n}"
	want := "{\n  " + wrap(keyColor, `"a"`) + " : " + wrap(stringColor, `"b"`) + "\n}"
	if got := string(JSON([]byte(input))); got != want {
		t.Errorf("JSON(%q) = %q, want %q", input, got, want)
	}
}

func TestJSONUnterminatedString(t *testing.T) {
	// Lenient scanning must not lose data on malformed input.
	input := `{"a": "unterminated`
	if got := stripANSI(string(JSON([]byte(input)))); got != input {
		t.Errorf("JSON(%q) stripped = %q, want the input unchanged", input, got)
	}
}

func TestYAMLRoundTrip(t *testing.T) {
	inputs := []string{
		"",
		"hello: world\n",
		"name: fido\nage: 30\nok: true\nmissing: null\n",
		"tags:\n- a\n- b\nnested:\n  key: value\n  deep:\n    x: 1\n",
		"# comment\nquoted: \"a: b\"\nempty:\nlist:\n- 1\n- 2.5\n",
		"text: |-\n  line one\n  line two\nnext: v\n",
		"block: |\n  content\nafter: done\n",
		"\"foo: bar\": v\n",
		"- one\n- two\n",
		"inline: value # trailing comment\n",
	}
	for _, input := range inputs {
		if got := stripANSI(string(YAML([]byte(input)))); got != input {
			t.Errorf("YAML(%q) stripped = %q, want the input unchanged", input, got)
		}
	}
}

func TestYAMLColorizes(t *testing.T) {
	input := "name: fido\nage: 30\nok: true\nmissing: null\n"
	want := wrap(keyColor, "name") + ": " + wrap(stringColor, "fido") + "\n" +
		wrap(keyColor, "age") + ": " + wrap(numberColor, "30") + "\n" +
		wrap(keyColor, "ok") + ": " + wrap(literalColor, "true") + "\n" +
		wrap(keyColor, "missing") + ": " + wrap(literalColor, "null") + "\n"
	if got := string(YAML([]byte(input))); got != want {
		t.Errorf("YAML(%q) = %q, want %q", input, got, want)
	}
}

func TestYAMLSequenceItemsAndComments(t *testing.T) {
	input := "# a comment\n- one\n- 2\n"
	want := wrap(commentColor, "# a comment") + "\n" +
		"- " + wrap(stringColor, "one") + "\n" +
		"- " + wrap(numberColor, "2") + "\n"
	if got := string(YAML([]byte(input))); got != want {
		t.Errorf("YAML(%q) = %q, want %q", input, got, want)
	}
}

func TestYAMLSequenceOfMappings(t *testing.T) {
	// The "- " marker of a sequence item stays uncolored; only the key is
	// colorized.
	input := "- name: a\n- name: b\n"
	want := "- " + wrap(keyColor, "name") + ": " + wrap(stringColor, "a") + "\n" +
		"- " + wrap(keyColor, "name") + ": " + wrap(stringColor, "b") + "\n"
	if got := string(YAML([]byte(input))); got != want {
		t.Errorf("YAML(%q) = %q, want %q", input, got, want)
	}
}

func TestYAMLInlineComment(t *testing.T) {
	input := "key: value # note\n"
	// The space before the comment belongs to neither token visibly; the
	// scalar color covers it.
	want := wrap(keyColor, "key") + ": " + wrap(stringColor, "value ") + wrap(commentColor, "# note") + "\n"
	if got := string(YAML([]byte(input))); got != want {
		t.Errorf("YAML(%q) = %q, want %q", input, got, want)
	}
}

func TestYAMLBlockScalar(t *testing.T) {
	input := "text: |-\n  line one\n  line two\nnext: v\n"
	want := wrap(keyColor, "text") + ": " + wrap(stringColor, "|-") + "\n" +
		wrap(stringColor, "  line one") + "\n" +
		wrap(stringColor, "  line two") + "\n" +
		wrap(keyColor, "next") + ": " + wrap(stringColor, "v") + "\n"
	if got := string(YAML([]byte(input))); got != want {
		t.Errorf("YAML(%q) = %q, want %q", input, got, want)
	}
}

func TestYAMLQuotedKeyWithColon(t *testing.T) {
	// The colon inside the quoted key must not be mistaken for the separator.
	input := "\"foo: bar\": v\n"
	want := wrap(keyColor, `"foo: bar"`) + ": " + wrap(stringColor, "v") + "\n"
	if got := string(YAML([]byte(input))); got != want {
		t.Errorf("YAML(%q) = %q, want %q", input, got, want)
	}
}

func TestEnabled(t *testing.T) {
	orig := isTTY
	t.Cleanup(func() { isTTY = orig })

	tests := []struct {
		name          string
		tty           bool
		noColor       string
		clicolorForce string
		want          bool
	}{
		{"terminal", true, "", "", true},
		{"pipe", false, "", "", false},
		{"NO_COLOR wins over terminal", true, "1", "", false},
		{"empty NO_COLOR is not set", true, "", "", true},
		{"CLICOLOR_FORCE forces color on a pipe", false, "", "1", true},
		{"NO_COLOR wins over CLICOLOR_FORCE", true, "1", "1", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isTTY = func() bool { return tt.tty }
			t.Setenv("NO_COLOR", tt.noColor)
			t.Setenv("CLICOLOR_FORCE", tt.clicolorForce)
			if got := Enabled(); got != tt.want {
				t.Errorf("Enabled() = %v, want %v", got, tt.want)
			}
		})
	}
}
