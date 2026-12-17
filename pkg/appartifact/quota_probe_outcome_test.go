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

func TestPreconditionRefusalAcceptsHTTP412UnderAnyName(t *testing.T) {
	status := func(code int, name string) error {
		return &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: code}}, Err: &smithy.GenericAPIError{Code: name}}
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"s3", status(412, "PreconditionFailed"), true},
		{"nebius", status(412, "KeyAlreadyExists"), true},
		{"accepted write", nil, false},
		{"conflict", status(409, "ConditionalRequestConflict"), false},
		{"server error", status(500, "InternalError"), false},
		{"transport", errors.New("connection reset"), false},
	} {
		if got := preconditionRefused(tc.err); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
