package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"net/http"
	"net/url"
	"strings"
)

// Fetch complete reports before publishing any stdout. A bound or later-page failure
// fails the whole command; cursor loops are invalid, never a successful partial report.
func requestCompleteCLIReport(ctx context.Context, client *http.Client, endpoint, token, kind string) ([]byte, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("page", "1")
	seen := map[string]bool{}
	var items []json.RawMessage
	var report appdir.OrgUsageReport
	totalBytes := 0
	for page := 0; page < 10000; page++ {
		u.RawQuery = q.Encode()
		data, err := requestCLIAPI(ctx, client, http.MethodGet, u.String(), token, nil, "", true)
		if err != nil {
			return nil, err
		}
		totalBytes += len(data)
		if totalBytes > 64<<20 {
			return nil, errors.New("complete report exceeds 64 MiB; select a smaller usage window or use cursor pages")
		}
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(data, &env) != nil {
			return nil, errors.New("invalid paged API envelope")
		}
		var cursor string
		if kind == "usage" {
			var part appdir.OrgUsageReport
			if json.Unmarshal(env.Data, &part) != nil {
				return nil, errors.New("invalid usage page")
			}
			if page == 0 {
				report.From, report.To, report.App = part.From, part.To, part.App
			}
			report.Sessions = append(report.Sessions, part.Sessions...)
			report.Unconnected = append(report.Unconnected, part.Unconnected...)
			report.SessionCount += part.SessionCount
			report.SessionMinutes += part.SessionMinutes
			report.UnconnectedCount += part.UnconnectedCount
			cursor = part.NextCursor
		} else {
			// Legacy fixture/small-server arrays remain compatible; production returns pages.
			if strings.HasPrefix(strings.TrimSpace(string(env.Data)), "[") {
				var part []json.RawMessage
				if json.Unmarshal(env.Data, &part) != nil {
					return nil, errors.New("invalid list")
				}
				items = append(items, part...)
			} else {
				var part map[string]json.RawMessage
				if json.Unmarshal(env.Data, &part) != nil {
					return nil, errors.New("invalid list page")
				}
				var rows []json.RawMessage
				if part[kind] == nil || json.Unmarshal(part[kind], &rows) != nil {
					return nil, errors.New("invalid list items")
				}
				items = append(items, rows...)
				if raw := part["next_cursor"]; raw != nil && json.Unmarshal(raw, &cursor) != nil {
					return nil, errors.New("invalid list cursor")
				}
			}
		}
		if cursor == "" {
			if kind == "usage" {
				return json.Marshal(map[string]any{"ok": true, "data": report})
			}
			if items == nil {
				items = []json.RawMessage{}
			}
			return json.Marshal(map[string]any{"ok": true, "data": items})
		}
		if seen[cursor] {
			return nil, errors.New("API repeated pagination cursor")
		}
		seen[cursor] = true
		q.Set("cursor", cursor)
	}
	return nil, errors.New("complete report exceeds 10000 pages; use cursor pages")
}
func completeCLIReportKind(method, path string) string {
	if method != http.MethodGet {
		return ""
	}
	u, _ := url.Parse(path)
	if u == nil {
		return ""
	}
	switch {
	case u.Path == "/v1/orgs":
		return "organizations"
	case strings.HasSuffix(u.Path, "/members"):
		return "members"
	case strings.HasSuffix(u.Path, "/usage/report"):
		return "usage"
	}
	return ""
}
