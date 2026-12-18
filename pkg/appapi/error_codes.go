package appapi

import "net/http"

// ErrorCode is one machine-readable API error. Clients branch on Code, never on the message.
// The docs site's error reference is generated from ErrorCodes, so every code a client can
// see has a page entry at its Docs slug.
type ErrorCode struct {
	Code   string `json:"code"`
	Status int    `json:"status"`
	// Meaning says what happened, in the API's words.
	Meaning string `json:"meaning"`
	// Fix says what the caller can do; empty when only waiting or support helps.
	Fix string `json:"fix,omitempty"`
}

// Docs is the error's slug on the docs site.
func (c ErrorCode) Docs() string { return "errors#" + c.Code }

var (
	codeInvalidRequest     = ErrorCode{"invalid_request", http.StatusBadRequest, "The request was malformed or a value was invalid.", "Check the command's flags and the app.json fields named in the message."}
	codeUnauthenticated    = ErrorCode{"unauthenticated", http.StatusUnauthorized, "No valid credential came with the request.", "Sign in with sema-app auth login, or set SEMA_API_KEY to a valid service key."}
	codePaymentRequired    = ErrorCode{"payment_required", http.StatusPaymentRequired, "The organization's credit or spending limit does not cover the request.", "Add credit or raise the monthly spending limit in the console."}
	codeForbidden          = ErrorCode{"forbidden", http.StatusForbidden, "The credential is valid but its role or scopes do not allow this action.", "Ask an organization owner for the role, or use a service key with the needed scope."}
	codeNotFound           = ErrorCode{"not_found", http.StatusNotFound, "The organization, app or resource does not exist or is not visible to you.", "Check the name and the organization (sema-app whoami shows which one is in use)."}
	codeConflict           = ErrorCode{"conflict", http.StatusConflict, "The resource changed or is in a state that does not allow this action.", "Read its current state, then retry."}
	codeTooLarge           = ErrorCode{"too_large", http.StatusRequestEntityTooLarge, "The request body is larger than the API accepts.", ""}
	codeUnprocessable      = ErrorCode{"unprocessable", http.StatusUnprocessableEntity, "The request was well formed but cannot be applied.", ""}
	codeRateLimited        = ErrorCode{"rate_limited", http.StatusTooManyRequests, "Too many requests, or a limit on concurrent work was reached.", "Wait and retry."}
	codeInternal           = ErrorCode{"internal", http.StatusInternalServerError, "The API failed while handling the request.", "Retry; if it persists, contact support with the request ID."}
	codeUnavailable        = ErrorCode{"unavailable", http.StatusServiceUnavailable, "The API is temporarily unable to handle the request.", "Retry shortly."}
	codeStageRequired      = ErrorCode{"stage_required", http.StatusConflict, "The app is already deployed with a different spec; a changed release must be staged.", "sema-app deploy stages and promotes the change itself; or run sema-app deployment stage, wait for candidate_ready, then sema-app deployment promote."}
	codeCandidateUnready   = ErrorCode{"candidate_unready", http.StatusConflict, "The staged revision has no ready replica yet, so it cannot be promoted.", "Wait for sema-app deployment status to show candidate_ready."}
	codeSecretsUnavailable = ErrorCode{"secret_unavailable", http.StatusConflict, "A secret version the revision needs is disabled or missing.", "Create a new secret version with sema-app org-secret create and redeploy."}
	codeSuspensionPending  = ErrorCode{"suspension_pending", http.StatusConflict, "The app is still draining sessions and stopping workers after a suspend.", "Wait for the suspension to finish before resuming."}
	codeOrgArchiving       = ErrorCode{"org_archiving", http.StatusConflict, "The organization is being archived.", ""}
	codeResourceState      = ErrorCode{"state_conflict", http.StatusConflict, "The resource is no longer in a state that allows this action.", "Read its current state, then retry."}
	codeStagedLimit        = ErrorCode{"staged_deployment_limit", http.StatusTooManyRequests, "The organization has reached its limit of staged deployments.", "Promote or cancel a staged deployment first."}
	codePushRateLimited    = ErrorCode{"registry_push_rate_limited", http.StatusTooManyRequests, "Too many registry push credentials were requested.", "Wait and retry."}
	codeListPaging         = ErrorCode{"list_requires_paging", http.StatusUnprocessableEntity, "This list is too long to return at once.", "Request page 1 and follow next_after."}
	codeInsufficientCredit = ErrorCode{"insufficient_credit", http.StatusPaymentRequired, "The organization's credit does not cover this request.", "Add credit in the console."}
	codeSpendLimit         = ErrorCode{"spend_limit_reached", http.StatusPaymentRequired, "The request would pass the monthly spending limit.", "Raise the limit in the console."}
	codeReplaceGap         = ErrorCode{"replace_gap_unconfirmed", http.StatusConflict, "Replacing this worker would drain it before a new one is ready, because scaling.max_replicas is full.", "Repeat with sema-app app replace --allow-gap to accept the gap in service, or raise scaling.max_replicas."}
	codeImageCUDA          = ErrorCode{"image_cuda_incompatible", http.StatusUnprocessableEntity, "The image is built for a newer CUDA major version than the drivers of every GPU worker that could run it.", "Use an image built for the CUDA version the message names, such as a vLLM -cu129 build."}
)

// ErrorCodes lists every code the API returns, generic codes first.
var ErrorCodes = []ErrorCode{
	codeInvalidRequest, codeUnauthenticated, codePaymentRequired, codeForbidden, codeNotFound,
	codeConflict, codeTooLarge, codeUnprocessable, codeRateLimited, codeInternal, codeUnavailable,
	codeStageRequired, codeCandidateUnready, codeSecretsUnavailable, codeSuspensionPending,
	codeOrgArchiving, codeResourceState, codeStagedLimit, codePushRateLimited, codeListPaging,
	codeInsufficientCredit, codeSpendLimit, codeImageCUDA, codeReplaceGap,
	codeLicenceAgreementRequired, codeLicenceNonCommercial, codeLicenceUnderReview,
	codeCatalogCopyNameTaken, codePaidAccountRequired, codeCatalogCopyUnsupported,
}

// statusCodes is the generic code for an error status that has no specific code.
var statusCodes = map[int]ErrorCode{
	http.StatusBadRequest: codeInvalidRequest, http.StatusUnauthorized: codeUnauthenticated,
	http.StatusPaymentRequired: codePaymentRequired, http.StatusForbidden: codeForbidden,
	http.StatusNotFound: codeNotFound, http.StatusConflict: codeConflict,
	http.StatusRequestEntityTooLarge: codeTooLarge, http.StatusUnprocessableEntity: codeUnprocessable,
	http.StatusTooManyRequests: codeRateLimited, http.StatusInternalServerError: codeInternal,
	http.StatusServiceUnavailable: codeUnavailable,
}

// genericCode is the code for an error reply that names none: by status, else by class.
func genericCode(status int) ErrorCode {
	if code, ok := statusCodes[status]; ok {
		return code
	}
	if status >= 500 {
		return codeInternal
	}
	return codeInvalidRequest
}
