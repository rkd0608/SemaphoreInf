package appartifact

import (
	"context"
	"errors"
	"fmt"
	"net"
)

// Failure codes a public artifact import job can end with. They are stored on the
// job, returned by the import-status API and documented at docs.semafore.app/errors.
const (
	ImportFailed             = "import_failed"
	ImportStorageInventory   = "storage_inventory_unreconciled"
	ImportStorageQuota       = "storage_quota_exceeded"
	ImportSourceNotFound     = "source_not_found"
	ImportSourceUnauthorized = "source_unauthorized"
	ImportSourceRefused      = "source_refused"
	ImportSourceError        = "source_error"
	ImportSourceUnreachable  = "source_unreachable"
	ImportTimeout            = "import_timeout"
	ImportChecksumMismatch   = "checksum_mismatch"
	ImportScratchUnavailable = "import_capacity_unavailable"
	ImportScopeChanged       = "scope_changed"
	ImportExpired            = "import_expired"
)

// Source failures keep wrapping ErrPublicImport. Their text is fixed: the underlying
// transport error can carry URLs, hosts or tokens and never leaves the importer.
var (
	ErrImportSourceNotFound     = fmt.Errorf("%w: source file not found", ErrPublicImport)
	ErrImportSourceUnauthorized = fmt.Errorf("%w: source refused access", ErrPublicImport)
	ErrImportSourceRefused      = fmt.Errorf("%w: source host or redirect not allowed", ErrPublicImport)
	ErrImportSourceError        = fmt.Errorf("%w: source returned an unexpected response", ErrPublicImport)
	ErrImportSourceUnreachable  = fmt.Errorf("%w: source unreachable", ErrPublicImport)
	ErrImportTimeout            = fmt.Errorf("%w: source timed out", ErrPublicImport)
	ErrImportChecksum           = fmt.Errorf("%w: size or SHA-256 differs from the manifest", ErrPublicImport)
)

// ImportFailure is one documented import failure: what happened and what to do.
// Meaning and Fix are shown to customers; they never name hosts, buckets or providers.
type ImportFailure struct {
	Code    string `json:"code"`
	Meaning string `json:"meaning"`
	Fix     string `json:"fix,omitempty"`
}

// Docs is the failure's slug on the docs site, in the API error envelope's form.
func (f ImportFailure) Docs() string { return "errors#" + f.Code }

// ImportFailures lists every code an import job can fail with.
var ImportFailures = []ImportFailure{
	{ImportStorageInventory, "Semafore's artifact storage is being reconciled and is not accepting new files right now. This is on our side, not a problem with your files.", "Retry the import later. If it keeps failing, contact support with the import job ID."},
	{ImportStorageQuota, "Your organization's artifact storage quota is full, so the imported files could not be stored.", "Delete artifacts you no longer need, or ask support to raise the quota, then retry."},
	{ImportSourceNotFound, "A source URL returned not found (HTTP 404 or 410).", "Check the repository, revision and file paths in artifact-source.json; the revision must be a full commit that contains every file in the manifest."},
	{ImportSourceUnauthorized, "A source URL refused access (HTTP 401 or 403). Public imports only fetch files anyone can download.", "Make the files public, or download them yourself and use sema-app artifact upload."},
	{ImportSourceRefused, "A source URL redirected to, or resolved to, a host that public imports do not allow.", "Use a source on an allowed public host, or upload the files with sema-app artifact upload."},
	{ImportSourceError, "A source returned an error or an unexpected response, such as HTTP 5xx or compressed content.", "Retry later; if the source keeps failing, upload the files with sema-app artifact upload."},
	{ImportSourceUnreachable, "Semafore could not connect to a source host.", "Retry later. If the host is down or blocks automated downloads, upload the files with sema-app artifact upload."},
	{ImportTimeout, "Copying the source files took longer than the import time limit.", "Retry; files already copied are reused. For very large or slow sources, upload the files with sema-app artifact upload."},
	{ImportChecksumMismatch, "A downloaded file's size or SHA-256 differs from the manifest in app.json.", "Make the manifest match the files at the pinned revision (sizes and sha256 values), then retry."},
	{ImportScratchUnavailable, "The import runner had no room to stage the files. This is on our side.", "Retry later. If it keeps failing, contact support with the import job ID."},
	{ImportScopeChanged, "The app was deleted, recreated or its organization archived while the import ran.", "Start the import again for the app as it is now."},
	{ImportExpired, "The import did not finish within its time limit or after five attempts.", "Start the import again; files already copied are reused."},
	{ImportFailed, "The import failed for a reason Semafore does not yet classify.", "Retry. If it fails again, contact support with the import job ID."},
}

// LookupImportFailure finds a documented failure by code.
func LookupImportFailure(code string) (ImportFailure, bool) {
	for _, f := range ImportFailures {
		if f.Code == code {
			return f, true
		}
	}
	return ImportFailure{}, false
}

// ClassifyImportFailure maps an import error to its failure code; nil is success ("").
// Storage refusals come first: they explain a job even when cancellation followed.
func ClassifyImportFailure(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrStorageInventory):
		return ImportStorageInventory
	case errors.Is(err, ErrStorageQuota):
		return ImportStorageQuota
	case errors.Is(err, ErrImportSourceNotFound):
		return ImportSourceNotFound
	case errors.Is(err, ErrImportSourceUnauthorized):
		return ImportSourceUnauthorized
	case errors.Is(err, ErrImportSourceRefused):
		return ImportSourceRefused
	case errors.Is(err, ErrImportSourceError):
		return ImportSourceError
	case errors.Is(err, ErrImportChecksum), errors.Is(err, ErrObjectUploadIntegrity),
		errors.Is(err, ErrArtifactIntegrity), errors.Is(err, ErrUploadIntegrity):
		return ImportChecksumMismatch
	case errors.Is(err, ErrImportTimeout), errors.Is(err, context.DeadlineExceeded):
		return ImportTimeout
	case errors.Is(err, ErrImportSourceUnreachable):
		return ImportSourceUnreachable
	default:
		return ImportFailed
	}
}

// transportFailure classifies a failed request or body read to a source. Policy
// refusals (redirects, disallowed addresses) wrap ErrImportSourceRefused already.
func transportFailure(ctx context.Context, err error) error {
	var network net.Error
	switch {
	case errors.Is(err, ErrImportSourceRefused):
		return ErrImportSourceRefused
	case errors.Is(err, ErrImportSourceUnreachable):
		return ErrImportSourceUnreachable
	case errors.Is(err, context.DeadlineExceeded), errors.Is(ctx.Err(), context.DeadlineExceeded),
		errors.As(err, &network) && network.Timeout():
		return ErrImportTimeout
	case errors.Is(err, ErrPublicImport):
		return ErrImportSourceRefused
	default:
		return ErrImportSourceUnreachable
	}
}
