package appdir

import (
	"context"
	"errors"
	"fmt"

	"github.com/semaphoreinf/platform/pkg/modelapi"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// CatalogResolver implements realtime.Resolver (ADR-151 §3, ADR-152 §5) over the directory:
// catalog refs through the catalog tables, bare app names for the caller's own org only.
type CatalogResolver struct {
	Store *Store
}

var _ realtime.Resolver = CatalogResolver{}

// Resolve maps a reference and caller to the app that serves it, or a typed refusal.
func (c CatalogResolver) Resolve(ctx context.Context, ref realtime.ModelRef, caller realtime.Caller) (realtime.Resolution, error) {
	var (
		res CatalogResolution
		err error
	)
	switch ref.Kind {
	case realtime.RefCatalog:
		var cref modelapi.CatalogRef
		cref, err = modelapi.ParseCatalogRef(ref.Raw)
		if err != nil {
			return realtime.Resolution{}, realtime.ErrInvalidModel
		}
		res, err = c.Store.ResolveCatalogModel(ctx, cref, caller.Purpose == realtime.PurposePlayground)
	case realtime.RefApp:
		res, err = c.Store.ResolveOrgApp(ctx, caller.OrgID, ref.App)
	default:
		return realtime.Resolution{}, realtime.ErrInvalidModel
	}
	if err != nil {
		return realtime.Resolution{}, realtimeRefusal(err)
	}
	return realtime.Resolution{
		Ref: ref, ResolvedModel: res.ResolvedModel, Revision: res.Revision, OwnerOrgID: res.OwnerOrg, App: res.App,
		Licence: realtime.LicenceClass(res.LicenceClass), Metered: res.MicrosPerMinute > 0,
		PriceMicrosPerMinute: res.MicrosPerMinute, MaxSessionSeconds: res.MaxSessionSeconds,
		IdleTimeoutSeconds: res.IdleTimeoutSeconds, AdapterVersion: res.AdapterVersion, Capabilities: res.Capabilities,
	}, nil
}

// realtimeRefusal turns the store's refusals into the contract's typed errors; anything else
// stays internal (503).
func realtimeRefusal(err error) error {
	var retired *CatalogRetiredError
	switch {
	case errors.As(err, &retired):
		return realtime.ErrModelRetired.With(retired.Error(), "model")
	case errors.Is(err, ErrNotFound):
		return realtime.ErrModelNotFound
	case errors.Is(err, ErrCatalogNotLicensed):
		return realtime.ErrNotLicensedForAPI
	case errors.Is(err, ErrCatalogPlaygroundOnly):
		return realtime.ErrPlaygroundOnly
	case errors.Is(err, ErrCatalogNotRealtime):
		return realtime.ErrModelNotRealtime
	}
	return fmt.Errorf("resolve model: %w", err)
}
