package appapi

import (
	"bytes"
	"encoding/csv"
	"errors"
	"net/http"
	"net/url"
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
	if err != nil || len(q["from"]) != 1 || len(q["to"]) != 1 ||
		(len(q) != 2 && (len(q) != 3 || len(q["app"]) != 1 || !validName(q.Get("app")))) {
		reply(w, http.StatusBadRequest, nil, "from and to are required with an optional app filter")
		return
	}
	fromRaw, toRaw := q.Get("from"), q.Get("to")
	from, fromErr := time.Parse(time.RFC3339Nano, fromRaw)
	to, toErr := time.Parse(time.RFC3339Nano, toRaw)
	if fromErr != nil || toErr != nil || !strings.HasSuffix(fromRaw, "Z") || !strings.HasSuffix(toRaw, "Z") {
		reply(w, http.StatusBadRequest, nil, "from and to must be RFC 3339 UTC timestamps ending in Z")
		return
	}
	report, err := s.orgs.OrgUsageWindow(r.Context(), bearer(r), r.PathValue("org"), q.Get("app"), from, to)
	switch {
	case errors.Is(err, appdir.ErrUsageWindowInvalid):
		reply(w, http.StatusBadRequest, nil, "use a nonempty UTC window of at most 31 days at microsecond precision")
	case errors.Is(err, appdir.ErrUsageReportTooLarge):
		reply(w, http.StatusUnprocessableEntity, nil, "window contains more than 1000 sessions, narrow it or filter by app")
	case err != nil || !exportCSV:
		s.orgReply(w, http.StatusOK, report, err)
	default:
		data, err := orgUsageCSV(report)
		if err != nil {
			s.fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="usage-report.csv"`)
		_, _ = w.Write(data)
	}
}

func orgUsageCSV(report appdir.OrgUsageReport) ([]byte, error) {
	rows := make([][]string, 0, len(report.Sessions)+2)
	// org_id, revision_id and app_id (ADR-121) are appended so existing column positions stay fixed (OPS-01).
	rows = append(rows, []string{
		"record_type", "session_id", "app", "replica_id", "started_at", "ended_at", "end_reason",
		"session_count", "session_minutes", "window_from", "window_to", "org_id", "revision_id", "app_id",
	})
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
	rows = append(rows, []string{
		"total", "", csvText(report.App), "", "", "", "",
		strconv.Itoa(report.SessionCount), strconv.FormatFloat(report.SessionMinutes, 'g', -1, 64), from, to, "", "", "",
	})
	var buf bytes.Buffer
	err := csv.NewWriter(&buf).WriteAll(rows)
	return buf.Bytes(), err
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
