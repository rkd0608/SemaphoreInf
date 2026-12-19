package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
)

// cliVersion is set by tools/build_cli_release.py for packaged builds.
var cliVersion = "dev"

type cliCommand struct {
	name    string
	summary string
	actions string
	// operator commands run platform infrastructure. Help and completion hide them
	// unless asked with sema-app help --all.
	operator bool
}

var cliCommands = []cliCommand{
	{name: "auth", summary: "Sign in or out of a hosted origin, and manage your sessions", actions: "login logout sessions"},
	{name: "whoami", summary: "Show the current hosted identity"},
	{name: "app", summary: "Run, test, deploy, and operate apps", actions: "run test deploy list status logs diagnostics usage pause resume suspend drain replace delete"},
	{name: "init", summary: "Scaffold a realtime app project"},
	{name: "deploy", summary: "Build, upload weights, deploy and wait until the project's app is live"},
	{name: "run", summary: "Build the project and run it on this machine behind a local gateway"},
	{name: "connect", summary: "Try the deployed app once: send a message or request, print the reply and timings"},
	{name: "image", summary: "Preview source snapshots, build and publish exact OCI images", actions: "snapshot build publish"},
	{name: "artifact", summary: "Upload and inspect verified artifact bundles", actions: "upload status import import-status import-cancel"},
	{name: "deployment", summary: "Manage deployment revisions", actions: "stage list status cancel promote revision rollback"},
	{name: "deploy-operation", summary: "Recover a remote deployment and replay build logs", actions: "service find status wait logs cancel"},
	{name: "session", summary: "Manage session access and termination", actions: "grant end"},
	{name: "org", summary: "Manage organizations and membership", actions: "create list use members rename member-role member-remove transfer-ownership audit archive archive-status"},
	{name: "invite", summary: "Manage organization invitations", actions: "create redeem"},
	{name: "org-key", summary: "Manage organization service keys", actions: "create list revoke"},
	{name: "org-secret", summary: "Manage app secret versions", actions: "create disable"},
	{name: "validate", summary: "Validate an app spec offline"},
	{name: "console", summary: "Open the web console for the hosted origin, an organization or an app"},
	{name: "doctor", summary: "Check the CLI, local runtime, and hosted API"},
	{name: "version", summary: "Print the binary version and platform"},
	{name: "upgrade", summary: "Install the latest verified sema-app release over this binary"},
	{name: "completion", summary: "Generate shell completions", actions: "bash zsh fish"},
	{name: "help", summary: "Show command or action help"},
	{name: "serve", summary: "Run a local app replica", operator: true},
	{name: "gateway", summary: "Run a local WebSocket gateway", operator: true},
	{name: "artifact-storage", summary: "Operator maintenance for durable artifact storage quotas", actions: "status limit reconcile", operator: true},
	{name: "prepare-artifacts", summary: "Prepare a local app artifact bundle", operator: true},
	{name: "load", summary: "Run a workload and reconcile usage", operator: true},
	{name: "migrate", summary: "Apply directory schema migrations", operator: true},
	{name: "db-idle-default", summary: "Read the database role's idle transaction default", operator: true},
	{name: "db-settings", summary: "Read effective database limits and diagnostic readiness", operator: true},
	{name: "startup-cache-purge", summary: "Remove registered startup caches of an organization", operator: true},
	{name: "api", summary: "Run the deployment API", operator: true},
	{name: "agent", summary: "Run a replica agent", operator: true},
	{name: "prepared-worker", summary: "Run the enrolled agent of one prepared allocation", operator: true},
	{name: "nebius-host-bootstrap", summary: "Prepare private bootstrap for a reviewed retained Nebius host", operator: true},
	{name: "retained-host-qualification", summary: "Prepare an offline retained-host qualification packet", operator: true},
	{name: "shared-worker", summary: "Supervise fenced allocations on an enrolled private host", operator: true},
	{name: "build-worker", summary: "Run the fixed BuildKit build in a provisioned build worker", operator: true},
	{name: "worker-preflight", summary: "Verify the dedicated worker container runtime", operator: true},
	{name: "worker-relay", summary: "Relay one worker enrollment challenge as the operator", operator: true},
	{name: "ingress-ca", summary: "Manage the worker ingress CA and gateway credentials", actions: "init gateway-cert", operator: true},
	{name: "agent-token", summary: "Issue an agent credential", actions: "create", operator: true},
	{name: "controller", summary: "Run the replica allocation controller", operator: true},
	{name: "durable-gateway", summary: "Run the PostgreSQL-backed gateway", operator: true},
	{name: "turn-relay", summary: "Run the scoped WebRTC media relay", operator: true},
	{name: "acme-certificate", summary: "Issue the relay's TLS certificate from Let's Encrypt (DNS-01)", operator: true},
	{name: "contained-gateway", summary: "Run a gateway inside an allocated app container", operator: true},
	{name: "tenant", summary: "Manage legacy tenant credentials", actions: "create", operator: true},
	{name: "local-identity", summary: "Issue a loopback test identity", actions: "issue", operator: true},
	{name: "gpu-device", summary: "List GPUs out of service and return one to service", actions: "list clear", operator: true},
	{name: "catalog-intake", summary: "Record new Hugging Face releases, licence proposals and draft wrappers", actions: "run proposals decide", operator: true},
}

