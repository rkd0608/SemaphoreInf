package appdir

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// The public test models (Plan 39 §9a): semafore/echo, semafore/fake-turn and
// semafore/fake-duplex, CPU fakes from semafore-engines (R2, commit 3020f10). Their records come
// from R2's conformance and control-schema files, embedded so every host seeds the same thing.
//
//go:embed catalog_test_models.json
var catalogTestModelsJSON []byte

// catalogTestModels is catalog_test_models.json.
type catalogTestModels struct {
	Release  CatalogRelease     `json:"release"`
	Revision string             `json:"revision"`
	Models   []catalogTestModel `json:"models"`
}

// catalogTestModel is one test model's record.
type catalogTestModel struct {
	Model              string          `json:"model"`
	DisplayName        string          `json:"display_name"`
	Tagline            string          `json:"tagline"`
	App                string          `json:"app"`
	Engine             string          `json:"engine"`
	ProtocolVersion    string          `json:"protocol_version"`
	Capabilities       json.RawMessage `json:"capabilities"`
	ControlSchema      json.RawMessage `json:"control_schema"`
	Conformance        CatalogEvidence `json:"conformance"`
	Conformant         bool            `json:"conformant"`
	SessionsPerReplica int             `json:"sessions_per_replica"`
}

// pinnedImage finds a digest-pinned image reference in an app spec.
var pinnedImage = regexp.MustCompile(`@(sha256:[0-9a-f]{64})$`)

// CatalogTestModelSeed reports one test model: seeded now, already there, or why it waits.
type CatalogTestModelSeed struct {
	Model   string `json:"model"`
	State   string `json:"state"` // seeded, present or pending
	Pending string `json:"pending,omitempty"`
}

// SeedCatalogTestModels publishes each test model whose app R2 has deployed in the catalog org
// with a digest-pinned image, and leaves the rest pending. It is idempotent: a model whose
// alias is set is left alone. Without a catalog owner org nothing is seeded.
func (s *Store) SeedCatalogTestModels(ctx context.Context, actor string) ([]CatalogTestModelSeed, error) {
	var seed catalogTestModels
	if err := json.Unmarshal(catalogTestModelsJSON, &seed); err != nil {
		return nil, fmt.Errorf("test models: %w", err)
	}
	owner, err := catalogOwnerOrg(ctx, s.pool)
	if errors.Is(err, ErrCatalogNotConfigured) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]CatalogTestModelSeed, 0, len(seed.Models))
	for _, m := range seed.Models {
		res := CatalogTestModelSeed{Model: m.Model, State: "present"}
		var aliased bool
		err := s.pool.QueryRow(ctx, `SELECT alias_revision IS NOT NULL FROM catalog_models WHERE model_id=$1`, m.Model).Scan(&aliased)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return out, fmt.Errorf("test model %s: %w", m.Model, err)
		}
		if aliased {
			out = append(out, res)
			continue
		}
		var spec struct {
			Image string `json:"image"`
		}
		var raw []byte
		err = s.pool.QueryRow(ctx, `SELECT spec FROM app_registry WHERE app=$1 AND tenant_id=$2 AND state='active'`, m.App, owner).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			out = append(out, CatalogTestModelSeed{Model: m.Model, State: "pending", Pending: "app " + m.App + " is not deployed in the catalog org"})
			continue
		}
		if err != nil {
			return out, fmt.Errorf("test model %s: %w", m.Model, err)
		}
		digest := ""
		if json.Unmarshal(raw, &spec) == nil {
			if match := pinnedImage.FindStringSubmatch(spec.Image); match != nil {
				digest = match[1]
			}
		}
		if digest == "" {
			out = append(out, CatalogTestModelSeed{Model: m.Model, State: "pending", Pending: "app " + m.App + " image is not pinned by digest"})
			continue
		}
		if err := s.seedTestModel(ctx, actor, seed, m, digest); err != nil {
			return out, err
		}
		out = append(out, CatalogTestModelSeed{Model: m.Model, State: "seeded"})
	}
	return out, nil
}

// seedTestModel runs the operator flow for one test model: release, model, revision, publish,
// alias, live.
func (s *Store) seedTestModel(ctx context.Context, actor string, seed catalogTestModels, m catalogTestModel, digest string) error {
	model := m.Model
	rel, err := s.testModelRelease(ctx, actor, seed.Release)
	if err != nil {
		return err
	}
	in := CatalogModelInput{DisplayName: m.DisplayName, Tagline: m.Tagline, Provider: "Semafore",
		Category: "speech_to_speech", PlaygroundAllowed: true, PlaygroundReason: "Plan 39 §9a test model", TestMode: true}
	if err := s.PutCatalogModel(ctx, actor, model, in); err != nil {
		return fmt.Errorf("test model %s: %w", model, err)
	}
	sessions := m.SessionsPerReplica
	_, err = s.AddCatalogRevision(ctx, actor, model, CatalogRevisionInput{
		Revision: seed.Revision, ReleaseID: rel, EngineName: m.Engine, EngineVersion: seed.Release.Revision[:12],
		EngineImageDigest: digest, ProtocolVersion: m.ProtocolVersion, App: m.App, ServingTier: modelapi.TierTuned,
		Capabilities: m.Capabilities, ControlSchema: m.ControlSchema, Conformance: m.Conformance,
		ConformancePassed: m.Conformant, SessionsPerReplica: &sessions,
	})
	if err != nil && !errors.Is(err, ErrCatalogConflict) { // conflict: an earlier run got past this step
		return fmt.Errorf("test model %s: %w", model, err)
	}
	if _, err := s.PublishCatalogRevision(ctx, actor, model, seed.Revision); err != nil && !errors.Is(err, ErrCatalogConflict) {
		return fmt.Errorf("test model %s: %w", model, err)
	}
	if err := s.MoveCatalogAlias(ctx, actor, model, seed.Revision, "test model seeded"); err != nil && !errors.Is(err, ErrCatalogConflict) {
		return fmt.Errorf("test model %s: %w", model, err)
	}
	in.Status = "live"
	if err := s.PutCatalogModel(ctx, actor, model, in); err != nil {
		return fmt.Errorf("test model %s: %w", model, err)
	}
	return nil
}

// testModelRelease finds or records the one release all test models share.
func (s *Store) testModelRelease(ctx context.Context, actor string, r CatalogRelease) (string, error) {
	find := func() (string, error) {
		var id string
		err := s.pool.QueryRow(ctx, `SELECT release_id FROM catalog_releases WHERE source=$1 AND repo=$2 AND revision=$3`,
			r.Source, r.Repo, r.Revision).Scan(&id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("test model release: %w", err)
		}
		return id, nil
	}
	if id, err := find(); id != "" || err != nil {
		return id, err
	}
	created, err := s.CreateCatalogRelease(ctx, actor, r)
	if errors.Is(err, ErrCatalogConflict) { // another host recorded it first
		return find()
	}
	if err != nil {
		return "", fmt.Errorf("test model release: %w", err)
	}
	return created.ID, nil
}
