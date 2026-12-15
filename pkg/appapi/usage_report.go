package appapi

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func (s *Server) orgUsageReport(w http.ResponseWriter, r *http.Request, exportCSV bool) {
	w.Header().Set("Cache-Control", "no-store")
	q, err := url.ParseQuery(r.URL.RawQuery)
	valid := err == nil && len(q["from"]) == 1 && len(q["to"]) == 1
	for key, values := range q {
		switch key {
		case "from", "to":
		case "app":
			valid = valid && len(values) == 1 && validName(values[0])
		case "page":
			valid = valid && !exportCSV && len(values) == 1 && values[0] == "1"
		case "cursor":
			valid = valid && !exportCSV && q.Get("page") == "1" && len(values) == 1 && values[0] != ""
		default:
			valid = false
		}
	}
	if !valid {
		reply(w, http.StatusBadRequest, nil, "from and to are required with an optional app filter; paged JSON accepts page=1 and a cursor")
		return
	}
	fromRaw, toRaw := q.Get("from"), q.Get("to")
	from, fromErr := time.Parse(time.RFC3339Nano, fromRaw)
	to, toErr := time.Parse(time.RFC3339Nano, toRaw)
	if fromErr != nil || toErr != nil || !strings.HasSuffix(fromRaw, "Z") || !strings.HasSuffix(toRaw, "Z") {
		reply(w, http.StatusBadRequest, nil, "from and to must be RFC 3339 UTC timestamps ending in Z")
		return
	}
	if exportCSV {
		s.orgUsageCSVExport(w, r, q.Get("app"), from, to)
		return
	}
	var report appdir.OrgUsageReport
	if q.Get("page") == "1" {
		report, err = s.orgs.OrgUsageWindowPage(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), from, to, q.Get("cursor"))
	} else {
		report, err = s.orgs.OrgUsageWindow(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), from, to)
	}
	switch {
	case errors.Is(err, appdir.ErrUsageWindowInvalid):
		reply(w, http.StatusBadRequest, nil, "use a nonempty UTC window of at most 31 days at microsecond precision")
	case errors.Is(err, appdir.ErrUsageReportTooLarge):
		reply(w, http.StatusUnprocessableEntity, nil, "window contains more than 1000 sessions, narrow it or filter by app")
	default:
		s.orgReply(w, http.StatusOK, report, err)
	}
}

func orgUsageCSV(report appdir.OrgUsageReport) ([]byte, error) {
	return orgUsageCSVPage(report, true, true)
}

func orgUsageCSVPage(report appdir.OrgUsageReport, header, total bool) ([]byte, error) {
	rows := make([][]string, 0, len(report.Sessions)+2)
	// org_id, revision_id and app_id (ADR-121) are appended so existing column positions stay fixed (OPS-01).
	if header {
		rows = append(rows, []string{
			"record_type", "session_id", "app", "replica_id", "started_at", "ended_at", "end_reason",
			"session_count", "session_minutes", "window_from", "window_to", "org_id", "revision_id", "app_id",
		})
	}
	from, to := report.From.Format(time.RFC3339Nano), report.To.Format(time.RFC3339Nano)
	for _, session := range report.Sessions {
		rows = append(rows, []string{
			"session", csvText(session.SessionID), csvText(session.App), csvText(session.ReplicaID),
			session.StartedAt.Format(time.RFC3339Nano), session.EndedAt.Format(time.RFC3339Nano), csvText(session.EndReason),
			"1", strconv.FormatFloat(session.SessionMinutes, 'g', -1, 64), from, to, csvText(session.OrgID), csvText(session.Revision), csvText(session.AppID),
		})
	}
	// Admissions that never connected: diagnostics with zero sessions and minutes billed.
	for _, u := range report.Unconnected {
		rows = append(rows, []string{
			"unconnected", csvText(u.SessionID), csvText(u.App), csvText(u.ReplicaID),
			"", u.EndedAt.Format(time.RFC3339Nano), csvText(u.EndReason), "0", "0", from, to, csvText(u.OrgID), csvText(u.Revision), csvText(u.AppID),
		})
	}
	if total {
		rows = append(rows, []string{
			"total", "", csvText(report.App), "", "", "", "",
			strconv.Itoa(report.SessionCount), strconv.FormatFloat(report.SessionMinutes, 'g', -1, 64), from, to, "", "", "",
		})
	}
	var buf bytes.Buffer
	err := csv.NewWriter(&buf).WriteAll(rows)
	return buf.Bytes(), err
}

func (s *Server) orgUsageCSVExport(w http.ResponseWriter, r *http.Request, app string, from, to time.Time) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	file, err := os.CreateTemp("", "sema-usage-*.csv")
	if err != nil {
		s.fail(w, err)
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()
	total := appdir.OrgUsageReport{From: from, To: to, App: app}
	cursor := ""
	first := true
	for {
		page, err := s.orgs.OrgUsageWindowPage(ctx, bearer(r), r.PathValue("org"), app, from, to, cursor)
		if errors.Is(err, appdir.ErrUsageWindowInvalid) {
			reply(w, http.StatusBadRequest, nil, "use a nonempty UTC window of at most 31 days at microsecond precision")
			return
		}
		if err != nil {
			s.orgReply(w, http.StatusOK, nil, err)
			return
		}
		total.App = page.App
		total.SessionCount += page.SessionCount
		total.SessionMinutes += page.SessionMinutes
		total.UnconnectedCount += page.UnconnectedCount
		data, err := orgUsageCSVPage(page, first, false)
		if err != nil {
			s.fail(w, err)
			return
		}
		if _, err = file.Write(data); err != nil {
			s.fail(w, err)
			return
		}
		size, err := file.Seek(0, io.SeekCurrent)
		if err != nil {
			s.fail(w, err)
			return
		}
		if size > 128<<20 {
			reply(w, http.StatusUnprocessableEntity, nil, "CSV export exceeds 128 MiB; narrow the window or filter by app")
			return
		}
		first = false
		if page.NextCursor == "" {
			break
		}
		if page.NextCursor == cursor {
			s.fail(w, errors.New("usage cursor did not advance"))
			return
		}
		cursor = page.NextCursor
	}
	footer, err := orgUsageCSVPage(total, false, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err = file.Write(footer); err != nil {
		s.fail(w, err)
		return
	}
	size, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="usage-report.csv"`)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	_, _ = io.Copy(w, file)
}

// Treat customer or worker-derived text as literal text when opening the CSV in a spreadsheet.
func csvText(value string) string {
	trimmed := strings.TrimLeftFunc(value, unicode.IsSpace)
	if trimmed == "" {
		return value
	}
	first, _ := utf8.DecodeRuneInString(trimmed)
	if strings.ContainsRune("=+-@＝＋－＠", first) || strings.ContainsAny(value[:len(value)-len(trimmed)], "\t\r\n") {
		return "'" + value
	}
	return value
}
