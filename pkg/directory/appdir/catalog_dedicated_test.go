package appdir

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

type copyFixture struct {
	*catalogFixture
	n int
}

func newCopyFixture(t *testing.T) *copyFixture {
	t.Helper()
	f := newCatalogFixture(t)
	m := catalogMigrations
	if err := f.Migrate(t.Context(), m+"0106_revision_image_cuda.sql", m+"0113_realtime_session_billing.sql", m+"0114_unified_credit_floor.sql",
		m+"0120_catalog_dedicated_copies.sql"); err != nil {
		t.Fatal(err)
	}
	f.reviewedGPUCost(t, "H100", 3_000_000)
	return &copyFixture{catalogFixture: f}
}

// customer makes an organization with an owner; paying orgs have a Stripe top-up.
func (f *copyFixture) customer(t *testing.T, paying bool) (org, owner string) {
	t.Helper()
	ctx := t.Context()
	f.n++
	subject := "copy-" + strconv.Itoa(f.n) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	owner, _, err := f.IssueLocalIdentity(ctx, subject, subject+"@example.test")
	if err != nil {
		t.Fatal(err)
	}
	o, err := f.CreateOrganization(ctx, owner, subject)
	if err != nil {
		t.Fatal(err)
	}
	ref := "test:" + subject
	if paying {
		ref = "stripe:test_" + subject
	}
	if _, err := f.GrantCredit(ctx, o.ID, 50_000_000, ref); err != nil {
		t.Fatal(err)
	}
	return o.ID, owner
}

// conditionsModel publishes a commercial_conditions model under an approved family.
func (f *copyFixture) conditionsModel(t *testing.T, model, day, app string) {
	t.Helper()
	ctx := t.Context()
	rel := f.intake(t, "nvidia/personaplex-7b-v1", "nvidia-open-model-license")
	in := CatalogModelInput{DisplayName: "PersonaPlex", Category: "speech_to_speech"}
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, in); err != nil {
		t.Fatal(err)
	}
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day, app, true)); err != nil {
		t.Fatal(err)
	}
	f.deployCatalogApp(t, app)
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day); err != nil {
		t.Fatal(err)
	}
	if err := f.MoveCatalogAlias(ctx, CatalogOperator, model, day, "first"); err != nil {
		t.Fatal(err)
	}
	in.Status, in.PlaygroundAllowed, in.PlaygroundReason = "live", true, "pending family review"
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, in); err != nil {
		t.Fatal(err)
	}
	if _, err := f.RecordCatalogLicence(ctx, CatalogOperator, rel.ID, githubEvidence("nvidia-open-model-license")); err != nil {
		t.Fatal(err)
	}
	fam := CatalogLicenceFamily{DisplayName: "NVIDIA Open Model License", LicenceIDs: []string{"nvidia-open-model-license"},
		Attribution: "Licensed by NVIDIA Corporation", Restrictions: []string{"Keep the guardrails"}, Caps: []string{}}
	if _, err := f.PutCatalogLicenceFamily(ctx, CatalogOperator, "nvidia-open-model-license", fam); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ApproveCatalogLicenceFamily(ctx, CatalogOperator, "nvidia-open-model-license", LicenceApproval{By: "user", Token: true}, "reviewed"); err != nil {
		t.Fatal(err)
	}
	if rec, err := f.ApplyCatalogLicenceFamily(ctx, CatalogOperator, rel.ID, "nvidia-open-model-license", "agent", ""); err != nil || rec.Class != modelapi.LicenceCommercialConditions {
		t.Fatalf("family: %+v %v", rec, err)
	}
}

// agreementModel publishes a needs_agreement model; it returns the release for the agreement.
func (f *copyFixture) agreementModel(t *testing.T, model, day, app string) CatalogRelease {
	t.Helper()
	ctx := t.Context()
	rel := f.intake(t, "fishaudio/realtime1-mini-thinker", "other")
	in := CatalogModelInput{DisplayName: "Fish", Category: "speech_to_speech"}
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, in); err != nil {
		t.Fatal(err)
	}
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day, app, true)); err != nil {
		t.Fatal(err)
	}
	f.deployCatalogApp(t, app)
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day); err != nil {
		t.Fatal(err)
	}
	if err := f.MoveCatalogAlias(ctx, CatalogOperator, model, day, "first"); err != nil {
		t.Fatal(err)
	}
	in.Status = "live"
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, in); err != nil {
		t.Fatal(err)
	}
	return rel
}

