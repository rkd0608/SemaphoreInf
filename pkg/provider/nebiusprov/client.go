package nebiusprov

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/nebius/gosdk"
	"github.com/nebius/gosdk/auth"
)

// NewSDK connects with a service account key file (ADR-104: credentials stay in the process
// environment; the path comes from SEMA_NEBIUS_SERVICE_ACCOUNT_FILE). The SDK exchanges the key
// for IAM tokens and refreshes them in the background. Extra options are for tests.
func NewSDK(ctx context.Context, keyFile string, opts ...gosdk.Option) (*gosdk.SDK, error) {
	if keyFile == "" {
		return nil, errors.New("SEMA_NEBIUS_SERVICE_ACCOUNT_FILE is required for the Nebius provider")
	}
	all := append([]gosdk.Option{
		gosdk.WithCredentials(gosdk.ServiceAccountReader(auth.NewServiceAccountCredentialsFileParser(nil, keyFile))),
		gosdk.WithUserAgentPrefix("semaphoreinf-controller"),
	}, opts...)
	sdk, err := gosdk.New(ctx, all...)
	if err != nil {
		return nil, fmt.Errorf("nebius sdk: %w", err)
	}
	return sdk, nil
}

// idempotencyNamespace scopes the allocation-derived idempotency keys.
var idempotencyNamespace = uuid.MustParse("6f1f8c26-6ff1-492d-8e45-ebc10d4e9d3f")

// createKey is the create's idempotency key: the same allocation always sends the same key, so
// a retried or repeated create is answered with the first operation.
func createKey(allocation string) string {
	return uuid.NewSHA1(idempotencyNamespace, []byte("create|"+allocation)).String()
}
