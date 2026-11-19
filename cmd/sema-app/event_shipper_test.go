package main

import (
	"strings"
	"testing"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestEventShipperWithoutClickHouseOnlyPrunes(t *testing.T) {
	s, err := eventShipper(nil, "", "analytics", envOf(nil))
	if err != nil || s.Sink != nil {
		t.Fatalf("shipper %+v %v", s, err)
	}
	if _, err := eventShipper(nil, "", "analytics", envOf(map[string]string{"SEMA_CLICKHOUSE_PASSWORD": "x"})); err == nil {
		t.Fatal("credentials without a URL accepted")
	}
}

func TestEventShipperValidatesClickHouseSettings(t *testing.T) {
	both := envOf(map[string]string{"SEMA_CLICKHOUSE_USER": "u", "SEMA_CLICKHOUSE_PASSWORD": "p"})
	s, err := eventShipper(nil, "http://127.0.0.1:8123", "analytics", both)
	if err != nil || s.Sink == nil {
		t.Fatalf("shipper %+v %v", s, err)
	}
	cases := []struct {
		url, db string
		env     map[string]string
	}{
		{"http://u:p@127.0.0.1:8123", "analytics", nil},
		{"http://127.0.0.1:8123", "bad-name", nil},
		{"http://127.0.0.1:8123", "analytics", map[string]string{"SEMA_CLICKHOUSE_USER": "u"}},
	}
	for _, c := range cases {
		if _, err := eventShipper(nil, c.url, c.db, envOf(c.env)); err == nil {
			t.Errorf("accepted %+v", c)
		} else if strings.Contains(err.Error(), "p@") {
			t.Errorf("error leaks credentials: %v", err)
		}
	}
}

func TestConsoleSeriesIsAbsentWithoutClickHouse(t *testing.T) {
	r, err := consoleSeries("", "analytics", envOf(nil))
	if err != nil || r != nil {
		t.Fatalf("reader %v %v", r, err)
	}
	if r, err := consoleSeries("http://127.0.0.1:8123", "analytics", envOf(nil)); err != nil || r == nil {
		t.Fatalf("reader %v %v", r, err)
	}
	if _, err := consoleSeries("http://127.0.0.1:8123", "analytics", envOf(map[string]string{"SEMA_CLICKHOUSE_PASSWORD": "p"})); err == nil {
		t.Fatal("half credentials accepted")
	}
}
