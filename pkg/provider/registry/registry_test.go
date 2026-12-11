package registry

import (
	"encoding/json"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"testing"
)

func TestIndependentAdapterRegistersWithoutCoreChangesOrCredentialLoad(t *testing.T) {
	r := New()
	calls := 0
	adapter := Adapter{Version: Version, Configure: func(json.RawMessage) (Factory, error) {
		return func() (appdir.Provider, error) { calls++; return nil, nil }, nil
	}}
	if err := r.Register("third-cloud", adapter); err != nil {
		t.Fatal(err)
	}
	f, err := r.Adapters()["third-cloud"].Configure(json.RawMessage(`{}`))
	if err != nil || calls != 0 {
		t.Fatal("configuration loaded provider credentials")
	}
	if _, err = f(); err != nil || calls != 1 {
		t.Fatal("factory not invoked")
	}
	if r.Register("third-cloud", adapter) == nil || r.Register("bad/cloud", adapter) == nil || r.Register("v2", Adapter{Version: 2, Configure: adapter.Configure}) == nil {
		t.Fatal("invalid extension accepted")
	}
	delete(r.Adapters(), "third-cloud")
	if len(r.Adapters()) != 1 {
		t.Fatal("registry state escaped")
	}
}
