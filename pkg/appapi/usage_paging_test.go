package appapi

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type usagePagingStore struct {
	organizationStore
	calls          int
	failAfterFirst bool
}

func (s *usagePagingStore) OrgUsageWindowPage(ctx context.Context, token, org, app string, from, to time.Time, cursor string) (appdir.OrgUsageReport, error) {
	s.calls++
	if token != "reader" || org != "org_test" {
		return appdir.OrgUsageReport{}, appdir.ErrUnauthorized
	}
	if s.failAfterFirst && cursor != "" {
		return appdir.OrgUsageReport{}, appdir.ErrUnauthorized
	}
	start := 0
	if cursor != "" {
		var err error
		start, err = strconv.Atoi(cursor)
		if err != nil {
			return appdir.OrgUsageReport{}, appdir.ErrUsageWindowInvalid
		}
	}
	page := appdir.OrgUsageReport{From: from, To: to, App: app, Sessions: []appdir.OrgUsageSession{}, Unconnected: []appdir.OrgUsageUnconnected{}}
	end := min(start+1000, 6001)
	for i := start; i < end; i++ {
		page.Sessions = append(page.Sessions, appdir.OrgUsageSession{SessionID: fmt.Sprint(i), OrgID: org, App: app, StartedAt: from, EndedAt: from.Add(time.Minute), SessionMinutes: 1})
	}
	page.SessionCount = len(page.Sessions)
	page.SessionMinutes = float64(page.SessionCount)
	if end < 6001 {
		page.NextCursor = strconv.Itoa(end)
	}
	return page, nil
}

func TestUsageCSVExportsAllPagesAndDoesNotSendPartialSuccess(t *testing.T) {
	for _, fail := range []bool{false, true} {
		store := &usagePagingStore{failAfterFirst: fail}
		s := &Server{orgs: store}
		r := httptest.NewRequest("GET", "/usage/report.csv?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z&app=echo", nil)
		r.SetPathValue("org", "org_test")
		r.Header.Set("Authorization", "Bearer reader")
		w := httptest.NewRecorder()
		s.orgUsageReport(w, r, true)
		if fail {
			if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "record_type") || w.Header().Get("Content-Type") == "text/csv; charset=utf-8" {
				t.Fatal("partial CSV escaped", w.Code, w.Body.String())
			}
			continue
		}
		if w.Code != 200 || store.calls != 7 {
			t.Fatal("export", w.Code, store.calls, w.Body.String())
		}
		rows, err := csv.NewReader(w.Body).ReadAll()
		if err != nil || len(rows) != 6003 {
			t.Fatal("missing CSV rows", len(rows), err)
		}
		if rows[len(rows)-1][0] != "total" || rows[len(rows)-1][7] != "6001" || rows[len(rows)-1][8] != "6001" {
			t.Fatal("wrong CSV totals", rows[len(rows)-1])
		}
	}
}

func TestUsageJSONPagingValidation(t *testing.T) {
	for _, suffix := range []string{"&page=1", "&page=1&cursor=1000", "&cursor=1000", "&page=2", "&page=1&page=1", "&unknown=1"} {
		store := &usagePagingStore{}
		s := &Server{orgs: store}
		r := httptest.NewRequest("GET", "/usage/report?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z"+suffix, nil)
		r.SetPathValue("org", "org_test")
		r.Header.Set("Authorization", "Bearer reader")
		w := httptest.NewRecorder()
		s.orgUsageReport(w, r, false)
		values, _ := url.ParseQuery(strings.TrimPrefix(suffix, "&"))
		valid := suffix == "&page=1" || suffix == "&page=1&cursor=1000"
		if valid && (w.Code != 200 || store.calls != 1) {
			t.Fatal(suffix, w.Code, w.Body.String())
		}
		if !valid && (w.Code != 400 || store.calls != 0) {
			t.Fatal(values, w.Code, w.Body.String())
		}
	}
}
