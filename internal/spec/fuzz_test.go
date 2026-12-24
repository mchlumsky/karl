package spec

import "testing"

// FuzzDetectFormat checks the format sniffer against arbitrary bytes: it must
// not panic, and its return values must be consistent — a nil error always
// comes with a known format ("openapi" or "swagger"), and any error comes
// with "unknown".
func FuzzDetectFormat(f *testing.F) {
	for _, seed := range []string{
		"", " ", "\n", "openapi: 3.0.0", "swagger: \"2.0\"",
		`{"openapi": "3.1.0"}`, `{"swagger": "2.0"}`, "not yaml: [",
		"# just a comment", "- a\n- b\n", "key: value\nother: 1",
		"\x00\x01\x02", "openapi:", "swagger: 2.0\ninfo: x",
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		format, err := detectFormat(data)

		switch {
		case err == nil && format != "openapi" && format != "swagger":
			t.Fatalf("detectFormat(%q) = (%q, nil), want a known format", data, format)
		case err != nil && format != "unknown":
			t.Fatalf("detectFormat(%q) = (%q, %v), want unknown on error", data, format, err)
		}
	})
}
