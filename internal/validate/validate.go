// Package validate enforces the constraints a spec declares for request
// parameters: required-ness, enum membership, pattern, and numeric bounds.
// Every check is client-side: the --force flag (see main) skips validation
// entirely so the request is sent exactly as the user composed it.
package validate

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/mchlumsky/karl/internal/spec"
)

// Required returns an error listing every missing required parameter, or nil
// when none is missing. Each entry of missing is a human-readable description
// of one missing parameter (e.g. "--q-limit"); entries are reported in the
// order given.
func Required(missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	noun := "parameter"
	if len(missing) > 1 {
		noun = "parameters"
	}
	return fmt.Errorf("missing required %s: %s", noun, strings.Join(missing, ", "))
}

// Value checks value against the constraints the spec declares for a
// parameter: enum membership, pattern, and numeric type-ness and bounds. It
// returns nil when info is nil or declares no constraint that value violates.
// name is the parameter's human-readable name used in error messages (e.g.
// "--q-limit").
//
// Numeric bounds follow the zero convention of spec.MinMaxInfo: a bound equal
// to zero is treated as "not declared" and is not enforced, so a spec
// declaring minimum: 0 or maximum: 0 does not constrain the value.
func Value(name string, info *spec.SchemaInfo, value string) error {
	if info == nil {
		return nil
	}
	if err := checkEnum(name, info, value); err != nil {
		return err
	}
	if err := checkPattern(name, info, value); err != nil {
		return err
	}
	return checkNumber(name, info, value)
}

// checkEnum enforces enum membership: the value must be one of the values the
// schema declares.
func checkEnum(name string, info *spec.SchemaInfo, value string) error {
	if len(info.Enum) == 0 {
		return nil
	}
	for _, allowed := range info.Enum {
		if allowed == value {
			return nil
		}
	}
	return fmt.Errorf("invalid value for %s: %q is not one of the allowed values: %s",
		name, value, strings.Join(info.Enum, ", "))
}

// checkPattern enforces the schema's pattern. A pattern that does not compile
// is skipped rather than failing the request: a malformed pattern in the spec
// must not block requests.
func checkPattern(name string, info *spec.SchemaInfo, value string) error {
	if info.Pattern == "" {
		return nil
	}
	re, err := regexp.Compile(info.Pattern)
	if err != nil {
		return nil
	}
	if !re.MatchString(value) {
		return fmt.Errorf("invalid value for %s: %q does not match the required pattern %q",
			name, value, info.Pattern)
	}
	return nil
}

// checkNumber enforces numeric type-ness and bounds for integer and number
// parameters. NaN and the infinities are rejected: they are not JSON numbers.
func checkNumber(name string, info *spec.SchemaInfo, value string) error {
	if info.JSONType != "integer" && info.JSONType != "number" {
		return nil
	}
	notNumeric := fmt.Errorf("invalid value for %s: %q is not %s", name, value, numericNoun(info.JSONType))
	f, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return notNumeric
	}
	if info.JSONType == "integer" && f != math.Trunc(f) {
		return notNumeric
	}
	if mm := info.MinMax; mm != nil {
		if mm.Min != 0 && f < mm.Min {
			return fmt.Errorf("invalid value for %s: %s is below the minimum %g", name, value, mm.Min)
		}
		if mm.Max != 0 && f > mm.Max {
			return fmt.Errorf("invalid value for %s: %s is above the maximum %g", name, value, mm.Max)
		}
	}
	return nil
}

// numericNoun returns the article-free name of the numeric type used in error
// messages.
func numericNoun(jsonType string) string {
	if jsonType == "integer" {
		return "an integer"
	}
	return "a number"
}
