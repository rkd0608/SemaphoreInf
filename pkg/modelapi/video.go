package modelapi

import (
	"fmt"
	"regexp"
	"strings"
)

// Catalog categories of the video classes (ADR-155 §6). A video entry is one resolution tier
// of a world model or an avatar model: its id ends in the tier and it carries Video.
const (
	CategoryWorldModel = "world_model"
	CategoryAvatar     = "avatar"
)

// Bounds of a declared video stream, as the app spec's session.video_out (ADR-154 §8).
const (
	videoMinWidth, videoMaxWidth   = 128, 1920
	videoMinHeight, videoMaxHeight = 128, 1080
	videoMinFPS, videoMaxFPS       = 1, 60
	videoMaxStreams                = 2
)

var (
	// tierPattern is <height>p<fps>, e.g. 512p30, 720p30, 512p25 (ADR-155 §4).
	tierPattern     = regexp.MustCompile(`^[1-9][0-9]{2,3}p[1-9][0-9]?$`)
	schemaIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)
)

// Video is the tier a world-model or avatar catalog entry serves (ADR-155 §4, §6). One entry
// serves exactly one tier; its width, height and fps equal the app's session.video_out stream,
// and VideoOutStreams is how many video_out streams one session emits.
type Video struct {
	Tier   string `json:"tier"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	FPS    int    `json:"fps"`
	// ActionSchemaID names the published JSON Schema of world.action.value; world models only.
	ActionSchemaID  string `json:"action_schema_id,omitempty"`
	VideoOutStreams int    `json:"video_out_streams"`
}

// VideoCategory reports whether a category is a video class, which must declare a tier.
func VideoCategory(category string) bool {
	return category == CategoryWorldModel || category == CategoryAvatar
}

// TierName is the tier a stream of this height and frame rate is named by.
func TierName(height, fps int) string { return fmt.Sprintf("%dp%d", height, fps) }

// validateVideo checks the video fields of a catalog entry: a video category needs a tier,
// a tier is only for a video category, and the tier, stream and action schema agree.
func (m Model) validateVideo() error {
	v := m.Video
	switch {
	case !VideoCategory(m.Category):
		if v != nil {
			return fmt.Errorf("model %s: video fields are only for the %s and %s categories", m.ID, CategoryWorldModel, CategoryAvatar)
		}
		return nil
	case v == nil || v.Tier == "":
		return fmt.Errorf("model %s: a %s entry needs video.tier (one catalog entry per resolution tier)", m.ID, m.Category)
	case !tierPattern.MatchString(v.Tier):
		return fmt.Errorf("model %s: video.tier %q must be <height>p<fps>, e.g. 512p30", m.ID, v.Tier)
	case v.Width < videoMinWidth || v.Width > videoMaxWidth || v.Height < videoMinHeight || v.Height > videoMaxHeight ||
		v.Width%2 != 0 || v.Height%2 != 0:
		return fmt.Errorf("model %s: video size %dx%d must be even, %d-%d by %d-%d", m.ID, v.Width, v.Height,
			videoMinWidth, videoMaxWidth, videoMinHeight, videoMaxHeight)
	case v.FPS < videoMinFPS || v.FPS > videoMaxFPS:
		return fmt.Errorf("model %s: video.fps %d must be %d-%d", m.ID, v.FPS, videoMinFPS, videoMaxFPS)
	case v.Tier != TierName(v.Height, v.FPS):
		return fmt.Errorf("model %s: video.tier %q does not name a %dp stream at %d fps", m.ID, v.Tier, v.Height, v.FPS)
	case !strings.HasSuffix(m.ID, "-"+v.Tier):
		return fmt.Errorf("model %s: a video entry's id ends in its tier (-%s)", m.ID, v.Tier)
	case v.VideoOutStreams < 1 || v.VideoOutStreams > videoMaxStreams:
		return fmt.Errorf("model %s: video.video_out_streams %d must be 1-%d", m.ID, v.VideoOutStreams, videoMaxStreams)
	case m.Category == CategoryWorldModel && !schemaIDPattern.MatchString(v.ActionSchemaID):
		return fmt.Errorf("model %s: a world model needs video.action_schema_id", m.ID)
	case m.Category == CategoryAvatar && v.ActionSchemaID != "":
		return fmt.Errorf("model %s: an avatar takes audio, not actions: no video.action_schema_id", m.ID)
	}
	return nil
}
