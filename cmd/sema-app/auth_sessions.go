package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/semaphoreinf/platform/pkg/appauth"
)

// maxAuthResponse bounds a hosted authentication reply; a session list is the largest.
const maxAuthResponse = 64 << 10

var (
	deviceLabelPattern = regexp.MustCompile(`^[A-Za-z0-9 ._/-]{1,64}$`)
	sessionIDPattern   = regexp.MustCompile(`^hs_[0-9a-f]{24}$`)
)

func validDeviceLabel(label string) bool { return deviceLabelPattern.MatchString(label) }

// deviceLabel is the label a CLI session is stored with (ADR-097): the one given, or this
// CLI's OS and architecture. Never the hostname, which can name a person.
func deviceLabel(given string) string {
	if given != "" {
		return given
	}
	return runtime.GOOS + "/" + runtime.GOARCH
}

// cliSessionsRequest is `auth sessions`: list, or revoke one ID, or revoke every other one.
type cliSessionsRequest struct {
	revoke, others bool
	id             string
}

func (r cliSessionsRequest) validate(action string) error {
	if action != "sessions" {
		if r.revoke || r.others {
			return usageError("--others applies to auth sessions revoke only")
		}
		return nil
	}
	switch {
	case !r.revoke && r.others:
		return usageError("--others applies to auth sessions revoke only")
	case r.revoke && (r.id == "") == !r.others:
		return usageError("auth sessions revoke takes one session ID or --others")
	case r.id != "" && !sessionIDPattern.MatchString(r.id):
		return usageError("a session ID looks like hs_ followed by 24 hex digits; see auth sessions")
	}
	return nil
}

type hostedSessionRow struct {
	ID                string     `json:"id"`
	Kind              string     `json:"kind"`
	Label             string     `json:"label,omitempty"`
	IssuedAt          time.Time  `json:"issued_at"`
	LastUsedAt        *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt         time.Time  `json:"expires_at"`
	AbsoluteExpiresAt *time.Time `json:"absolute_expires_at,omitempty"`
	Current           bool       `json:"current"`
}

// executeCLISessions lists or revokes the signed-in person's hosted sessions (ADR-097).
func executeCLISessions(ctx context.Context, origin string, client *http.Client, credentials cliCredentialStore,
	req cliSessionsRequest, stdout io.Writer, jsonOutput bool,
) error {
	token, err := credentials.load(ctx, origin)
	if err != nil {
		return err
	}
	switch {
	case req.others:
		var result struct {
			Revoked int `json:"revoked"`
		}
		if err := authRequest(ctx, client, http.MethodPost, origin+appauth.SessionsPath+"/revoke-others", token, struct{}{}, &result); err != nil {
			return err
		}
		if jsonOutput {
			return json.NewEncoder(stdout).Encode(map[string]any{"origin": origin, "revoked": result.Revoked})
		}
		_, err := fmt.Fprintf(stdout, "Ended %d other session(s) on %s\n", result.Revoked, origin)
		return err
	case req.id != "":
		var result struct {
			Current bool `json:"current"`
		}
		err := authRequest(ctx, client, http.MethodDelete, origin+appauth.SessionsPath+"/"+url.PathEscape(req.id), token, nil, &result)
		var status cliHTTPError
		if errors.As(err, &status) && status.status == http.StatusNotFound {
			return fmt.Errorf("no session %s among yours on %s", req.id, origin)
		}
		if err != nil {
			return err
		}
		// Ending this CLI's own session is a sign-out: forget the token too.
		if result.Current {
			if err := credentials.remove(ctx, origin); err != nil {
				return err
			}
		}
		if jsonOutput {
			return json.NewEncoder(stdout).Encode(map[string]any{"origin": origin, "revoked": req.id, "signed_out": result.Current})
		}
		message := "Ended session " + req.id
		if result.Current {
			message += " (this CLI is now signed out)"
		}
		_, err = fmt.Fprintln(stdout, message)
		return err
	}
	var sessions []hostedSessionRow
	if err := authRequest(ctx, client, http.MethodGet, origin+appauth.SessionsPath, token, nil, &sessions); err != nil {
		return err
	}
	if jsonOutput {
		return json.NewEncoder(stdout).Encode(map[string]any{"origin": origin, "sessions": sessions})
	}
	if m := writerMode(stdout); m.Interactive {
		_, err := fmt.Fprintln(stdout, strings.Join(sessionsScreen(m, origin, sessions, time.Now()), "\n"))
		return err
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	// The table buffers; Flush reports any write failure.
	_, _ = fmt.Fprintln(table, "ID\tKIND\tDEVICE\tSIGNED IN\tLAST USED\tEXPIRES\t")
	for _, s := range sessions {
		last := "-"
		if s.LastUsedAt != nil {
			last = s.LastUsedAt.Local().Format(time.DateTime)
		}
		id := s.ID
		if s.Current {
			id += " (this CLI)"
		}
		label := s.Label
		if label == "" {
			label = "-"
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t\n", id, s.Kind, label,
			s.IssuedAt.Local().Format(time.DateTime), last, s.ExpiresAt.Local().Format(time.DateTime))
	}
	return table.Flush()
}
