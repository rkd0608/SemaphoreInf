package appapi

import "testing"

func TestConsoleReturnPathStaysInTheConsole(t *testing.T) {
	cases := map[string]string{
		"":                               "/",
		"/":                              "/",
		"/cli/authorize?code=HJKD-QWPT":  "/cli/authorize?code=HJKD-QWPT",
		"/org_1/apps/echo":               "/org_1/apps/echo",
		"//evil.test":                    "/",
		"/\\evil.test":                   "/",
		"https://evil.test/":             "/",
		"javascript:alert(1)":            "/",
		"/v1/orgs":                       "/",
		"/v1":                            "/",
		"/cli/authorize\r\nSet-Cookie:x": "/",
		"evil.test/path":                 "/",
		"/%2F%2Fevil.test":               "/", // decodes to a second slash
	}
	for raw, want := range cases {
		if got := consoleReturnPath(raw); got != want {
			t.Errorf("%q -> %q, want %q", raw, got, want)
		}
	}
	long := "/" + string(make([]byte, 600))
	if consoleReturnPath(long) != "/" {
		t.Error("an over-long path was kept")
	}
}
