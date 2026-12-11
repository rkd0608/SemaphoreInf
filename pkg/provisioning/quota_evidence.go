package provisioning

import (
	"regexp"
	"time"
)

// QuotaEvidence is an explicit operator observation for providers that do not expose their
// GPU quota in a public API. It is frozen with the reviewed catalog, never inferred from a
// generic VM count limit. ReceiptSHA256 binds the support/console readback retained by the
// operator. Absence, wrong account/shape, future time or expiry always leaves quota unknown.
// This is operator evidence, not a claim of provider-signed or API-verified GPU quota.
type QuotaEvidence struct {
	Account       string    `json:"account"`
	GPUType       string    `json:"gpu_type"`
	Limit         int64     `json:"limit"`
	ObservedAt    time.Time `json:"observed_at"`
	ExpiresAt     time.Time `json:"expires_at"`
	ReceiptSHA256 string    `json:"receipt_sha256"`
}

var evidenceDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (q *QuotaEvidence) Valid(account, gpu string, now time.Time) bool {
	return q != nil && q.Account == account && q.GPUType == gpu && q.Limit >= 0 && q.Limit <= 1000000 && evidenceDigest.MatchString(q.ReceiptSHA256) && !q.ObservedAt.After(now) && q.ExpiresAt.After(q.ObservedAt) && q.ExpiresAt.Sub(q.ObservedAt) <= 24*time.Hour && now.Before(q.ExpiresAt)
}
