package appdir

import (
	"strings"
	"testing"
)

// Plan 40 A6, ADR-155 §4 and §6 (migration 0129): the avatar category, video tier columns on a
// catalog model, and a revision of a world or avatar class must name its one tier.

func newVideoCatalogFixture(t *testing.T) *catalogFixture {
	t.Helper()
	f := newCatalogFixture(t)
	if err := f.Migrate(t.Context(), catalogMigrations+"0129_catalog_video_tiers.sql"); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPgCatalogVideoTierColumns(t *testing.T) {
	f := newVideoCatalogFixture(t)
	ctx := t.Context()
	insert := func(id, category, tail string) error {
		_, err := f.pool.Exec(ctx, `INSERT INTO catalog_models (model_id, display_name, category, video_tier, video_width,
  video_height, video_fps, action_schema_id, video_out_streams) VALUES ($1, 'M', $2, `+tail+`)`, id, category)
		return err
	}
	ok := map[string][3]string{
		"world tier":  {"overworld/waypoint-1.5-1b-512p30", "world_model", `'512p30', 1024, 512, 30, 'keys-mouse-v1', 1`},
		"avatar tier": {"tmelyralab/musetalk-1.5-512p25", "avatar", `'512p25', 512, 512, 25, NULL, 1`},
		"speech":      {"kyutai/moshi", "speech_to_speech", `NULL, NULL, NULL, NULL, NULL, NULL`},
		// world_model rows written before 0129 keep working until their writer sets the tier.
		"world without tier": {"overworld/legacy-world", "world_model", `NULL, NULL, NULL, NULL, NULL, NULL`},
	}
	for name, c := range ok {
		if err := insert(c[0], c[1], c[2]); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	bad := map[string][3]string{
		"avatar without tier": {"a/avatar-none", "avatar", `NULL, NULL, NULL, NULL, NULL, NULL`},
		"tier on speech":      {"a/speech-512p30", "speech", `'512p30', 1024, 512, 30, NULL, 1`},
		"tier disagrees":      {"a/world-720p30", "world_model", `'720p30', 1024, 512, 30, 'k', 1`},
		"partial tier":        {"a/world-512p30", "world_model", `'512p30', NULL, 512, 30, 'k', 1`},
		"odd width":           {"a/world-512p30b", "world_model", `'512p30', 1023, 512, 30, 'k', 1`},
		"three streams":       {"a/world-512p30c", "world_model", `'512p30', 1024, 512, 30, 'k', 3`},
		"world no schema":     {"a/world-512p30d", "world_model", `'512p30', 1024, 512, 30, NULL, 1`},
		"avatar with schema":  {"a/avatar-512p25", "avatar", `'512p25', 512, 512, 25, 'k', 1`},
		"unknown category":    {"a/video-512p30", "video", `'512p30', 1024, 512, 30, NULL, 1`},
	}
	for name, c := range bad {
		if err := insert(c[0], c[1], c[2]); err == nil || !strings.Contains(err.Error(), "check constraint") {
			t.Errorf("%s: err = %v, want a check constraint refusal", name, err)
		}
	}
	// avatar is also a release modality.
	if _, err := f.pool.Exec(ctx, `INSERT INTO catalog_releases (release_id, source, repo, revision, licence_id, licence_class,
  modality, intake_by) VALUES ('rel_avatar0001', 'huggingface', 'TMElyralab/MuseTalk', $1, 'mit', 'needs_review', 'avatar', 't')`,
		testCommit); err != nil {
		t.Fatalf("avatar release: %v", err)
	}
	// Re-running the migration on every host start changes nothing and fails nothing.
	if err := f.Migrate(ctx, catalogMigrations+"0129_catalog_video_tiers.sql"); err != nil {
		t.Fatal(err)
	}
}

// The revision constraint reads capabilities as ADR-155 §4 publishes them.
func TestPgCatalogVideoRevisionNeedsTier(t *testing.T) {
	f := newVideoCatalogFixture(t)
	var check func(caps string) bool
	if _, err := f.pool.Exec(t.Context(), `CREATE TABLE video_caps (capabilities JSONB NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	var def string
	if err := f.pool.QueryRow(t.Context(), `SELECT pg_get_constraintdef(oid) FROM pg_constraint
  WHERE conrelid = 'catalog_revisions'::regclass AND conname = 'catalog_revisions_video_tier'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	def = strings.TrimSuffix(def, " NOT VALID")
	if _, err := f.pool.Exec(t.Context(), `ALTER TABLE video_caps ADD CONSTRAINT caps_tier `+def); err != nil {
		t.Fatalf("copy constraint %q: %v", def, err)
	}
	check = func(caps string) bool {
		_, err := f.pool.Exec(t.Context(), `INSERT INTO video_caps VALUES ($1::jsonb)`, caps)
		return err == nil
	}
	const schema = `"action_schema":{"type":"object"}`
	cases := []struct {
		caps string
		ok   bool
	}{
		{`{"protocol_version":"2026-12-17"}`, true}, // speech: no class
		{`{"class":"world","video":{"tier":"512p30","width":1024,"height":512,"fps":30,` + schema + `}}`, true},
		{`{"class":"avatar","video":{"tier":"512p25","width":512,"height":512,"fps":25}}`, true},
		{`{"class":"world"}`, false},
		{`{"class":"avatar","video":{"width":512,"height":512,"fps":25}}`, false},
		{`{"class":"avatar","video":{"tier":"","height":512,"fps":25}}`, false},
		{`{"class":"world","video":{"tier":"720p30","height":512,"fps":30,` + schema + `}}`, false},
		{`{"class":"world","video":{"tier":"512p30","height":512,"fps":30}}`, false},
		{`{"class":"avatar","video":"512p25"}`, false},
	}
	for _, c := range cases {
		if got := check(c.caps); got != c.ok {
			t.Errorf("capabilities %s: accepted = %v, want %v", c.caps, got, c.ok)
		}
	}
}
