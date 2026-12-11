package provisioning

import (
	"strings"
	"testing"
	"time"
)

func TestGPUQuotaEvidenceRequiresFreshExactAccountShapeAndReceipt(t *testing.T) {
	now := time.Now()
	q := QuotaEvidence{Account: "account", GPUType: "H100", Limit: 1, ObservedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour), ReceiptSHA256: strings.Repeat("a", 64)}
	if !q.Valid("account", "H100", now) {
		t.Fatal("valid operator observation refused")
	}
	for _, mutate := range []func(*QuotaEvidence){func(q *QuotaEvidence) { q.Account = "other" }, func(q *QuotaEvidence) { q.GPUType = "L4" }, func(q *QuotaEvidence) { q.ExpiresAt = now }, func(q *QuotaEvidence) { q.ObservedAt = now.Add(time.Second) }, func(q *QuotaEvidence) { q.ExpiresAt = now.Add(48 * time.Hour) }, func(q *QuotaEvidence) { q.ReceiptSHA256 = "" }, func(q *QuotaEvidence) { q.Limit = -1 }} {
		bad := q
		mutate(&bad)
		if bad.Valid("account", "H100", now) {
			t.Fatal("invalid operator quota evidence accepted")
		}
	}
	var missing *QuotaEvidence
	if missing.Valid("account", "H100", now) {
		t.Fatal("missing quota evidence accepted")
	}
}
