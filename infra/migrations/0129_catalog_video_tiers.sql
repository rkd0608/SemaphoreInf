-- Plan 40 A6, ADR-155 §4 and §6: the catalog gains the avatar category beside world_model, and
-- video entries carry their resolution tier. A tier is its own catalog model (owner/name-<tier>);
-- a revision of a world or avatar class serves exactly one tier, named in capabilities.video.
-- Idempotent: applied on every host start.

-- avatar as a release modality and a model category. Replaced only while the old definition is
-- in place, so a restart takes no table lock.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'catalog_releases'::regclass
                   AND conname = 'catalog_releases_modality_check'
                   AND pg_get_constraintdef(oid) LIKE '%avatar%') THEN
        ALTER TABLE catalog_releases DROP CONSTRAINT IF EXISTS catalog_releases_modality_check;
        ALTER TABLE catalog_releases ADD CONSTRAINT catalog_releases_modality_check CHECK (modality IN
            ('speech','speech_to_speech','speech_recognition','world_model','avatar'));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'catalog_models'::regclass
                   AND conname = 'catalog_models_category_check'
                   AND pg_get_constraintdef(oid) LIKE '%avatar%') THEN
        ALTER TABLE catalog_models DROP CONSTRAINT IF EXISTS catalog_models_category_check;
        ALTER TABLE catalog_models ADD CONSTRAINT catalog_models_category_check CHECK (category IN
            ('speech','speech_to_speech','speech_recognition','world_model','avatar'));
    END IF;
END $$;

-- The model's tier, as pkg/modelapi.Video: <height>p<fps>, the video_out stream (ADR-154 §8),
-- the action schema a world model publishes, and how many video_out streams a session emits.
ALTER TABLE catalog_models ADD COLUMN IF NOT EXISTS video_tier TEXT;
ALTER TABLE catalog_models ADD COLUMN IF NOT EXISTS video_width INTEGER;
ALTER TABLE catalog_models ADD COLUMN IF NOT EXISTS video_height INTEGER;
ALTER TABLE catalog_models ADD COLUMN IF NOT EXISTS video_fps INTEGER;
ALTER TABLE catalog_models ADD COLUMN IF NOT EXISTS action_schema_id TEXT;
ALTER TABLE catalog_models ADD COLUMN IF NOT EXISTS video_out_streams INTEGER;

DO $$
BEGIN
    -- A tier is all or nothing, well formed, names its own stream, and only on a video class.
    -- coalesce(..., false): a NULL among the fields refuses rather than passes.
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'catalog_models'::regclass
                   AND conname = 'catalog_models_video_tier') THEN
        ALTER TABLE catalog_models ADD CONSTRAINT catalog_models_video_tier CHECK (
            (video_tier IS NULL AND video_width IS NULL AND video_height IS NULL AND video_fps IS NULL
                AND video_out_streams IS NULL AND action_schema_id IS NULL)
            OR coalesce(category IN ('world_model','avatar')
                AND video_tier ~ '^[1-9][0-9]{2,3}p[1-9][0-9]?$'
                AND video_width BETWEEN 128 AND 1920 AND video_width % 2 = 0
                AND video_height BETWEEN 128 AND 1080 AND video_height % 2 = 0
                AND video_fps BETWEEN 1 AND 60
                AND video_tier = video_height::text || 'p' || video_fps::text
                AND video_out_streams BETWEEN 1 AND 2
                AND (action_schema_id IS NULL OR action_schema_id ~ '^[a-z0-9][a-z0-9.-]{0,63}$'), false));
    END IF;
    -- A world model publishes its action schema, an avatar takes audio and has none.
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'catalog_models'::regclass
                   AND conname = 'catalog_models_video_actions') THEN
        ALTER TABLE catalog_models ADD CONSTRAINT catalog_models_video_actions CHECK (
            video_tier IS NULL
            OR (category = 'world_model' AND action_schema_id IS NOT NULL)
            OR (category = 'avatar' AND action_schema_id IS NULL));
    END IF;
    -- An avatar model is new with this migration, so every one has a tier from the start.
    -- world_model rows written before it keep working until their writer sets the tier.
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'catalog_models'::regclass
                   AND conname = 'catalog_models_avatar_tier') THEN
        ALTER TABLE catalog_models ADD CONSTRAINT catalog_models_avatar_tier CHECK (
            category <> 'avatar' OR video_tier IS NOT NULL);
    END IF;
    -- A revision of a video class names its one tier in capabilities.video (ADR-155 §4): no
    -- tier, no revision. NOT VALID leaves revisions recorded before ADR-155 as they are.
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'catalog_revisions'::regclass
                   AND conname = 'catalog_revisions_video_tier') THEN
        ALTER TABLE catalog_revisions ADD CONSTRAINT catalog_revisions_video_tier CHECK (
            coalesce(capabilities->>'class', '') NOT IN ('world','avatar')
            OR coalesce(jsonb_typeof(capabilities->'video') = 'object'
                AND coalesce(capabilities->'video'->>'tier', '') ~ '^[1-9][0-9]{2,3}p[1-9][0-9]?$'
                AND capabilities->'video'->>'tier' =
                    coalesce(capabilities->'video'->>'height', '') || 'p' || coalesce(capabilities->'video'->>'fps', '')
                AND (capabilities->>'class' <> 'world' OR jsonb_typeof(capabilities->'video'->'action_schema') = 'object'), false))
            NOT VALID;
    END IF;
END $$;
