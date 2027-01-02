package nametpl

import (
	"testing"
)

func TestParseRejectsInvalidSyntax(t *testing.T) {
	if _, err := Parse("{{ .OperationID"); err == nil {
		t.Error("Parse of unterminated action = nil error, want error")
	}
	if _, err := Parse("{{ kebab .OperationID }}"); err != nil {
		t.Errorf("Parse of valid template = %v, want nil", err)
	}
}

func TestRender(t *testing.T) {
	data := Data{
		APIName:      "petstore",
		OperationID:  "getPetById",
		Method:       "GET",
		Path:         "/pets/{petId}",
		Tags:         []string{"pet", "store"},
		PathParams:   []string{"petId"},
		QueryParams:  []string{"limit", "tag"},
		HeaderParams: []string{"X-Api-Key"},
		CookieParams: []string{"session"},
	}

	tests := []struct {
		tmpl string
		want string
	}{
		{"{{ .OperationID }}", "getPetById"},
		{"{{ kebab .OperationID }}", "get-pet-by-id"},
		{"{{ lower .Method }}-{{ kebab .OperationID }}", "get-get-pet-by-id"},
		{"{{ upper .Method }}", "GET"},
		{"{{ join .Tags \"/\" }}", "pet/store"},
		{"{{ .APIName }}", "petstore"},
		{"{{ .Path }}", "/pets/{petId}"},
		{"{{ index .PathParams 0 }}", "petId"},
		{"{{ len .QueryParams }}", "2"},
		{"{{ .OperationID }}{{ if .Tags }}-tagged{{ end }}", "getPetById-tagged"},
	}

	for _, tt := range tests {
		t.Run(tt.tmpl, func(t *testing.T) {
			tmpl, err := Parse(tt.tmpl)
			if err != nil {
				t.Fatalf("Parse(%q) = %v, want nil", tt.tmpl, err)
			}
			got, err := Render(tmpl, data)
			if err != nil {
				t.Fatalf("Render(%q) = %v, want nil", tt.tmpl, err)
			}
			if got != tt.want {
				t.Errorf("Render(%q) = %q, want %q", tt.tmpl, got, tt.want)
			}
		})
	}
}

func TestRenderMissingFieldErrors(t *testing.T) {
	tmpl, err := Parse("{{ .Nope }}")
	if err != nil {
		t.Fatalf("Parse = %v, want nil", err)
	}
	if got, err := Render(tmpl, Data{}); err == nil {
		t.Errorf("Render of template referencing a missing field = %q, want error", got)
	}
}

func TestToKebabCase(t *testing.T) {
	tests := []struct{ input, want string }{
		{"getUserProfile", "get-user-profile"},
		{"listPets", "list-pets"},
		{"PascalCase", "pascal-case"},
		{"already-kebab", "already-kebab"},
		{"petID", "pet-id"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := ToKebabCase(tt.input); got != tt.want {
			t.Errorf("ToKebabCase(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}
