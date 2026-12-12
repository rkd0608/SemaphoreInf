package crusoeprov

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCountSupportsActualProtobufEncodingWithoutLosingBounds(t *testing.T) {
	for _, s := range []string{`0`, `"0"`, `8`, `"8"`, `"9223372036854775807"`} {
		var n Count
		if err := json.Unmarshal([]byte(s), &n); err != nil {
			t.Fatal(s, err)
		}
	}
	for _, s := range []string{`-1`, `"-1"`, `1.5`, `"1.5"`, `1e3`, `null`, `"9223372036854775808"`} {
		var n Count
		if json.Unmarshal([]byte(s), &n) == nil {
			t.Fatal("accepted invalid count", s)
		}
	}
}
func TestQuotaHeadroomUsesExactCompleteEvidence(t *testing.T) {
	var q Quota
	if err := json.Unmarshal([]byte(`{"type":"H100","max":"8","used":"3","available":"7","usage_tracking":"QUOTA_USAGE_TRACKING_CENTRAL"}`), &q); err != nil {
		t.Fatal(err)
	}
	if n, err := q.Headroom(); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	q.Maximum = nil
	if _, err := q.Headroom(); err == nil {
		t.Fatal("missing bound accepted")
	}
}

func TestInventoryPaginationRefusesPartialAndWrongScope(t *testing.T) {
	const project = "11111111-1111-4111-8111-111111111111"
	cases := []struct {
		name      string
		bodies    []string
		wantError bool
	}{
		{"complete", []string{`{"items":[],"next_page_token":"next"}`, `{"items":[]}`}, false},
		{"repeated_token", []string{`{"items":[],"next_page_token":"next"}`, `{"items":[],"next_page_token":"next"}`}, true},
		{"missing_items", []string{`{}`}, true},
		{"wrong_project", []string{`{"items":[{"id":"22222222-2222-4222-8222-222222222222","project_id":"33333333-3333-4333-8333-333333333333"}]}`}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c, _ := NewClient(fixture, transport(func(r *http.Request) (*http.Response, error) {
				if calls >= len(tc.bodies) {
					t.Fatal("unexpected page")
				}
				if calls > 0 && r.URL.Query().Get("next_token") != "next" {
					t.Fatal("cursor missing")
				}
				body := tc.bodies[calls]
				calls++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			v, err := c.VMs(t.Context(), project)
			if (err != nil) != tc.wantError {
				t.Fatal(err)
			}
			if err != nil && v != nil {
				t.Fatal("partial inventory escaped")
			}
		})
	}
}
