package modelapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// MinTopUpMicros and MaxTopUpMicros bound one card top-up ($5 to $1,000).
	MinTopUpMicros = 5 * 1_000_000
	MaxTopUpMicros = 1_000 * 1_000_000
	microsPerCent  = 10_000

	// DefaultStripeAPI is Stripe's API origin.
	DefaultStripeAPI = "https://api.stripe.com"
	// MaxWebhookBody bounds a Stripe event.
	MaxWebhookBody = 1 << 20

	webhookTolerance = 5 * time.Minute
	checkoutPath     = "/v1/checkout/sessions"
)

// StripeConfig holds the Stripe settings. Keys come from the process environment only.
type StripeConfig struct {
	SecretKey     string
	WebhookSecret string
	APIBase       string
	// ConsoleOrigin is where Checkout sends the browser back, e.g. https://console.semafore.app.
	ConsoleOrigin string
}

// Stripe sells credit through Stripe Checkout.
type Stripe struct {
	config StripeConfig
	client *http.Client
	now    func() time.Time
}

// NewStripe validates the settings.
func NewStripe(config StripeConfig, client *http.Client) (*Stripe, error) {
	if config.SecretKey == "" || config.WebhookSecret == "" {
		return nil, errors.New("modelapi: Stripe needs STRIPE_SECRET_KEY and STRIPE_WEBHOOK_SECRET")
	}
	if config.APIBase == "" {
		config.APIBase = DefaultStripeAPI
	}
	for name, raw := range map[string]string{"API base": config.APIBase, "console origin": config.ConsoleOrigin} {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") {
			return nil, fmt.Errorf("modelapi: Stripe %s must be an http(s) origin", name)
		}
	}
	config.APIBase = strings.TrimRight(config.APIBase, "/")
	config.ConsoleOrigin = strings.TrimRight(config.ConsoleOrigin, "/")
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	return &Stripe{config: config, client: client, now: time.Now}, nil
}

// ValidTopUp reports whether amount is a whole-cent top-up within the allowed range.
func ValidTopUp(amount int64) bool {
	return amount >= MinTopUpMicros && amount <= MaxTopUpMicros && amount%microsPerCent == 0
}

// Checkout creates a Checkout Session for org and returns its payment page URL.
func (s *Stripe) Checkout(ctx context.Context, org string, amount int64, idempotencyKey string) (string, error) {
	if !ValidTopUp(amount) {
		return "", errors.New("modelapi: invalid top-up amount")
	}
	back := s.config.ConsoleOrigin + "/" + url.PathEscape(org) + "/billing"
	form := url.Values{
		"mode":                                          {"payment"},
		"client_reference_id":                           {org},
		"metadata[org]":                                 {org},
		"payment_intent_data[metadata][org]":            {org},
		"line_items[0][quantity]":                       {"1"},
		"line_items[0][price_data][currency]":           {"usd"},
		"line_items[0][price_data][unit_amount]":        {strconv.FormatInt(amount/microsPerCent, 10)},
		"line_items[0][price_data][product_data][name]": {"Semafore Model API credit"},
		"success_url":                                   {back + "?topup=success"},
		"cancel_url":                                    {back + "?topup=cancelled"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.config.APIBase+checkoutPath, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+s.config.SecretKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("stripe checkout: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("stripe checkout: status %d", resp.StatusCode)
	}
	var session struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(data, &session); err != nil || session.ID == "" {
		return "", errors.New("stripe checkout: no session in the answer")
	}
	if u, err := url.Parse(session.URL); err != nil || u.Scheme != "https" || u.Host != "checkout.stripe.com" {
		return "", errors.New("stripe checkout: payment page is not on checkout.stripe.com")
	}
	return session.URL, nil
}

// Payment is a paid Checkout Session that should become credit.
type Payment struct {
	Org    string
	Amount int64
	Ref    string
}

// ParseWebhook verifies Stripe's signature over the raw payload and returns the payment it
// confirms, or ok=false for an event that grants nothing (other types, unpaid, not USD).
func (s *Stripe) ParseWebhook(payload []byte, signature string) (Payment, bool, error) {
	if err := s.verify(payload, signature); err != nil {
		return Payment{}, false, err
	}
	var event struct {
		Type string `json:"type"`
		Data struct {
			Object struct {
				ID                string            `json:"id"`
				PaymentStatus     string            `json:"payment_status"`
				AmountTotal       int64             `json:"amount_total"`
				Currency          string            `json:"currency"`
				ClientReferenceID string            `json:"client_reference_id"`
				Metadata          map[string]string `json:"metadata"`
			} `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		return Payment{}, false, fmt.Errorf("stripe webhook: %w", err)
	}
	if event.Type != "checkout.session.completed" && event.Type != "checkout.session.async_payment_succeeded" {
		return Payment{}, false, nil
	}
	o := event.Data.Object
	org := o.Metadata["org"]
	if org == "" {
		org = o.ClientReferenceID
	}
	if o.PaymentStatus != "paid" || o.Currency != "usd" || o.AmountTotal <= 0 || org == "" || o.ID == "" ||
		o.AmountTotal*microsPerCent > MaxTopUpMicros {
		return Payment{}, false, nil
	}
	return Payment{Org: org, Amount: o.AmountTotal * microsPerCent, Ref: "stripe:" + o.ID}, true, nil
}

// verify checks a "t=...,v1=..." header: HMAC-SHA256 over "t." + payload, within five minutes.
func (s *Stripe) verify(payload []byte, header string) error {
	var timestamp string
	var signatures []string
	for _, part := range strings.Split(header, ",") {
		key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch key {
		case "t":
			timestamp = value
		case "v1":
			signatures = append(signatures, value)
		}
	}
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || len(signatures) == 0 {
		return errors.New("stripe webhook: malformed signature header")
	}
	if age := s.now().Sub(time.Unix(seconds, 0)); age > webhookTolerance || age < -webhookTolerance {
		return errors.New("stripe webhook: signature timestamp outside tolerance")
	}
	mac := hmac.New(sha256.New, []byte(s.config.WebhookSecret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(payload)
	expected := mac.Sum(nil)
	for _, sig := range signatures {
		if got, err := hex.DecodeString(sig); err == nil && hmac.Equal(got, expected) {
			return nil
		}
	}
	return errors.New("stripe webhook: no matching signature")
}