func TestPgCatalogCopyLicenceGate(t *testing.T) {
	f := newCopyFixture(t)
	ctx := t.Context()
	const day = "2026-12-17"
	f.servingModel(t, "qwen/qwen3-omni", day, "apache-2.0", "catalog-qwen-omni-20261217", false)
	f.servingModel(t, "lab/research", day, "cc-by-nc-4.0", "catalog-lab-research-20261217", true)
	f.servingModel(t, "lab/pending", day, "nvidia-open-model-license", "catalog-lab-pending-20261217", true)
	f.conditionsModel(t, "nvidia/personaplex", day, "catalog-nvidia-pp-20261217")
	fish := f.agreementModel(t, "fishaudio/realtime1-mini", day, "catalog-fish-rt1-20261217")
	org, owner := f.customer(t, true)

	cases := []struct {
		name, ref, app string
		want           error
		class          string
	}{
		{"commercial", "qwen/qwen3-omni", "my-qwen", nil, modelapi.LicenceCommercial},
		{"commercial pinned", "qwen/qwen3-omni@" + day, "my-qwen-pinned", nil, modelapi.LicenceCommercial},
		{"conditions", "nvidia/personaplex", "my-pp", nil, modelapi.LicenceCommercialConditions},
		{"non_commercial", "lab/research", "my-research", ErrCatalogCopyNonCommercial, ""},
		{"needs_review", "lab/pending", "my-pending", ErrCatalogCopyUnderReview, ""},
		{"needs_agreement without agreement", "fishaudio/realtime1-mini", "my-fish", ErrCatalogCopyAgreementRequired, ""},
		{"unknown model", "lab/nothing", "my-nothing", ErrNotFound, ""},
		{"unknown revision", "qwen/qwen3-omni@2026-01-01", "my-old", ErrNotFound, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := f.DeployCatalogCopy(ctx, owner, org, CatalogCopyInput{Ref: c.ref, App: c.app, Replicas: 1})
			if !errors.Is(err, c.want) {
				t.Fatalf("err %v, want %v", err, c.want)
			}
			if c.want != nil {
				return
			}
			if !got.Created || got.App != c.app || got.Revision != day || got.LicenceClass != c.class || got.AppID == "" ||
				got.Spec == nil || got.Spec.RealtimeAdapter != "2026-12-17" || got.Spec.MinWarm != 1 || got.Spec.MaxReplicas != 1 {
				t.Fatalf("copy: %+v spec %+v", got, got.Spec)
			}
			if (c.class == modelapi.LicenceCommercialConditions) != (got.Conditions != nil) {
				t.Fatalf("conditions: %+v", got.Conditions)
			}
			// The copy resolves by app name for the org, as /v1/realtime?model=<app> does.
			res, err := f.ResolveOrgApp(ctx, org, c.app)
			if err != nil || res.AdapterVersion != "2026-12-17" {
				t.Fatalf("resolve copy: %+v %v", res, err)
			}
		})
	}
	// The conditions travel with the copy.
	var cond []byte
	if err := f.pool.QueryRow(ctx, `SELECT conditions FROM app_catalog_copies WHERE org_id=$1 AND app='my-pp'`, org).Scan(&cond); err != nil {
		t.Fatal(err)
	}
	var lc modelapi.LicenceConditions
	if err := json.Unmarshal(cond, &lc); err != nil || lc.Attribution != "Licensed by NVIDIA Corporation" || len(lc.Restrictions) != 1 {
		t.Fatalf("stored conditions: %s %v", cond, err)
	}
	// A recorded agreement opens needs_agreement.
	if _, err := f.RecordCatalogAgreement(ctx, CatalogOperator, fish.ID, CatalogAgreementInput{ApprovedWithToken: true, Kind: "hosting",
		Counterparty: "Fish Audio", SignedOn: "2026-12-17", Scope: "hosted API and dedicated", DocumentRef: "contracts/fish.pdf", RecordedBy: "user"}); err != nil {
		t.Fatal(err)
	}
	if got, err := f.DeployCatalogCopy(ctx, owner, org, CatalogCopyInput{Ref: "fishaudio/realtime1-mini", App: "my-fish", Replicas: 2}); err != nil ||
		got.LicenceClass != modelapi.LicenceNeedsAgreement || got.Spec.MaxReplicas != 2 {
		t.Fatalf("with agreement: %+v %v", got, err)
	}
	// The table is append-only.
	if _, err := f.pool.Exec(ctx, `UPDATE app_catalog_copies SET replicas=3 WHERE org_id=$1`, org); err == nil {
		t.Fatal("app_catalog_copies changed")
	}
}

