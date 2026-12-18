package main

import (
	"flag"
	"fmt"
)

// Several commands share one flag set across their actions, so the default --help
// listed every flag of every action. scopeFlagHelp makes --help list only the flags
// the action reads, in the order given. Parsing is unchanged.
func scopeFlagHelp(flags *flag.FlagSet, names []string) {
	if len(names) == 0 {
		return
	}
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintf(out, "Usage: %s [options]\n\nOptions:\n", flags.Name())
		shown := flag.NewFlagSet(flags.Name(), flag.ContinueOnError)
		shown.SetOutput(out)
		for _, name := range names {
			if f := flags.Lookup(name); f != nil {
				shown.Var(f.Value, f.Name, f.Usage)
				shown.Lookup(f.Name).DefValue = f.DefValue
			}
		}
		shown.PrintDefaults()
	}
}

// appActionFlags lists the flags each `sema-app app <action>` reads (client.go).
var appActionFlags = map[string][]string{
	"deploy":      {"spec", "name", "org", "secret-versions", "image-proof", "artifact", "follow", "registry-server", "registry-user", "output"},
	"list":        {"org", "after", "output"},
	"status":      {"name", "org", "output"},
	"logs":        {"name", "org", "follow", "since", "output"},
	"diagnostics": {"name", "org", "text", "output"},
	"usage":       {"name", "org", "after", "from", "to", "csv", "output"},
	"pause":       {"name", "org", "output"},
	"resume":      {"name", "org", "output"},
	"suspend":     {"name", "org", "output"},
	"drain":       {"name", "org", "worker", "output"},
	"replace":     {"name", "org", "worker", "allow-gap", "output"},
	"delete":      {"name", "org", "wait", "yes", "output"},
}

// orgActionFlags lists the flags each organization action reads (organizations.go).
var orgActionFlags = map[string][]string{
	"org create":             {"name", "output"},
	"org list":               {"output"},
	"org members":            {"org", "output"},
	"org rename":             {"org", "name", "output"},
	"org member-role":        {"org", "subject", "role", "output"},
	"org member-remove":      {"org", "subject", "output"},
	"org transfer-ownership": {"org", "subject", "output"},
	"org audit":              {"org", "output"},
	"org archive":            {"org", "output"},
	"org archive-status":     {"org", "output"},
	"invite create":          {"org", "email", "role", "output"},
	"invite redeem":          {"org", "output"},
	"org-key create":         {"org", "name", "scopes", "ttl-seconds", "app", "output"},
	"org-key list":           {"org", "output"},
	"org-key revoke":         {"org", "key", "output"},
	"org-secret create":      {"org", "app", "name", "output"},
	"org-secret disable":     {"org", "app", "version", "output"},
	"session grant":          {"org", "app", "max-duration-s", "output"},
	"session end":            {"org", "app", "session", "wait", "output"},
	"deployment stage":       {"org", "spec", "idempotency-key", "image-proof", "artifact", "secret-versions", "output"},
	"deployment list":        {"org", "app", "output"},
	"deployment status":      {"org", "app", "operation", "output"},
	"deployment cancel":      {"org", "app", "operation", "output"},
	"deployment promote":     {"org", "app", "operation", "output"},
	"deployment revision":    {"org", "app", "revision", "output"},
	"deployment rollback":    {"org", "app", "revision", "idempotency-key", "output"},
}

// authActionFlags lists the flags each auth action reads (auth.go).
var authActionFlags = map[string][]string{
	"login":    {"origin", "org", "device", "output"},
	"logout":   {"origin", "output"},
	"sessions": {"origin", "others", "output"},
	"whoami":   {"origin", "output"},
}
