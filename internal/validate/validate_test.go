package validate

import (
	"strings"
	"testing"

	"github.com/mchlumsky/karl/internal/spec"
)

func TestRequired(t *testing.T) {
	if err := Required(nil); err != nil {
		t.Errorf("Required(nil) = %v, want nil", err)
	}
	if err := Required([]string{}); err != nil {
		t.Errorf("Required(empty) = %v, want nil", err)
	}

	err := Required([]string{"--q-limit"})
	if err == nil {
		t.Fatal("Required(one) = nil, want error")
	}
	if !strings.Contains(err.Error(), `missing required parameter: --q-limit`) {
		t.Errorf("Required(one) = %q, want it to name the singular noun and the flag", err)
	}

	err = Required([]string{"--q-limit", "--c-session"})
	if err == nil {
		t.Fatal("Required(two) = nil, want error")
	}
	if !strings.Contains(err.Error(), `missing required parameters: --q-limit, --c-session`) {
		t.Errorf("Required(two) = %q, want it to list every missing flag in order", err)
	}
}

func TestValueNilSchema(t *testing.T) {
	if err := Value("--q-x", nil, "anything"); err != nil {
		t.Errorf("Value with nil schema = %v, want nil", err)
	}
}

func TestValueEnum(t *testing.T) {
	info := &spec.SchemaInfo{Enum: []string{"all", "open", "closed"}}
	if err := Value("--q-filter", info, "open"); err != nil {
		t.Errorf("Value(enum member) = %v, want nil", err)
	}
	err := Value("--q-filter", info, "bogus")
	if err == nil {
		t.Fatal("Value(enum non-member) = nil, want error")
	}
	for _, want := range []string{"--q-filter", "bogus", "all, open, closed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Value(enum non-member) = %q, want it to contain %q", err, want)
		}
	}
}

func TestValuePattern(t *testing.T) {
	info := &spec.SchemaInfo{Pattern: "^[a-f0-9-]+$"}
	if err := Value("--h-x-id", info, "abc-123"); err != nil {
		t.Errorf("Value(pattern match) = %v, want nil", err)
	}
	err := Value("--h-x-id", info, "ABC!")
	if err == nil {
		t.Fatal("Value(pattern mismatch) = nil, want error")
	}
	if !strings.Contains(err.Error(), "does not match the required pattern") {
		t.Errorf("Value(pattern mismatch) = %q, want pattern complaint", err)
	}
}

func TestValuePatternInvalidSkipped(t *testing.T) {
	// A malformed pattern must not block the request.
	info := &spec.SchemaInfo{Pattern: "([a-z"}
	if err := Value("--q-x", info, "anything"); err != nil {
		t.Errorf("Value with invalid pattern = %v, want nil (skipped)", err)
	}
}

func TestValueIntegerBounds(t *testing.T) {
	info := &spec.SchemaInfo{
		JSONType: "integer",
		MinMax:   &spec.MinMaxInfo{Min: 1, Max: 100},
	}
	for _, ok := range []string{"1", "50", "100"} {
		if err := Value("--q-limit", info, ok); err != nil {
			t.Errorf("Value(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"0", "101", "-5", "abc", "1.5", "NaN", "Inf"} {
		if err := Value("--q-limit", info, bad); err == nil {
			t.Errorf("Value(%q) = nil, want error", bad)
		}
	}
}

func TestValueNumberBounds(t *testing.T) {
	info := &spec.SchemaInfo{
		JSONType: "number",
		MinMax:   &spec.MinMaxInfo{Min: 0.5},
	}
	if err := Value("--q-threshold", info, "0.5"); err != nil {
		t.Errorf("Value(min only, at min) = %v, want nil", err)
	}
	if err := Value("--q-threshold", info, "2.5"); err != nil {
		t.Errorf("Value(min only, above min) = %v, want nil", err)
	}
	// An undeclared maximum (zero convention) must not reject large values.
	if err := Value("--q-threshold", info, "1000000"); err != nil {
		t.Errorf("Value(min only, huge) = %v, want nil", err)
	}
	if err := Value("--q-threshold", info, "0.1"); err == nil {
		t.Error("Value(min only, below min) = nil, want error")
	}
	if err := Value("--q-threshold", info, "abc"); err == nil {
		t.Error("Value(min only, non-numeric) = nil, want error")
	}
	// Integers are valid numbers.
	if err := Value("--q-threshold", info, "3"); err != nil {
		t.Errorf("Value(number, integer string) = %v, want nil", err)
	}
}

func TestValueZeroBoundsNotEnforced(t *testing.T) {
	// The zero convention: a bound equal to zero means "not declared".
	info := &spec.SchemaInfo{JSONType: "integer", MinMax: &spec.MinMaxInfo{}}
	if err := Value("--q-x", info, "-5"); err != nil {
		t.Errorf("Value(zero bounds, negative) = %v, want nil (not enforced)", err)
	}
	if err := Value("--q-x", info, "1000000"); err != nil {
		t.Errorf("Value(zero bounds, large) = %v, want nil (not enforced)", err)
	}
}

func TestValueNonNumericTypeIgnoresBounds(t *testing.T) {
	info := &spec.SchemaInfo{
		JSONType: "string",
		MinMax:   &spec.MinMaxInfo{Min: 1, Max: 2},
	}
	if err := Value("--q-x", info, "abc"); err != nil {
		t.Errorf("Value(string type) = %v, want nil", err)
	}
}

func TestNumericNoun(t *testing.T) {
	if got := numericNoun("integer"); got != "an integer" {
		t.Errorf("numericNoun(integer) = %q", got)
	}
	if got := numericNoun("number"); got != "a number" {
		t.Errorf("numericNoun(number) = %q", got)
	}
}
