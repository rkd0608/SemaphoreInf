package appartifact

import (
	"errors"
	"strings"
	"testing"

	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"net/http"
)

func TestProbeOutcomeNamesWhatTheStoreAnswered(t *testing.T) {
	if got := probeOutcome(nil); got != "write accepted" {
		t.Fatalf("nil: %q", got)
	}
	apiErr := &smithy.GenericAPIError{Code: "NotImplemented"}
	withStatus := &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 501}}, Err: apiErr}
	if got := probeOutcome(withStatus); got != `code "NotImplemented", HTTP 501` {
		t.Fatalf("service error: %q", got)
	}
	if got := probeOutcome(errors.New(strings.Repeat("x", 500))); !strings.HasPrefix(got, "no HTTP response: ") || len(got) > 230 {
		t.Fatalf("transport error: %q", got)
	}
}
