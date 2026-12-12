package crusoeprov

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

const resourceID = "33333333-3333-4333-8333-333333333333"

func bodyClient(t *testing.T, body string, status int) *Client {
	t.Helper()
	c, err := NewClient(fixture, transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatal("readback mutated state")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestOperationReadbackNeverConverts404IntoConcludedAbsence(t *testing.T) {
	c := bodyClient(t, `{"error":"secret-provider-message"}`, 404)
	_, err := c.VMOperation(t.Context(), project, resourceID)
	var api *APIError
	if !errors.As(err, &api) || api.Status != 404 || strings.Contains(err.Error(), "secret-provider-message") {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"operation_id":"` + resourceID + `","state":"IN_PROGRESS","started_at":"2026-12-12T01:00:00Z","completed_at":""}`,
		`{"operation_id":"` + resourceID + `","state":"FAILED","started_at":"2026-12-12T01:00:00Z","completed_at":"2026-12-12T01:01:00Z","result":{"message":"secret-provider-message"}}`,
	} {
		c := bodyClient(t, body, 200)
		op, err := c.VMOperation(t.Context(), project, resourceID)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(op)
		if strings.Contains(string(raw), "secret-provider-message") {
			t.Fatal("raw failure exposed")
		}
	}
	for _, body := range []string{
		`{"operation_id":"` + resourceID + `","state":"NEW_STATE","started_at":"2026-12-12T01:00:00Z"}`,
		`{"operation_id":"` + resourceID + `","state":"SUCCEEDED","started_at":"2026-12-12T01:00:00Z"}`,
		`{"operation_id":"` + resourceID + `","state":"FAILED","started_at":"2026-12-12T01:00:00Z","completed_at":"2025-01-01T01:00:00Z"}`,
		`{"operation_id":"` + project + `","state":"IN_PROGRESS","started_at":"2026-12-12T01:00:00Z"}`,
	} {
		if _, err := bodyClient(t, body, 200).VMOperation(t.Context(), project, resourceID); err == nil {
			t.Fatal("invalid operation accepted", body)
		}
	}
}

func TestTemplateReadbackHashesScriptsAndPreservesUnresolvedImageNames(t *testing.T) {
	body := `{"id":"` + resourceID + `","project_id":"` + project + `","type":"h100-80gb-sxm-ib.8x","location":"us-east1-a","image_name":"ubuntu:latest","startup_script":"private-bootstrap-token","shutdown_script":"private-shutdown-token"}`
	v, err := bodyClient(t, body, 200).Template(t.Context(), project, resourceID)
	if err != nil {
		t.Fatal(err)
	}
	if v.ImageName != "ubuntu:latest" || len(v.StartupSHA256) != 64 || len(v.ShutdownSHA256) != 64 {
		t.Fatal(v)
	}
	if v.DiskCount != nil || v.SharedVolumeCount != nil {
		t.Fatal("omitted child inventories became empty", v)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "private-bootstrap-token") || strings.Contains(string(raw), "private-shutdown-token") {
		t.Fatal("scripts exposed")
	}
	if _, err := bodyClient(t, strings.ReplaceAll(body, project, organization), 200).Template(t.Context(), project, resourceID); err == nil {
		t.Fatal("wrong-project template accepted")
	}
}

func TestVMPrivateAddressFactsRejectPublicExtraAndWrongNICs(t *testing.T) {
	base := `{"id":"` + resourceID + `","project_id":"` + project + `","type":"h100-80gb-sxm-ib.8x","location":"us-east1-a","disks":[],"network_interfaces":[{"id":"` + resourceID + `","network":"` + project + `","subnet":"` + organization + `","interface_type":"ethernet","ips":[{"private_ipv4":{"address":"10.20.30.40"},"public_ipv4":null}]}]}`
	v, err := bodyClient(t, base, 200).VMDetail(t.Context(), project, resourceID)
	if err != nil {
		t.Fatal(err)
	}
	if ip, err := v.PrivateIPv4(project, organization); err != nil || ip != "10.20.30.40" {
		t.Fatal(ip, err)
	}
	for _, body := range []string{
		strings.Replace(base, `"public_ipv4":null`, `"public_ipv4":{"address":"203.0.113.8"}`, 1),
		strings.Replace(base, "10.20.30.40", "203.0.113.8", 1),
		strings.Replace(base, `"interface_type":"ethernet"`, `"interface_type":"unknown"`, 1),
	} {
		v, err := bodyClient(t, body, 200).VMDetail(t.Context(), project, resourceID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.PrivateIPv4(project, organization); err == nil {
			t.Fatal("unsafe route accepted")
		}
	}
	if _, err := bodyClient(t, strings.Replace(base, `"project_id":"`+project, `"project_id":"`+organization, 1), 200).VMDetail(t.Context(), project, resourceID); err == nil {
		t.Fatal("wrong-project VM accepted")
	}
	for _, bad := range []string{
		strings.Replace(base, `,"public_ipv4":null`, "", 1),
		strings.Replace(base, `"public_ipv4":null`, `"public_ipv4":null,"public_ipv6":{"address":"2001:db8::1"}`, 1),
	} {
		if _, err := bodyClient(t, bad, 200).VMDetail(t.Context(), project, resourceID); err == nil {
			t.Fatal("unknown address absence/family accepted")
		}
	}
}