func run(args []string) error {
	if len(args) == 0 || (len(args) == 1 && helpFlag(args[0])) {
		return printCLIHelp(os.Stdout)
	}
	name := args[0]
	if name == "--version" || name == "-version" {
		name = "version"
	}
	command := lookupCLICommand(name)
	if command == nil {
		return usageError(fmt.Sprintf("unknown command %q. Run sema-app help", name))
	}
	options := args[1:]
	if name == "help" {
		if len(options) > 0 {
			target := lookupCLICommand(options[0])
			if target != nil && target.name != "help" && len(options) <= 2 {
				if len(options) == 1 || slices.Contains(strings.Fields(target.actions), options[1]) {
					return run(append(slices.Clone(options), "--help"))
				}
			}
			if len(options) == 1 && options[0] == "--all" {
				return printCLIHelpAll(os.Stdout, true)
			}
			if len(options) != 1 || (!helpFlag(options[0]) && options[0] != "help") {
				return errors.New("usage: sema-app help [--all | command [action]]")
			}
		}
		return printCLIHelp(os.Stdout)
	}
	if command.actions != "" {
		if len(options) == 0 || (len(options) == 1 && helpFlag(options[0])) {
			_, err := fmt.Fprintf(os.Stdout, "Usage: sema-app %s <%s>\n\n%s\n", name,
				strings.Join(strings.Fields(command.actions), "|"), command.summary)
			return err
		}
		if !slices.Contains(strings.Fields(command.actions), options[0]) {
			return usageError(fmt.Sprintf("unknown action %q. Run sema-app help %s", options[0], name))
		}
	}
	var err error
	switch name {
	case "version":
		err = printCLIVersion(options, os.Stdout)
	case "completion":
		if len(options) == 2 && helpFlag(options[1]) {
			_, err = fmt.Fprintf(os.Stdout, "Usage: sema-app completion %s\n", options[0])
			break
		}
		if len(options) != 1 {
			return errors.New("usage: sema-app completion bash|zsh|fish")
		}
		err = writeCLICompletion(os.Stdout, options[0])
	case "doctor":
		err = runDoctor(options, os.Stdout)
	case "upgrade":
		err = runUpgrade(options, os.Stdout)
	case "init":
		err = runAppInit(options, os.Stdout)
	case "deploy":
		err = runDeploy(options, os.Stdout)
	case "deploy-operation":
		err = runDeployOperation(options[0], options[1:], os.Stdout)
	case "run":
		err = runDevApp(options, os.Stdout)
	case "connect":
		err = runConnect(options, os.Stdout)
	case "image":
		err = runImage(options[0], options[1:], os.Stdout)
	case "artifact":
		err = runArtifact(options[0], options[1:], os.Stdout)
	case "build-worker":
		err = runBuildWorker(options)
	case "db-idle-default":
		err = runDatabaseIdleDefault(options, os.Stdout)
	case "db-settings":
		err = runDatabaseSettings(options, os.Stdout)
	case "startup-cache-purge":
		err = runStartupCachePurge(options, os.Stdout)
	default:
		err = runCommand(args)
	}
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func helpFlag(value string) bool {
	return value == "--help" || value == "-help" || value == "-h"
}

func lookupCLICommand(name string) *cliCommand {
	for i := range cliCommands {
		if cliCommands[i].name == name {
			return &cliCommands[i]
		}
	}
	return nil
}

func printCLIHelp(out io.Writer) error { return printCLIHelpAll(out, false) }

func printCLIHelpAll(out io.Writer, all bool) error {
	var help strings.Builder
	fmt.Fprint(&help, "Usage: sema-app <command> [options]\n\n")
	for _, command := range cliCommands {
		if !command.operator {
			fmt.Fprintf(&help, "  %-19s %s\n", command.name, command.summary)
		}
	}
	if all {
		fmt.Fprint(&help, "\nOperator commands:\n")
		for _, command := range cliCommands {
			if command.operator {
				fmt.Fprintf(&help, "  %-27s %s\n", command.name, command.summary)
			}
		}
	}
	fmt.Fprint(&help, "\nRun sema-app help <command> for details.\n")
	if !all {
		fmt.Fprint(&help, "Operator commands are hidden: sema-app help --all\n")
	}
	_, err := io.WriteString(out, help.String())
	return err
}

func cliPlatform() string { return runtime.GOOS + "/" + runtime.GOARCH }

func printCLIVersion(args []string, out io.Writer) error {
	if len(args) == 1 && helpFlag(args[0]) {
		_, err := fmt.Fprint(out, "Usage: sema-app version [options]\n\nOptions:\n  -output value\n    \tmachine-readable result format (json)\n")
		return err
	}
	jsonOut := len(args) == 2 && args[0] == "--output" && args[1] == "json" || len(args) == 1 && args[0] == "--output=json"
	if len(args) != 0 && !jsonOut {
		return usageError("usage: sema-app version [--output json]")
	}
	if jsonOut {
		return json.NewEncoder(out).Encode(map[string]string{"version": cliVersion, "platform": cliPlatform()})
	}
	if m := writerMode(out); m.Interactive {
		_, err := fmt.Fprintln(out, m.Header("sema-app "+cliVersion, cliPlatform())+"\n"+m.Next("sema-app upgrade --check", "is there a newer one?"))
		return err
	}
	_, err := fmt.Fprintf(out, "sema-app %s %s\n", cliVersion, cliPlatform())
	return err
}