func TestPgCatalogCopyIdempotentAndConflicts(t *testing.T) {
	f := newCopyFixture(t)
	ctx := t.Context()
	f.servingModel(t, "qwen/qwen3-omni", "2026-12-17", "apache-2.0", "catalog-qwen-omni-20261217", false)
	f.servingModel(t, "qwen/qwen3-tts", "2026-12-17", "apache-2.0", "catalog-qwen-tts-20261217", false)
	org, owner := f.customer(t, true)
	in := CatalogCopyInput{Ref: "qwen/qwen3-omni", App: "lisbon-voice", Replicas: 1}
	first, err := f.DeployCatalogCopy(ctx, owner, org, in)
	if err != nil || !first.Created {
		t.Fatalf("first: %+v %v", first, err)
	}
	// Same name and revision: a no-op that returns the existing copy, even at another size.
	in.Replicas = 3
	again, err := f.DeployCatalogCopy(ctx, owner, org, in)
	if err != nil || again.Created || again.AppID != first.AppID || again.Replicas != 1 {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	pinned, err := f.DeployCatalogCopy(ctx, owner, org, CatalogCopyInput{Ref: "qwen/qwen3-omni@2026-12-17", App: "lisbon-voice", Replicas: 1})
	if err != nil || pinned.Created || pinned.AppID != first.AppID {
		t.Fatalf("pinned repeat: %+v %v", pinned, err)
	}
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM app_catalog_copies WHERE org_id=$1`, org).Scan(&n); err != nil || n != 1 {
		t.Fatalf("copies: %d %v", n, err)
	}
	// Another model under the same name, or an ordinary app's name, is refused.
	// The existing copy is read before the catalog: a pin to another revision of the same model is
	// a name conflict even when that revision does not exist (not a 404).
	if _, err := f.DeployCatalogCopy(ctx, owner, org, CatalogCopyInput{Ref: "qwen/qwen3-omni@2026-01-01", App: "lisbon-voice", Replicas: 1}); !errors.Is(err, ErrCatalogCopyNameTaken) {
		t.Fatalf("other revision: %v", err)
	}
	if _, err := f.DeployCatalogCopy(ctx, owner, org, CatalogCopyInput{Ref: "qwen/qwen3-tts", App: "lisbon-voice", Replicas: 1}); !errors.Is(err, ErrCatalogCopyNameTaken) {
		t.Fatalf("other model: %v", err)
	}
	f.deployCatalogAppSpecIn(t, org, owner, "plain-app")
	if _, err := f.DeployCatalogCopy(ctx, owner, org, CatalogCopyInput{Ref: "qwen/qwen3-tts", App: "plain-app", Replicas: 1}); !errors.Is(err, ErrCatalogCopyNameTaken) {
		t.Fatalf("plain app: %v", err)
	}
	// Invalid input.
	for _, bad := range []CatalogCopyInput{
		{Ref: "qwen", App: "x-app", Replicas: 1},
		{Ref: "qwen/qwen3-tts", App: "x-app", Replicas: 0},
		{Ref: "qwen/qwen3-tts", App: "x-app", Replicas: MaxCatalogCopyReplicas + 1},
		{Ref: "qwen/qwen3-tts", App: "Bad Name", Replicas: 1},
	} {
		if _, err := f.DeployCatalogCopy(ctx, owner, org, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	// Strict (free-credit) orgs are refused: dedicated deploys are for paying orgs.
	strict, strictOwner := f.customer(t, false)
	if _, err := f.DeployCatalogCopy(ctx, strictOwner, strict, CatalogCopyInput{Ref: "qwen/qwen3-tts", App: "strict-voice", Replicas: 1}); !errors.Is(err, ErrCatalogCopyPayingOnly) {
		t.Fatalf("strict: %v", err)
	}
	// Another org's member cannot copy into this org.
	if _, err := f.DeployCatalogCopy(ctx, strictOwner, org, CatalogCopyInput{Ref: "qwen/qwen3-tts", App: "intruder", Replicas: 1}); err == nil {
		t.Fatal("copied into another org")
	}
}

// deployCatalogAppSpecIn deploys an ordinary app named app in org.
func (f *copyFixture) deployCatalogAppSpecIn(t *testing.T, org, owner, app string) {
	t.Helper()
	saved, savedOwner := f.org, f.owner
	f.org, f.owner = org, owner
	defer func() { f.org, f.owner = saved, savedOwner }()
	f.deployCatalogAppSpec(t, app, `{"session":{"realtime_adapter":"2026-12-17","idle_timeout_s":120,"max_duration_s":3600}}`)
}

// The listing and model page carry dedicated economics where the licence allows a copy, and
// samples carry their latency and transcript.
func TestPgCatalogPublicDedicatedAndSamples(t *testing.T) {
	f := newCopyFixture(t)
	ctx := t.Context()
	const day = "2026-12-17"
	f.servingModel(t, "qwen/qwen3-omni", day, "apache-2.0", "catalog-qwen-omni-20261217", false)
	f.servingModel(t, "lab/research", day, "cc-by-nc-4.0", "catalog-lab-research-20261217", true)
	var hourly int64
	if err := f.pool.QueryRow(ctx, `SELECT micros_per_gpu_hour FROM app_gpu_prices WHERE gpu_type='H100' ORDER BY effective_from DESC LIMIT 1`).Scan(&hourly); err != nil {
		t.Fatal(err)
	}
	d, err := f.CatalogPublicModel(ctx, mustRef(t, "qwen/qwen3-omni"))
	if err != nil {
		t.Fatal(err)
	}
	if d.Dedicated == nil || d.Dedicated.GPUSet != "1x H100" || d.Dedicated.ReplicaPriceMicrosPerHour != hourly ||
		d.Dedicated.SessionsPerReplicaAtTarget != 10 {
		t.Fatalf("dedicated: %+v", d.Dedicated)
	}
	if nc, err := f.CatalogPublicModel(ctx, mustRef(t, "lab/research")); err != nil || nc.Dedicated != nil {
		t.Fatalf("non-commercial dedicated: %+v %v", nc.Dedicated, err)
	}
	good := []modelapi.Sample{{URL: "https://cdn.example/s.webm", Label: "Booking", MedianFirstAudioMS: 410, TranscriptURL: "https://cdn.example/s.json"}}
	if err := f.SetCatalogRevisionSamples(ctx, CatalogOperator, "qwen/qwen3-omni", day, good); err != nil {
		t.Fatal(err)
	}
	if d, err := f.CatalogPublicModel(ctx, mustRef(t, "qwen/qwen3-omni")); err != nil || len(d.Samples) != 1 ||
		d.Samples[0].MedianFirstAudioMS != 410 || d.Samples[0].TranscriptURL == "" {
		t.Fatalf("samples: %+v %v", d.Samples, err)
	}
	for _, bad := range []modelapi.Sample{
		{URL: "https://cdn.example/s.webm", Label: "x", TranscriptURL: "http://cdn.example/s.json"},
		{URL: "https://cdn.example/s.webm", Label: "x", MedianFirstAudioMS: -1},
	} {
		if err := f.SetCatalogRevisionSamples(ctx, CatalogOperator, "qwen/qwen3-omni", day, []modelapi.Sample{bad}); !errors.Is(err, ErrCatalogInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}
