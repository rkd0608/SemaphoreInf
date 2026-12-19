package snapshot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestHooksDoNotFollowRedirects(t *testing.T) {
	var hit atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Add(1)
		_, _ = w.Write([]byte(`{"is_sleeping":true}`))
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	ctx := context.Background()
	hooks := map[string]EngineHook{
		"http default client": HTTPHook{PauseURL: redirect.URL + "/pause", ResumeURL: redirect.URL + "/resume"},
		"http custom client":  HTTPHook{PauseURL: redirect.URL + "/pause", ResumeURL: redirect.URL + "/resume", Client: &http.Client{}},
		"vllm default client": VLLMSleep{BaseURL: redirect.URL},
		"vllm custom client":  VLLMSleep{BaseURL: redirect.URL, Client: &http.Client{}},
	}
	for name, h := range hooks {
		if err := h.Pause(ctx); err == nil {
			t.Errorf("%s: pause through a redirect succeeded", name)
		}
		if err := h.Resume(ctx); err == nil {
			t.Errorf("%s: resume through a redirect succeeded", name)
		}
	}
	if n := hit.Load(); n != 0 {
		t.Errorf("redirect target reached %d times", n)
	}
	if c := newClient(0); c.CheckRedirect == nil {
		t.Error("newClient follows redirects")
	}
}
