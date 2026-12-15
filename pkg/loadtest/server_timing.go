package loadtest

import (
	"math"
	"net/http"
	"strconv"
	"strings"
)

// serverTimingPrefix is the gateway's Server-Timing namespace (pkg/gateway ServerTimingPrefix).
const serverTimingPrefix = "sema-"

// serverSetupStages are the gateway setup stages a load report keeps (plan 24 A1). Anything
// else in a Server-Timing header, including an app's own entries, is ignored.
var serverSetupStages = map[string]bool{
	"admission_prefix": true, "admission_pick": true, "admission_writes": true, "admission_db": true, "admission_attempt_max": true, "admission": true, "fence": true, "connect": true, "tls": true,
	"ingress_check": true, "upstream": true, "total": true,
}

// maxServerSetupMS bounds one reported stage; a larger or invalid value is dropped.
const maxServerSetupMS = 3_600_000

// parseServerSetup reads the gateway's setup stages from its Server-Timing header values.
// It returns nil when the gateway reported none.
func parseServerSetup(header http.Header) map[string]float64 {
	var out map[string]float64
	for _, value := range header.Values("Server-Timing") {
		for _, entry := range strings.Split(value, ",") {
			name, params, _ := strings.Cut(strings.TrimSpace(entry), ";")
			stage, ok := strings.CutPrefix(strings.TrimSpace(name), serverTimingPrefix)
			if !ok || !serverSetupStages[stage] {
				continue
			}
			if ms, ok := serverTimingDuration(params); ok {
				if out == nil {
					out = map[string]float64{}
				}
				out[stage] = ms
			}
		}
	}
	return out
}

// serverTimingDuration reads the dur parameter of one Server-Timing entry.
func serverTimingDuration(params string) (float64, bool) {
	for _, param := range strings.Split(params, ";") {
		key, value, _ := strings.Cut(strings.TrimSpace(param), "=")
		if !strings.EqualFold(strings.TrimSpace(key), "dur") {
			continue
		}
		ms, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil || math.IsNaN(ms) || ms < 0 || ms > maxServerSetupMS {
			return 0, false
		}
		return ms, true
	}
	return 0, false
}
