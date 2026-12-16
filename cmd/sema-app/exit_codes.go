package main

// cliExitCodeTable is what each sema-app exit status means. cliExitCode decides the status;
// TestExitCodeTableMatchesCLIExitCode keeps the two in step, and the docs site's error
// reference is generated from this table.
var cliExitCodeTable = []struct {
	Code    int    `json:"code"`
	Meaning string `json:"meaning"`
	Action  string `json:"action"`
}{
	{0, "The command succeeded.", ""},
	{1, "The command failed for a reason not listed below.", "Read the error message."},
	{2, "Invalid usage: an unknown command, flag or value.", "Fix the command; retrying it unchanged fails again."},
	{3, "No credential, or the credential was refused (HTTP 401 or 403).", "Sign in with sema-app auth login or set SEMA_API_KEY."},
	{4, "A retryable failure: rate limited (HTTP 429) or a temporary server error.", "Retry after a short wait."},
	{5, "A deadline passed before the command finished.", "The server-side work may continue; check its status."},
	{130, "Interrupted with Ctrl-C.", ""},
}
