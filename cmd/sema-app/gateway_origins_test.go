package main

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestSplitOriginsTrimsAndDropsEmpty(t *testing.T) {
	got := splitOrigins(" https://a.example.com, ,http://localhost:3000 ,")
	if want := []string{"https://a.example.com", "http://localhost:3000"}; !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	if splitOrigins("") != nil {
		t.Fatal("empty flag produced origins")
	}
}

// A malformed origin is refused before the gateway touches the directory (store is nil here).
func TestDurableGatewayRefusesMalformedAllowedOriginsFirst(t *testing.T) {
	for _, origins := range [][]string{{"https://app.example.com/"}, {"*"}, {"HTTPS://APP.example.com"}} {
		err := runDurableGateway(context.Background(), nil, "gw", "127.0.0.1:0", time.Second, admissionBounds{queue: time.Second}, drainBounds{}, true, false, origins, nil, nil, workerPathConfig{mode: "dial"}, false)
		if err == nil {
			t.Fatalf("accepted %q", origins)
		}
	}
}
