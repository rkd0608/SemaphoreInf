package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Plan 38 M7: the operator command sends the operator credential, names who asks and why, and
// refuses an incomplete clear before any request.
func TestGPUDeviceCommandListsAndClears(t *testing.T) {
	var got []string
	var body map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.EscapedPath()+" "+r.Header.Get("Authorization"))
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["reason"] == "conflict" {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"ok":false,"error":"only a quarantined GPU that no worker holds can be returned to service"}`))
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"ok":true,"data":{"health":"clearing"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"data":{"devices":[]}}`))
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_APP_ADMIN_TOKEN", "operator-token")

	var out bytes.Buffer
	if err := runGPUDevice([]string{"list"}, &out); err != nil || !strings.Contains(out.String(), `"devices"`) {
		t.Fatal(err, out.String())
	}
	gpu := "GPU-00000001-1234-1234-1234-123456789abc"
	out.Reset()
	if err := runGPUDevice([]string{"clear", "--host", "host-a", "--gpu", gpu, "--operator", "rakshit", "--reason", "reset and diagnostics passed"}, &out); err != nil || !strings.Contains(out.String(), "clearing") {
		t.Fatal(err, out.String())
	}
	want := []string{"GET /v1/operator/gpu-devices Bearer operator-token", "POST /v1/operator/hosts/host-a/gpus/" + gpu + "/clear Bearer operator-token"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") || body["operator"] != "rakshit" || body["reason"] != "reset and diagnostics passed" {
		t.Fatal(got, body)
	}
	if err := runGPUDevice([]string{"clear", "--host", "host-a", "--gpu", gpu, "--operator", "rakshit", "--reason", "conflict"}, &out); err == nil || !strings.Contains(err.Error(), "no worker holds") {
		t.Fatal("refusal not explained", err)
	}
	calls := len(got)
	for _, args := range [][]string{{}, {"reset"}, {"clear", "--host", "host-a", "--gpu", gpu, "--operator", "rakshit"}, {"clear", "--gpu", gpu, "--operator", "rakshit", "--reason", "x"}} {
		if err := runGPUDevice(args, &out); err == nil {
			t.Fatal("accepted", args)
		}
	}
	if len(got) != calls {
		t.Fatal("an incomplete command reached the API")
	}
	t.Setenv("SEMA_APP_ADMIN_TOKEN", "")
	if err := runGPUDevice([]string{"list"}, &out); err == nil {
		t.Fatal("ran without the operator credential")
	}
}
