package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// runGPUDevice lists GPUs out of service and asks a host to return one (Plan 38 M7). It uses the
// operator credential from the process environment; the API records who asked and why.
func runGPUDevice(args []string, out io.Writer) error {
	const usage = "usage: sema-app gpu-device list | clear --host HOST --gpu GPU-UUID --operator NAME --reason TEXT"
	if len(args) == 0 || (args[0] != "list" && args[0] != "clear") {
		return usageError(usage)
	}
	verb := args[0]
	flags := flag.NewFlagSet("sema-app gpu-device "+verb, flag.ContinueOnError)
	host := flags.String("host", "", "host ID (clear)")
	gpu := flags.String("gpu", "", "GPU UUID (clear)")
	operator := flags.String("operator", "", "your operator name, kept in the audit trail (clear)")
	reason := flags.String("reason", "", "why the GPU is safe to use again, kept in the audit trail (clear)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return usageError(usage)
	}
	base := apiBase()
	token := os.Getenv("SEMA_APP_ADMIN_TOKEN")
	if base == "" || token == "" {
		return usageError("SEMA_API_URL and SEMA_APP_ADMIN_TOKEN are required in the process environment")
	}
	method, path := http.MethodGet, "/v1/operator/gpu-devices"
	var body any
	if verb == "clear" {
		if *host == "" || *gpu == "" || *operator == "" || strings.TrimSpace(*reason) == "" {
			return usageError(usage)
		}
		method = http.MethodPost
		path = "/v1/operator/hosts/" + url.PathEscape(*host) + "/gpus/" + url.PathEscape(*gpu) + "/clear"
		body = map[string]string{"operator": *operator, "reason": *reason}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	data, err := requestCLIAPI(ctx, &http.Client{Timeout: 30 * time.Second}, method, strings.TrimRight(base, "/")+path, token, body, "", false)
	if err != nil {
		if detail := strings.TrimSpace(string(data)); detail != "" {
			return fmt.Errorf("%w: %s", err, detail)
		}
		return err
	}
	if verb == "clear" {
		if _, err := fmt.Fprintln(out, "Asked the host to return the GPU to service. It stays out of service until the host's agent confirms, and the agent cannot prove the GPU is sound: your reason is the evidence. Follow it with `sema-app gpu-device list`; a GPU still clearing after a few minutes is on an agent that predates this command."); err != nil {
			return err
		}
	}
	return printCLIResultTo(out, data)
}
