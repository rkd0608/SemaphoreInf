package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// orgIDPattern is the form of an organization ID in a reply (org_ and 64 hex digits).
var orgIDPattern = regexp.MustCompile(`^org_[0-9a-f]{64}$`)

// consoleHost is the console's host for an API host: a separate api.* host has its console at
// console.* beside it (api.semafore.app → console.semafore.app); any other host serves both.
func consoleHost(apiHost string) string {
	if rest, ok := strings.CutPrefix(strings.ToLower(apiHost), "api."); ok && rest != "" {
		return "console." + rest
	}
	return apiHost
}

// consoleOrigin applies consoleHost to an exact API origin.
func consoleOrigin(apiOrigin string) string {
	u, err := url.Parse(apiOrigin)
	if err != nil || u.Host == "" {
		return apiOrigin
	}
	return u.Scheme + "://" + consoleHost(u.Host)
}

// consoleLink is the console page for a successful organization command (ADR-099), on the
// console's host beside the API (consoleHost), or "" when there is none. reply is the API's reply, used only to
// find a newly created organization's ID.
func consoleLink(base, command, verb, org, app string, reply []byte) string {
	origin, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || (origin.Scheme != "https" && origin.Scheme != "http") || origin.Host == "" || origin.User != nil {
		return ""
	}
	page := func(segments ...string) string {
		escaped := make([]string, len(segments))
		for i, s := range segments {
			escaped[i] = url.PathEscape(s)
		}
		return origin.Scheme + "://" + consoleHost(origin.Host) + "/" + strings.Join(escaped, "/")
	}
	switch command + " " + verb {
	case "org create":
		var created struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if json.Unmarshal(reply, &created) != nil || !orgIDPattern.MatchString(created.Data.ID) {
			return ""
		}
		return page(created.Data.ID)
	case "org list":
		return page()
	}
	if org == "" {
		return "" // legacy tenant commands have no console
	}
	switch command + " " + verb {
	case "app deploy", "deployment stage", "deployment list", "deployment status", "deployment cancel",
		"deployment promote", "deployment revision", "deployment rollback":
		return withApp(page, org, app, "deployments")
	case "app status", "app pause", "app resume", "app suspend", "session grant", "session end":
		return withApp(page, org, app, "")
	case "app logs":
		return withApp(page, org, app, "logs")
	case "app diagnostics":
		return withApp(page, org, app, "diagnostics")
	case "app list":
		return page(org, "apps")
	case "app usage":
		return page(org, "usage")
	case "org members", "org member-role", "org member-remove", "org transfer-ownership", "invite create":
		return page(org, "team")
	case "invite redeem":
		return page(org)
	case "org rename", "org archive", "org archive-status":
		return page(org, "settings")
	case "org audit":
		return page(org, "audit")
	case "org-key create", "org-key list", "org-key revoke":
		return page(org, "keys")
	}
	return "" // secrets have no console page yet (Plan 21 P21-4)
}

func withApp(page func(...string) string, org, app, tab string) string {
	if app == "" {
		return ""
	}
	if tab == "" {
		return page(org, "apps", app)
	}
	return page(org, "apps", app, tab)
}

// withConsoleLink reports link the ADR-099 way: one stderr line in the default mode, or a
// console_url field in a JSON object reply. stdout's result is otherwise unchanged.
func withConsoleLink(reply []byte, link string, jsonOutput bool, stderr io.Writer) []byte {
	if link == "" {
		return reply
	}
	if !jsonOutput {
		_, _ = fmt.Fprintln(stderr, "View in the console: "+link)
		return reply
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(reply, &fields) != nil || fields == nil {
		return reply
	}
	encoded, err := json.Marshal(link)
	if err != nil {
		return reply
	}
	fields["console_url"] = encoded
	out, err := json.Marshal(fields)
	if err != nil {
		return reply
	}
	return bytes.TrimSpace(out)
}

// runConsole is `sema-app console [--org ID] [--app NAME] [--print]`: it prints the console
// page and opens it in the browser.
func runConsole(args []string, stdout io.Writer, open func(string) error) error {
	flags := flag.NewFlagSet("sema-app console", flag.ContinueOnError)
	org := flags.String("org", "", "organization ID")
	app := flags.String("app", "", "app name (with --org)")
	printOnly := flags.Bool("print", false, "print the page without opening a browser")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	base := apiBase()
	*org = orgFor(*org, base)
	if flags.NArg() != 0 || (*app != "" && *org == "") {
		return usageError("usage: sema-app console [--org ID [--app NAME]] [--print]")
	}
	var link string
	switch {
	case *app != "":
		link = consoleLink(base, "app", "status", *org, *app, nil)
	case *org != "":
		link = consoleLink(base, "invite", "redeem", *org, "", nil)
	default:
		link = consoleLink(base, "org", "list", "", "", nil)
	}
	if link == "" {
		return usageError("set SEMA_API_URL to the hosted origin")
	}
	if m := writerMode(stdout); m.Interactive && !*printOnly {
		// The whole link stays on one line so the terminal can open or copy it.
		_, _ = fmt.Fprintln(stdout, m.Paint(term.ToneBlue, m.Text("↗"))+" "+m.Paint(term.ToneText, "Opening ")+m.Paint(term.ToneBlue, link))
		if err := open(link); err != nil {
			_, _ = fmt.Fprintln(stdout, "  "+m.Paint(term.ToneMuted, "No browser here: the link above works on any device where you are signed in."))
		}
		return nil
	}
	if _, err := fmt.Fprintln(stdout, link); err != nil {
		return err
	}
	if *printOnly {
		return nil
	}
	if err := open(link); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "Could not open a browser here; open the page above.")
	}
	return nil
}

func openConsole(target string) error { return openCLIAuthBrowser(context.Background(), target) }
