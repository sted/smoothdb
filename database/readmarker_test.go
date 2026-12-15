package database

import (
	"net/http"
	"strings"
	"testing"
)

func TestReadMarkerPreference(t *testing.T) {
	for prefer, want := range map[string]bool{
		"":                         false,
		"count=exact":              false,
		"read-marker":              true,
		"count=exact, read-marker": true,
		"read-marker=1":            false,
	} {
		req, err := http.NewRequest("GET", "/orders", nil)
		if err != nil {
			t.Fatal(err)
		}
		if prefer != "" {
			req.Header.Set("Prefer", prefer)
		}
		if got := (PostgRestParser{}).getQueryOptions(req).ReadMarker; got != want {
			t.Errorf("Prefer %q: ReadMarker %v, want %v", prefer, got, want)
		}
	}
}

// The provider is the configured function, and there is none with no name:
// the preference is then ignored.
func TestReadMarkerQuery(t *testing.T) {
	saved := dbe.config.ReadMarkerFunction
	defer func() { dbe.config.ReadMarkerFunction = saved }()

	dbe.config.ReadMarkerFunction = ""
	if q := readMarkerQuery(); q != "" {
		t.Errorf("no function: %q", q)
	}
	dbe.config.ReadMarkerFunction = `my "clock".read_marker`
	if q, want := readMarkerQuery(), `SELECT "my ""clock"""."read_marker"()::text`; q != want {
		t.Errorf("got %s, want %s", q, want)
	}
}

func TestValidReadMarker(t *testing.T) {
	for marker, want := range map[string]bool{
		"0":  true,
		"42": true,
		"060159fe-ba00-45be-9be3-54ed82f120b4.60630356": true,
		"a.B_c~d-9":              true,
		strings.Repeat("a", 160): true,
		"":                       false,
		strings.Repeat("a", 161): false,
		"a b":                    false,
		"a,b":                    false,
		"a\r\nSet-Cookie: x=1":   false,
		"café":                   false,
		`"quoted"`:               false,
	} {
		if got := validReadMarker(marker); got != want {
			t.Errorf("%q: %v, want %v", marker, got, want)
		}
	}
}
