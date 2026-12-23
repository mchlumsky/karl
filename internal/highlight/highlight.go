// Package highlight colorizes karl's structured stdout output — JSON and YAML —
// with ANSI escape sequences. The colorizers (JSON, YAML) are pure functions
// that always emit escape sequences; callers decide whether to apply them by
// consulting Enabled, which reports whether stdout is a terminal and color has
// not been suppressed via the NO_COLOR environment variable (see
// https://no-color.org) or forced via CLICOLOR_FORCE.
package highlight

import (
	"os"
	"strconv"
	"strings"
)

// ANSI escape sequences written around colorized tokens.
const (
	keyColor     = "\x1b[36m" // cyan: mapping keys
	stringColor  = "\x1b[32m" // green: string values
	numberColor  = "\x1b[33m" // yellow: numbers
	literalColor = "\x1b[35m" // magenta: booleans and null
	commentColor = "\x1b[2m"  // faint: comments
	resetCode    = "\x1b[0m"
)

// detectTTY reports whether os.Stdout is a character device (a terminal).
func detectTTY() bool {
	info, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// isTTY reports whether stdout is a terminal. It is a variable so tests can
// substitute it.
var isTTY = detectTTY

// Enabled reports whether karl should colorize its structured stdout output.
// Color is suppressed when NO_COLOR is set to a non-empty value (see
// https://no-color.org), forced on when CLICOLOR_FORCE is set to a non-empty
// value, and otherwise follows whether stdout is a terminal.
func Enabled() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	if os.Getenv("CLICOLOR_FORCE") != "" {
		return true
	}
	return isTTY()
}

// JSON colorizes data as JSON: object keys are cyan, string values green,
// numbers yellow, and true/false/null magenta. It scans leniently so no
// input is ever lost; anything that cannot be classified passes through
// uncolored.
func JSON(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	var b strings.Builder
	b.Grow(len(data) + len(data)/4 + 16)
	for i := 0; i < len(data); {
		c := data[i]
		switch {
		case c == '"':
			end := scanJSONString(data, i)
			color := stringColor
			// A string immediately followed by a colon is an object key.
			if j := skipJSONSpace(data, end); j < len(data) && data[j] == ':' {
				color = keyColor
			}
			writeColored(&b, color, data[i:end])
			i = end
		case c == '-' || isDigit(c):
			end := scanJSONNumber(data, i)
			writeColored(&b, numberColor, data[i:end])
			i = end
		case isLetter(c):
			end := i
			for end < len(data) && (isLetter(data[end]) || isDigit(data[end])) {
				end++
			}
			switch string(data[i:end]) {
			case "true", "false", "null":
				writeColored(&b, literalColor, data[i:end])
			default:
				b.Write(data[i:end])
			}
			i = end
		default:
			b.WriteByte(c)
			i++
		}
	}
	return []byte(b.String())
}

// YAML colorizes data as YAML: mapping keys are cyan, string values green,
// numbers yellow, booleans and null magenta, and comments faint. It processes
// the text line by line, so no input is ever lost; anything that cannot be
// classified passes through uncolored.
func YAML(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	lines := strings.Split(string(data), "\n")
	var b strings.Builder
	b.Grow(len(data) + len(data)/4 + 16)
	// blockIndent is the indent of the key line that opened a block scalar
	// (| or >), or -1 when not inside one; lines indented deeper than
	// blockIndent are its string content.
	blockIndent := -1
	for idx, line := range lines {
		if idx > 0 {
			b.WriteByte('\n')
		}
		trimmed := strings.TrimLeft(line, " \t")
		indent := len(line) - len(trimmed)

		if trimmed == "" {
			b.WriteString(line)
			continue
		}
		if blockIndent >= 0 {
			if indent > blockIndent {
				// Block scalar content: the whole line is string content.
				writeColored(&b, stringColor, []byte(line))
				continue
			}
			blockIndent = -1
		}
		if strings.HasPrefix(trimmed, "#") {
			writeColored(&b, commentColor, []byte(line))
			continue
		}

		colon := findKeyColon(line)
		if colon < 0 {
			// A line without a key separator is a sequence item or a bare
			// scalar document; leave any sequence-item marker uncolored and
			// color the scalar that follows.
			start := stripSequenceMarker(line)
			b.WriteString(line[:start])
			colorYAMLScalar(&b, line[start:])
			continue
		}

		// Color the key, leaving any leading whitespace and a single
		// sequence-item marker ("- ") uncolored.
		key := line[:colon]
		start := stripSequenceMarker(key)
		b.WriteString(key[:start])
		writeColored(&b, keyColor, []byte(key[start:]))
		b.WriteByte(line[colon])

		blockIndent = writeYAMLValue(&b, line[colon+1:], indent)
	}
	return []byte(b.String())
}

