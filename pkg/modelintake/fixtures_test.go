package modelintake

import (
	"net/http"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/semaphoreinf/platform/pkg/modelintake/intaketest"
)

// Recorded on 2026-12-17 from the public Hub and GitHub APIs (no weights). The four dry-run
// models and their pinned commits.
const (
	qwenRepo  = "Qwen/Qwen3-Omni-30B-A3B-Instruct"
	qwenSHA   = "26291f793822fb6be9555850f06dfe95f2d7e695"
	minicpm   = "openbmb/MiniCPM-o-4_5"
	minicpmSH = "fb09628e98b1f55d8d5b863e0eccfcdd11bff499"
	haruRepo  = "higurashi-ai/Haru-4B"
	haruSHA   = "8d6e83bcd3701a76fc27a764965665da1df7da78"
	ppRepo    = "nvidia/personaplex-7b-v1"
	ppSHA     = "fdaf4090a61cb315c138a1faee287ffd6c716309"
)

func newFixtures(t *testing.T) *intaketest.Transport { return intaketest.New(t, "testdata") }

func respond(status int, body string, h http.Header) *http.Response {
	return intaketest.Respond(status, body, h)
}

// fastLimiter keeps tests quick while still going through the limiter.
func fastLimiter() *rate.Limiter { return rate.NewLimiter(rate.Inf, 1) }

func testClients(f *intaketest.Transport) Clients {
	c := f.Client()
	return Clients{
		HF:     NewHF("", c, fastLimiter()),
		GitHub: NewGitHub("", c, fastLimiter(), ""),
		Pages:  NewPages(c, fastLimiter()),
		Now:    func() time.Time { return time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC) },
	}
}
