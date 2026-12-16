package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCompleteCLIUsage6001AndLaterFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			calls := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") != "1" {
					t.Error("missing paging")
				}
				calls++
				if fail && calls == 2 {
					http.Error(w, "fixture later failure", 500)
					return
				}
				start := 0
				if c := r.URL.Query().Get("cursor"); c != "" {
					fmt.Sscanf(c, "cursor%d", &start)
				}
				p := appdir.OrgUsageReport{}
				end := min(start+1000, 6001)
				for i := start; i < end; i++ {
					p.Sessions = append(p.Sessions, appdir.OrgUsageSession{SessionID: fmt.Sprint(i), SessionMinutes: 1})
				}
				p.SessionCount = end - start
				p.SessionMinutes = float64(end - start)
				if end < 6001 {
					p.NextCursor = fmt.Sprintf("cursor%d", end)
				}
				json.NewEncoder(w).Encode(map[string]any{"data": p})
			}))
			defer s.Close()
			data, err := requestCompleteCLIReport(context.Background(), s.Client(), s.URL+"/usage/report", "dummy", "usage")
			if fail {
				if err == nil || data != nil {
					t.Fatalf("published partial result %s %v", data, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var env struct{ Data appdir.OrgUsageReport }
			if json.Unmarshal(data, &env) != nil || env.Data.SessionCount != 6001 || env.Data.SessionMinutes != 6001 || len(env.Data.Sessions) != 6001 {
				t.Fatal("incomplete report")
			}
			seen := map[string]bool{}
			for _, row := range env.Data.Sessions {
				if seen[row.SessionID] {
					t.Fatal("duplicate")
				}
				seen[row.SessionID] = true
			}
		})
	}
}