// writeYAMLValue writes the value part of a "key: value" line — everything
// after the colon — colorized. It returns the indent of the block scalar the
// value opened (| or >), or -1 when the value did not open one, so the caller
// can track block scalar continuation lines.
func writeYAMLValue(b *strings.Builder, value string, keyIndent int) int {
	lead := 0
	for lead < len(value) && (value[lead] == ' ' || value[lead] == '\t') {
		lead++
	}
	b.WriteString(value[:lead])
	head := value[lead:]
	if head == "" {
		return -1
	}
	// Block scalar opener: | or > with optional indentation and chomping
	// indicators. Its content is the more-indented lines that follow.
	if head[0] == '|' || head[0] == '>' {
		i := 1
		for i < len(head) && (isDigit(head[i]) || head[i] == '+' || head[i] == '-') {
			i++
		}
		writeColored(b, stringColor, []byte(head[:i]))
		b.WriteString(head[i:])
		return keyIndent
	}
	// Split off a trailing inline comment, if any.
	scalar, comment := splitComment(head)
	colorYAMLScalar(b, scalar)
	if comment != "" {
		writeColored(b, commentColor, []byte(comment))
	}
	return -1
}

// colorYAMLScalar writes v to b with the color appropriate for its YAML type:
// quoted strings and plain scalars are green, numbers yellow, booleans and
// null magenta. Flow collections and the empty value are written uncolored.
func colorYAMLScalar(b *strings.Builder, v string) {
	color := ""
	switch {
	case v == "":
	case v[0] == '"' || v[0] == '\'':
		color = stringColor
	case v[0] == '{' || v[0] == '[':
	case v == "true" || v == "false" || v == "null" || v == "~":
		color = literalColor
	case isYAMLNumber(v):
		color = numberColor
	default:
		color = stringColor
	}
	writeColored(b, color, []byte(v))
}

// findKeyColon returns the index of the colon that separates a YAML mapping
// key from its value: the first colon outside a quoted scalar that is followed
// by whitespace or the end of the line. It returns -1 when the line has no key
// separator (a sequence item or a bare scalar document).
func findKeyColon(line string) int {
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case inDouble:
			switch c {
			case '\\':
				i++
			case '"':
				inDouble = false
			}
		case inSingle:
			if c == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++ // '' is an escaped single quote
				} else {
					inSingle = false
				}
			}
		case c == '"':
			inDouble = true
		case c == '\'':
			inSingle = true
		case c == ':' && (i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t'):
			return i
		}
	}
	return -1
}

// stripSequenceMarker returns the offset at which the content of a YAML
// sequence item begins: leading whitespace and a single "- " marker are
// skipped, so the marker can be left uncolored. Lines without a marker are
// returned unchanged (offset 0 past the leading whitespace).
func stripSequenceMarker(text string) int {
	i := 0
	for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
		i++
	}
	if i < len(text) && text[i] == '-' && (i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\t') {
		i++
		for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
			i++
		}
	}
	return i
}

// splitComment splits a YAML value into its scalar part and any trailing inline
// comment. A comment starts at a '#' that begins the value or follows
// whitespace outside a quoted scalar (YAML treats '#' as a comment only in
// that position). The returned comment includes the '#'.
func splitComment(head string) (scalar, comment string) {
	inSingle, inDouble := false, false
	for i := 0; i < len(head); i++ {
		c := head[i]
		switch {
		case inDouble:
			switch c {
			case '\\':
				i++
			case '"':
				inDouble = false
			}
		case inSingle:
			if c == '\'' {
				if i+1 < len(head) && head[i+1] == '\'' {
					i++ // '' is an escaped single quote
				} else {
					inSingle = false
				}
			}
		case c == '"':
			inDouble = true
		case c == '\'':
			inSingle = true
		case c == '#' && (i == 0 || head[i-1] == ' ' || head[i-1] == '\t'):
			return head[:i], head[i:]
		}
	}
	return head, ""
}

// scanJSONString returns the index just past the closing quote of the JSON
// string that starts at i (data[i] == '"'). An unterminated string runs to
// the end of the input.
func scanJSONString(data []byte, i int) int {
	for j := i + 1; j < len(data); j++ {
		switch data[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(data)
}

// scanJSONNumber returns the index just past the JSON number that starts at i.
func scanJSONNumber(data []byte, i int) int {
	j := i
	if j < len(data) && data[j] == '-' {
		j++
	}
	for j < len(data) && isDigit(data[j]) {
		j++
	}
	if j < len(data) && data[j] == '.' {
		j++
		for j < len(data) && isDigit(data[j]) {
			j++
		}
	}
	if j < len(data) && (data[j] == 'e' || data[j] == 'E') {
		k := j + 1
		if k < len(data) && (data[k] == '+' || data[k] == '-') {
			k++
		}
		if k < len(data) && isDigit(data[k]) {
			j = k
			for j < len(data) && isDigit(data[j]) {
				j++
			}
		}
	}
	return j
}

// skipJSONSpace returns the index of the first byte at or after i that is not
// JSON whitespace.
func skipJSONSpace(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// isYAMLNumber reports whether v is a plain scalar that looks like a number.
func isYAMLNumber(v string) bool {
	if v == "" {
		return false
	}
	_, err := strconv.ParseFloat(v, 64)
	return err == nil
}

// isDigit reports whether c is an ASCII digit.
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isLetter reports whether c is an ASCII letter.
func isLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

// writeColored writes text to b wrapped in the given color, or writes it
// verbatim when color is empty.
func writeColored(b *strings.Builder, color string, text []byte) {
	if len(text) == 0 {
		return
	}
	if color == "" {
		b.Write(text)
		return
	}
	b.WriteString(color)
	b.Write(text)
	b.WriteString(resetCode)
}
