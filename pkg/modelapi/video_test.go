package modelapi

import (
	"strings"
	"testing"
)

const (
	worldVideo  = `"video":{"tier":"512p30","width":1024,"height":512,"fps":30,"action_schema_id":"keys-mouse-v1","video_out_streams":1}`
	avatarVideo = `"video":{"tier":"512p25","width":512,"height":512,"fps":25,"video_out_streams":1}`
)

func entry(id, category, video string) string {
	e := `{"id":"` + id + `","name":"N","category":"` + category + `","status":"coming_soon","tagline":"t","provider":"p"`
	if video != "" {
		e += "," + video
	}
	return `{"models":[` + e + `}]}`
}

func TestVideoEntriesParse(t *testing.T) {
	c, err := ParseCatalog(strings.NewReader(`{"models":[` +
		strings.TrimSuffix(strings.TrimPrefix(entry("waypoint-1.5-1b-512p30", CategoryWorldModel, worldVideo), `{"models":[`), `]}`) + "," +
		strings.TrimSuffix(strings.TrimPrefix(entry("musetalk-1.5-512p25", CategoryAvatar, avatarVideo), `{"models":[`), `]}`) + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	w, _ := c.Model("waypoint-1.5-1b-512p30")
	if w.Video == nil || w.Video.Tier != "512p30" || w.Video.ActionSchemaID != "keys-mouse-v1" || w.Video.VideoOutStreams != 1 {
		t.Fatalf("world video = %+v", w.Video)
	}
	a, _ := c.Model("musetalk-1.5-512p25")
	if a.Category != CategoryAvatar || a.Video == nil || a.Video.FPS != 25 || a.Public().Video == nil {
		t.Fatalf("avatar = %+v", a)
	}
	if !VideoCategory(CategoryAvatar) || VideoCategory("speech") || TierName(720, 30) != "720p30" {
		t.Fatal("VideoCategory / TierName")
	}
}

func TestVideoEntryWithoutTierIsRejected(t *testing.T) {
	bad := map[string]string{
		"world without video":   entry("w-512p30", CategoryWorldModel, ""),
		"avatar without video":  entry("a-512p25", CategoryAvatar, ""),
		"world with empty tier": entry("w-512p30", CategoryWorldModel, strings.Replace(worldVideo, `"tier":"512p30"`, `"tier":""`, 1)),
		"avatar tier omitted":   entry("a-512p25", CategoryAvatar, strings.Replace(avatarVideo, `"tier":"512p25",`, "", 1)),
	}
	for name, doc := range bad {
		_, err := ParseCatalog(strings.NewReader(doc))
		if err == nil || !strings.Contains(err.Error(), "video.tier") {
			t.Errorf("%s: err = %v, want a missing-tier refusal", name, err)
		}
	}
	// The database path validates the same way.
	if _, err := NewCatalog([]Model{{ID: "a-512p25", Name: "A", Category: CategoryAvatar, Status: "coming_soon"}}); err == nil {
		t.Fatal("NewCatalog accepted an avatar without a tier")
	}
}

func TestVideoFieldsAreChecked(t *testing.T) {
	bad := map[string]string{
		"tier on speech":         entry("s-512p30", "speech", worldVideo),
		"tier pattern":           entry("w-512p30", CategoryWorldModel, strings.Replace(worldVideo, `"512p30"`, `"hd"`, 1)),
		"tier disagrees":         entry("w-720p30", CategoryWorldModel, strings.Replace(worldVideo, `"512p30"`, `"720p30"`, 1)),
		"id lacks tier":          entry("waypoint", CategoryWorldModel, worldVideo),
		"odd width":              entry("w-512p30", CategoryWorldModel, strings.Replace(worldVideo, `1024`, `1023`, 1)),
		"too wide":               entry("w-512p30", CategoryWorldModel, strings.Replace(worldVideo, `1024`, `4096`, 1)),
		"fps too high":           entry("w-512p90", CategoryWorldModel, strings.NewReplacer(`"fps":30`, `"fps":90`, `512p30`, `512p90`).Replace(worldVideo)),
		"no streams":             entry("w-512p30", CategoryWorldModel, strings.Replace(worldVideo, `"video_out_streams":1`, `"video_out_streams":0`, 1)),
		"three streams":          entry("w-512p30", CategoryWorldModel, strings.Replace(worldVideo, `"video_out_streams":1`, `"video_out_streams":3`, 1)),
		"world without schema":   entry("w-512p30", CategoryWorldModel, strings.Replace(worldVideo, `"action_schema_id":"keys-mouse-v1",`, "", 1)),
		"avatar with schema":     entry("a-512p25", CategoryAvatar, strings.Replace(avatarVideo, `"fps":25,`, `"fps":25,"action_schema_id":"x",`, 1)),
		"unknown video field":    entry("a-512p25", CategoryAvatar, strings.Replace(avatarVideo, `"fps":25,`, `"fps":25,"codec":"vp8",`, 1)),
		"unknown category video": entry("v-512p30", "video", worldVideo),
	}
	for name, doc := range bad {
		if _, err := ParseCatalog(strings.NewReader(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
