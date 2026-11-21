-- P22-B4 (ADR-112): the placement registry reference of a revision's image copy, pinned to the
-- same manifest digest as image_digest. Null when the placement pulls from the platform
-- registry. Workers on the placement receive it as their pull reference.
ALTER TABLE app_placement_artifacts ADD COLUMN IF NOT EXISTS image_ref TEXT
    CHECK (image_ref IS NULL OR image_ref LIKE '%@' || image_digest);
