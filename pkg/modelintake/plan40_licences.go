package modelintake

import (
	"slices"
	"time"
)

// Component roles in a model's serving path or binding on its weights (Plan 40 B).
const (
	RoleWeights       = "weights"
	RoleCode          = "code"
	RoleBaseModel     = "base_model"
	RoleVAE           = "vae"
	RoleTextEncoder   = "text_encoder"
	RoleImageEncoder  = "image_encoder"
	RoleAudioEncoder  = "audio_encoder"
	RoleFaceDetector  = "face_detector"
	RoleFaceLandmarks = "face_landmarks"
	RoleFaceParser    = "face_parser"
	RolePoseModel     = "pose_model"
	RoleDepthModel    = "depth_model"
	RoleTrainingData  = "training_data"
	RoleReferenceCode = "reference_code"
)

// LicenceComponent is one piece of what a model needs to serve, with its own licence evidence.
type LicenceComponent struct {
	Role    string     `json:"role"`
	Name    string     `json:"name"`
	Source  TextSource `json:"source"`
	Licence string     `json:"licence"` // as read at Source: an SPDX id, or the licence's own name
	Class   string     `json:"class"`
	// Binding: the component's terms bind what Semafore would serve, because it runs in the
	// serving path (as upstream ships it) or its terms attach to the weights (base model,
	// training data). Only binding components decide the record's class.
	Binding bool   `json:"binding"`
	Note    string `json:"note,omitempty"`
}

// ModelLicenceRecord is a dated ADR-152 §5 licence record for one release, checked component by
// component. Class is the strictest binding component's class, for the release as upstream ships
// it; RemedyClass is the class after Remedy, which nobody has built or checked yet. Reviewed
// stays false until the user (with counsel, for families) reviews it: an agent collected it.
type ModelLicenceRecord struct {
	Model       string             `json:"model"`
	Repo        string             `json:"repo"`
	Revision    string             `json:"revision"`
	CollectedAt time.Time          `json:"collected_at"`
	CollectedBy string             `json:"collected_by"`
	Evidence    Evidence           `json:"evidence"`
	Components  []LicenceComponent `json:"components"`
	Class       string             `json:"class"`
	NeedsReview bool               `json:"needs_review"`
	Conflicts   []string           `json:"conflicts,omitempty"`
	Conditions  []string           `json:"conditions,omitempty"`
	Remedy      string             `json:"remedy,omitempty"`
	RemedyClass string             `json:"remedy_class,omitempty"`
	Reviewed    bool               `json:"reviewed"`
}

// BindingClass is the strictest class among the record's binding components.
func (r ModelLicenceRecord) BindingClass() string {
	out := ClassCommercial
	for _, c := range r.Components {
		if c.Binding {
			out = stricter(out, c.Class)
		}
	}
	return out
}

// Plan40NonCommercial lists the Plan 40 models whose record is non_commercial as shipped:
// Plan 40 §B says such a finding stops that model until its remedy is built and re-recorded.
func Plan40NonCommercial() []string {
	var out []string
	for _, r := range Plan40LicenceRecords() {
		if r.Class == ClassNonCommercial {
			out = append(out, r.Model)
		}
	}
	return out
}

// plan40Collected is when the Plan 40 records were read from their sources.
var plan40Collected = time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)

const plan40Collector = "plan40-catalog session (agent); not reviewed"

// Pinned sources the records cite more than once.
const (
	hfBase    = "https://huggingface.co/"
	ghBase    = "https://github.com/"
	apacheSHA = "c71d239df91726fc519c6eb72d318ec65820627232b2f796219e87dcf35d0ab4" // Apache-2.0 text as Wan ships it
)

func hfFile(repo, rev, path, spdx, sha string, bytes int) TextSource {
	return TextSource{Kind: SourceHFFile, URL: hfBase + repo + "/blob/" + rev + "/" + path, PinnedRef: rev, Path: path,
		SPDX: spdx, SHA256: sha, Bytes: bytes, FoundBy: "hub repo file"}
}

func hfCard(repo, rev, found string) TextSource {
	return TextSource{Kind: SourceHFFile, URL: hfBase + repo + "/blob/" + rev + "/README.md", PinnedRef: rev, Path: "README.md",
		FoundBy: found}
}

func gh(repo, sha, path, spdx, textSHA string, bytes int) TextSource {
	return TextSource{Kind: SourceGitHub, URL: ghBase + repo + "/blob/" + sha + "/" + path, PinnedRef: sha, Path: path,
		SPDX: spdx, SHA256: textSHA, Bytes: bytes, FoundBy: "github.com/" + repo}
}

// Plan40LicenceRecords are the Plan 40 world and avatar records, read 2026-12-18 from the
// sources pinned in each component. The evidence trail is
// docs/licences/2026-12-18-plan40-world-and-avatar.md.
func Plan40LicenceRecords() []ModelLicenceRecord {
	recs := []ModelLicenceRecord{waypointRecord(), matrixGame35Record(), matrixGame2Record(),
		flashHeadLiteRecord(), museTalkRecord(), dittoRecord()}
	for i := range recs {
		recs[i].CollectedAt, recs[i].CollectedBy = plan40Collected, plan40Collector
		recs[i].Evidence.CollectedAt, recs[i].Evidence.Repo, recs[i].Evidence.Revision = plan40Collected, recs[i].Repo, recs[i].Revision
		recs[i].Evidence.CardReadable = true
		if recs[i].Evidence.HFFiles == nil {
			recs[i].Evidence.HFFiles = []string{}
		}
		recs[i].Components = slices.Clip(recs[i].Components)
	}
	return recs
}

func waypointRecord() ModelLicenceRecord {
	const repo, rev = "Overworld/Waypoint-1.5-1B", "391f92827075edcf4a8b3c8a2ddae010698f8636"
	return ModelLicenceRecord{
		Model: "overworld/waypoint-1.5-1b", Repo: repo, Revision: rev,
		Evidence: Evidence{DeclaredTag: "apache-2.0", Declared: "apache-2.0"},
		Components: []LicenceComponent{
			{Role: RoleWeights, Name: "Waypoint-1.5-1B transformer", Source: hfCard(repo, rev, "card tag and card text \"License: Apache 2\""),
				Licence: "apache-2.0", Class: ClassCommercial, Binding: true,
				Note: "no LICENSE file on the Hub repo and no other official copy of the text; the tag and card line are the only statement"},
			{Role: RoleVAE, Name: "taehv1_5 (Tiny Hunyuan autoencoder), shipped in the repo's vae/", Source: gh("madebyollin/taehv",
				"9055eee0391548d1787938d040a161cbe396bf98", "LICENSE", "mit", "532f9e394518ffddecd294a517d5b41d79d3d3866c3fb95a6cb0e8bcc02370bf", 1073),
				Licence: "mit", Class: ClassCommercial, Binding: true, Note: "the weights in vae/ are covered by the repo's Apache tag"},
			{Role: RoleCode, Name: "Hub repo Python (transformer/model.py, vae/ae_model.py, modular_blocks.py, __init__.py)",
				Source: hfCard(repo, rev, "file headers: GNU GPL v3 or later"), Licence: "gpl-3.0-or-later", Class: ClassCommercialConditions,
				Binding: false, Note: "GPL code; ADR-136 amendment 5 bars GPL from shipped images, so the engine uses its own port"},
			{Role: RoleReferenceCode, Name: "Overworldai/world_engine", Source: gh("Overworldai/world_engine",
				"68b316390d576dd9f671f552803526bbf8eb2ed5", "LICENSE", "gpl-3.0", "8ceb4b9ee5adedde47b31e975c1d90c73ad27b6b165a1dcd80c7c545eb65b903", 35147),
				Licence: "gpl-3.0", Class: ClassCommercialConditions, Binding: false, Note: "baseline only, as a separate process (Plan 40)"},
			{Role: RoleTrainingData, Name: "undisclosed (\"nearly 100x more data than Waypoint-1\")", Source: hfCard(repo, rev, "card Training Data"),
				Licence: "unknown", Class: ClassCommercial, Binding: false, Note: "provenance not published; game footage IP is a risk (inference)"},
		},
		Class: ClassCommercial, NeedsReview: true,
		Conflicts: []string{
			"declared apache-2.0 but no licence text at an official source (no Hub LICENSE file, no Overworld weights repo on GitHub)",
			"the Hub repo's own Python files carry GPL-3.0-or-later headers while the card says Apache 2",
		},
		Conditions: []string{"no GPL code (Hub repo .py files, world_engine, Biome) in the engine or runtime image",
			"pass the card's out-of-scope uses (impersonation, minors, IP) into customer terms"},
	}
}

func matrixGame35Record() ModelLicenceRecord {
	const repo, rev = "RiemannDynamics/Matrix-Game-3.5-Distilled", "0b38ca0b0dda2bb994c570e183ad36d1acd53be2"
	code := gh("Riemann-Dynamics/Matrix-Game-3.5", "fbf7def0693ae14f745ba35bf2a26215d4ef991d", "LICENSE", "apache-2.0",
		"d43b96112d60d83595395649e61c6bc215f568052a979320489556c6c1262eb1", 11347)
	return ModelLicenceRecord{
		Model: "riemann-dynamics/matrix-game-3.5", Repo: repo, Revision: rev,
		Evidence: Evidence{DeclaredTag: "apache-2.0", Declared: "apache-2.0", TextSource: code,
			BaseModels: []BaseLicence{{Repo: "Wan-AI/Wan2.2-TI2V-5B", Revision: "921dbaf3f1674a56f47e83fb80a34bac8a8f203e", Declared: "apache-2.0"}}},
		Components: []LicenceComponent{
			{Role: RoleWeights, Name: "Matrix-Game-3.5 distilled first-person (Base @c3b0c9c541b7 also apache-2.0)", Source: code,
				Licence: "apache-2.0", Class: ClassCommercial, Binding: true, Note: "Hub repos carry the tag but no LICENSE file; the GitHub repo's text is the source"},
			{Role: RoleCode, Name: "Matrix-Game-3.5 inference (DiffSynth-based, frustum, vendored Depth-Anything-3 source)", Source: code,
				Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
			{Role: RoleBaseModel, Name: "Wan2.2-TI2V-5B (DiT scaffold, VAE, umT5-xxl text encoder)", Source: gh("Wan-Video/Wan2.2",
				"1ea34ff48f87168174e12956e200b1d908b1c5ff", "LICENSE.txt", "apache-2.0", apacheSHA, 11357),
				Licence: "apache-2.0", Class: ClassCommercial, Binding: true, Note: "HF Wan-AI/Wan2.2-TI2V-5B@921dbaf3 tags apache-2.0"},
			{Role: RoleDepthModel, Name: "Depth-Anything-3 DA3NESTED-GIANT-LARGE-1.1 (metric depth for Mosaic Memory, both inference paths)",
				Source:  hfCard("depth-anything/DA3NESTED-GIANT-LARGE-1.1", "b2359bdf726fb44ef62acca04d629dcf158053e7", "card tag license: cc-by-nc-4.0"),
				Licence: "cc-by-nc-4.0", Class: ClassNonCommercial, Binding: true,
				Note: "the README's download step names this checkpoint; DA3METRIC-LARGE@4010e39f, DA3-LARGE-1.1@0e109ae3 are apache-2.0"},
		},
		Class: ClassNonCommercial, NeedsReview: true,
		Conflicts: []string{
			"weights and code are Apache-2.0 but the documented depth model DA3NESTED-GIANT-LARGE-1.1 is CC-BY-NC-4.0",
			"Riemann-Dynamics' relation to Skywork (Matrix-Game 1-3, 4) is not stated; provenance unverified",
		},
		Remedy:      "swap the depth model for an Apache-2.0 DA3 checkpoint (DA3METRIC-LARGE or DA3-LARGE-1.1), verify Mosaic Memory quality, re-record",
		RemedyClass: ClassCommercial,
	}
}

func matrixGame2Record() ModelLicenceRecord {
	const repo, rev = "Skywork/Matrix-Game-2.0", "08c42d1a99e57e79df60a964bb815618cdf460f8"
	code := gh("SkyworkAI/Matrix-Game", "51913b2bfa78a6d54de912b8348b1d318f4d36e2", "LICENSE", "mit",
		"ee101bfb8d12c8b5085869a2ee37e122ebb062440bfd8adb0e90ab4a111c8fef", 1118)
	wan := gh("Wan-Video/Wan2.1", "9737cba9c1c3c4d04b33fcad41c111989865d315", "LICENSE.txt", "apache-2.0", apacheSHA, 11357)
	return ModelLicenceRecord{
		Model: "skywork/matrix-game-2.0", Repo: repo, Revision: rev,
		Evidence: Evidence{DeclaredTag: "mit", Declared: "mit", TextSource: code,
			BaseModels: []BaseLicence{{Repo: "Skywork/SkyReels-V2-I2V-1.3B-540P", Revision: "e86231f3882225e5a93eeec740c77bc7f01954ca", Declared: "other"}}},
		Components: []LicenceComponent{
			{Role: RoleWeights, Name: "Matrix-Game-2.0 base_distilled and templerun_distilled", Source: code, Licence: "mit",
				Class: ClassCommercial, Binding: true, Note: "Hub tag mit, no Hub LICENSE file"},
			{Role: RoleBaseModel, Name: "SkyReels-V2-I2V-1.3B-540P (card base_model)", Source: TextSource{Kind: SourceGitHub,
				URL:       ghBase + "SkyworkAI/Skywork/blob/9c0d593e13f7999d15c12732b49d8591d0d39ae5/Skywork%20Community%20License.pdf",
				PinnedRef: "9c0d593e13f7999d15c12732b49d8591d0d39ae5", Path: "Skywork Community License.pdf",
				SHA256: "3b81e9d526827a175f780508a3a61a7a615ef7272dfd01d6652c4519d0c09e9e", Bytes: 105080,
				FoundBy: "SkyReels-V2 LICENSE (HF @e86231f3 license_name skywork-license) links it"},
				Licence: "skywork-community-license", Class: ClassCommercialConditions, Binding: true,
				Note: "commercial use allowed; revocable; no military or unlawful use; give users the source and a copy; " +
					"\"Skywork Inside\" labelling when derivatives go to open source or leaderboards; PRC law"},
			{Role: RoleVAE, Name: "Wan2.1 VAE (Wan2.1_VAE.pth in the repo)", Source: wan, Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
			{Role: RoleImageEncoder, Name: "open-clip xlm-roberta-large-vit-huge-14 (Wan2.1's bundle, in the repo)", Source: wan,
				Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
			{Role: RoleTrainingData, Name: "Minecraft (MineRL), GTA, Temple Run gameplay", Source: hfCard(repo, rev, "card acknowledgements"),
				Licence: "unknown", Class: ClassCommercial, Binding: false, Note: "game IP in training data is a risk (inference)"},
		},
		Class: ClassCommercialConditions, NeedsReview: true,
		Conflicts: []string{
			"card and code say MIT, but the base model SkyReels-V2-I2V-1.3B-540P is under the Skywork Community License, whose terms reach Model Derivatives",
			"Skywork Community License is not a catalog licence family yet: it needs the user's one-time family review",
		},
		Conditions: []string{"Skywork Community License terms passed into customer terms (no military or unlawful use)",
			"credit SkyReels-V2 / Skywork on the model page"},
	}
}

func flashHeadLiteRecord() ModelLicenceRecord {
	const repo, rev = "Soul-AILab/SoulX-FlashHead-1_3B", "74d81686a7bd750b276ec1ade295bc4077c5868a"
	const ltx, ltxRev = "Lightricks/LTX-Video", "8984fa25007f376c1a299016d0957a37a2f797bb"
	code := gh("Soul-AILab/SoulX-FlashHead", "8ca0f753181ec972eb6eff8455638f0878a74317", "LICENSE", "apache-2.0", apacheSHA, 11357)
	return ModelLicenceRecord{
		Model: "soul-ailab/soulx-flashhead-lite", Repo: repo, Revision: rev,
		Evidence: Evidence{DeclaredTag: "other", Declared: "other", TextSource: code},
		Components: []LicenceComponent{
			{Role: RoleWeights, Name: "Model_Lite DiT", Source: hfCard(repo, rev, "card Component Licenses: DiT weights Apache-2.0"),
				Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
			{Role: RoleCode, Name: "SoulX-FlashHead inference", Source: code, Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
			{Role: RoleBaseModel, Name: "Wan2.1-T2V-1.3B", Source: gh("Wan-Video/Wan2.1", "9737cba9c1c3c4d04b33fcad41c111989865d315",
				"LICENSE.txt", "apache-2.0", apacheSHA, 11357), Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
			{Role: RoleVAE, Name: "VAE_LTX: LTX-Video 0.9 VAE (sha256 265ca87c… identical to " + ltx + " vae/diffusion_pytorch_model.safetensors)",
				Source: hfFile(ltx, ltxRev, "ltx-video-2b-v0.9.license.txt", "",
					"dec004198b977478897006d2646aec31d8bcec1715cb25134e815922d5b04fe4", 16046),
				Licence: "ltx-video-0.9-rail-m (research only)", Class: ClassNonCommercial, Binding: true,
				Note: "RAIL-M dated 2024-11-22: grants only for the Permitted Purpose, \"academic or research purposes only, and " +
					"explicitly excludes commercialization\"; the same text was uploaded as License.txt on release day (@3f60e8796ea7)"},
			{Role: RoleAudioEncoder, Name: "facebook/wav2vec2-base-960h", Source: hfCard("facebook/wav2vec2-base-960h",
				"22aad52d435eb6dbaf354bdad9b0da84ce7d6156", "card tag"), Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
			{Role: RoleFaceDetector, Name: "MediaPipe (requirements.txt mediapipe==0.10.9, flash_head/utils/facecrop.py)",
				Source: gh("google-ai-edge/mediapipe", "e9957c0b93ea2f98182e7d885eef74f4cd03fd91", "LICENSE", "apache-2.0",
					"8707eef0533987efc5b155d64761eeb6e20793f50b9bd1a68dad1cf4719d0ed8", 12331), Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
		},
		Class: ClassNonCommercial, NeedsReview: true,
		Conflicts: []string{
			"GitHub LICENSE is Apache-2.0 but the Hub card says license: other",
			"the card calls the Lite VAE \"Open-RAIL-M\"; Lightricks' text for LTX-Video 0.9 is a research-only RAIL-M (Open RAIL-M with commercial use starts at 0.9.5)",
			"LTX-Video's Hub card linked the Apache code licence at release (2024-11-22) and changed to the model licence on 2025-02-04",
		},
		Remedy:      "serve SoulX-FlashHead Pro instead (Model_Pro with VAE_WAN, Apache-2.0 throughout per the card), or obtain a commercial licence for the LTX 0.9 VAE from Lightricks",
		RemedyClass: ClassCommercial,
	}
}

func museTalkRecord() ModelLicenceRecord {
	const repo, rev = "TMElyralab/MuseTalk", "b32b9e5e6dcb70f4c9206ca35d094a6e9eec5975"
	licence := hfFile(repo, rev, "LICENSE.txt", "mit", "b3cbfe5251275eee8273e17fe22cffda6d9b5e0913bea64fd3c3f0b338cfc227", 1091)
	notice := hfFile(repo, rev, "NOTICE", "", "68a140e516d9955f1e52b709854fa36dc64eff443d10499675e84ea453eb63aa", 13895)
	return ModelLicenceRecord{
		Model: "tmelyralab/musetalk-1.5", Repo: repo, Revision: rev,
		Evidence: Evidence{DeclaredTag: "mit", Declared: "mit", HFFiles: []string{"LICENSE.txt", "NOTICE"}, TextSource: licence},
		Components: []LicenceComponent{
			{Role: RoleWeights, Name: "musetalkV15/unet.pth", Source: licence, Licence: "mit", Class: ClassCommercial, Binding: true,
				Note: "card: \"The MuseTalk 1.5 model is released under the MIT License\"; GitHub LICENSE @69963839 is byte-identical"},
			{Role: RoleVAE, Name: "stabilityai/sd-vae-ft-mse", Source: hfCard("stabilityai/sd-vae-ft-mse",
				"31f26fdeee1355a5c34592e401dd41e45d25a493", "card tag"), Licence: "mit", Class: ClassCommercial, Binding: true},
			{Role: RoleAudioEncoder, Name: "whisper tiny (encoder only)", Source: gh("openai/whisper", "86098128c0b4f24f0e2aa2994de830614b474227",
				"LICENSE", "mit", "b5d65a59060e68c4ff940e1eddfa6f94b2d68fdf58ed7f4dd57721c997e35e9d", 1063),
				Licence: "mit", Class: ClassCommercial, Binding: true, Note: "HF openai/whisper-tiny@169d4a43 tags apache-2.0: both permissive"},
			{Role: RoleFaceParser, Name: "face-parse-bisenet (face-parsing.PyTorch 79999_iter.pth)", Source: gh("zllrunning/face-parsing.PyTorch",
				"d2e684cf1588b46145635e8fe7bcc29544e5537e", "LICENSE", "mit", "28bce57c2f234bdaa1619d066248ebe182904902bd09897dc95adf8c951ea826", 1060),
				Licence: "mit", Class: ClassCommercial, Binding: true},
			{Role: RolePoseModel, Name: "DWPose (yzd-v/DWPose)", Source: hfCard("yzd-v/DWPose", "1a7144101628d69ee7a3768d1ee3a094070dc388", "card tag"),
				Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
			{Role: RoleFaceDetector, Name: "S3FD via face-alignment (s3fd weights)", Source: gh("1adrianb/face-alignment",
				"608505febb47082eb83c2e54254294b3044d976f", "LICENSE", "bsd-3-clause", "cc001863f05fce94105ec8488ee55a273e1a85bffc788920705c63f2e7aeac0f", 1512),
				Licence: "bsd-3-clause (code); weights unstated", Class: ClassNeedsReview, Binding: true,
				Note: "NOTICE lists S3FD.pytorch with no licence; yxlijun/S3FD.pytorch@bccf1d99 and sfzhang15/SFD carry none; " +
					"runs at avatar preparation, which is per session for a customer's reference image"},
			{Role: RoleTrainingData, Name: "HDTF plus a private dataset", Source: TextSource{Kind: SourceGitHub,
				URL: ghBase + "MRzzm/HDTF/blob/bbde889bbab954c9a9ebcabe9962885c29f2165e/README.md", PinnedRef: "bbde889bbab954c9a9ebcabe9962885c29f2165e",
				Path: "README.md", SHA256: "ef2d7e598cc391e2945a49a54c76f22ee5aec277ddad49494945a9f29583a564", Bytes: 3880, FoundBy: "github.com/MRzzm/HDTF"},
				Licence: "cc-by-4.0 (annotations); YouTube videos of third parties", Class: ClassCommercialConditions, Binding: true,
				Note: "MuseTalk card and NOTICE: \"communicate with the HDTF owner about commercialization issues\""},
			{Role: RoleCode, Name: "third-party notices", Source: notice, Licence: "mit, apache-2.0, bsd-3-clause", Class: ClassCommercial, Binding: false},
		},
		Class: ClassNeedsReview, NeedsReview: true,
		Conflicts: []string{
			"weights are MIT, but they were trained on HDTF (YouTube talking-head videos) and the authors defer commercialisation questions to the HDTF owner",
			"the S3FD face detector's weights state no licence",
		},
		Conditions: []string{"HDTF commercialisation answer recorded (Plan 40: Ditto is the fallback if it fails)",
			"ship NOTICE with the engine image"},
		Remedy:      "replace S3FD with MediaPipe BlazeFace (Apache-2.0) and record the HDTF answer",
		RemedyClass: ClassCommercialConditions,
	}
}

func dittoRecord() ModelLicenceRecord {
	const repo, rev = "digital-avatar/ditto-talkinghead", "e4a2f60328ee7c32af585ac4b3cce299e4c8e254"
	licence := hfFile(repo, rev, "LICENSE", "apache-2.0", "43070e2d4e532684de521b885f385d0841030efa2b1a20bafb76133a5e1379c1", 11356)
	insight := TextSource{Kind: SourceGitHub, URL: ghBase + "deepinsight/insightface/blob/c183a873e3c9e049d384ecb4c819da0da9b3084b/README.md",
		PinnedRef: "c183a873e3c9e049d384ecb4c819da0da9b3084b", Path: "README.md",
		SHA256: "201c3baad27f5fde94bc3d9156619e7277a4a143ead3ad2d94a9eab6e7e7614b", Bytes: 17218, FoundBy: "github.com/deepinsight/insightface"}
	return ModelLicenceRecord{
		Model: "antgroup/ditto-talkinghead", Repo: repo, Revision: rev,
		Evidence: Evidence{DeclaredTag: "", Declared: "apache-2.0", HFFiles: []string{"LICENSE"}, TextSource: licence},
		Components: []LicenceComponent{
			{Role: RoleWeights, Name: "Ditto LMDM v0.4 and motion/appearance/warp/decoder/stitch networks", Source: licence,
				Licence: "apache-2.0", Class: ClassCommercial, Binding: true, Note: "the card has no licence tag; the Hub LICENSE file equals GitHub's"},
			{Role: RoleCode, Name: "ditto-talkinghead inference", Source: gh("antgroup/ditto-talkinghead", "c3e47eee2e626500017a0556b470d6d4182f85e8",
				"LICENSE", "apache-2.0", "43070e2d4e532684de521b885f385d0841030efa2b1a20bafb76133a5e1379c1", 11356),
				Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
			{Role: RoleFaceDetector, Name: "InsightFace det_10g / insightface_det (core/atomic_components/source2info.py)", Source: insight,
				Licence: "insightface models: non-commercial research only", Class: ClassNonCommercial, Binding: true},
			{Role: RoleFaceLandmarks, Name: "InsightFace 2d106det / landmark106 (source2info.py)", Source: insight,
				Licence: "insightface models: non-commercial research only", Class: ClassNonCommercial, Binding: true},
			{Role: RoleFaceLandmarks, Name: "MediaPipe BlazeFace, face mesh, face_landmarker.task (landmark478)",
				Source: gh("google-ai-edge/mediapipe", "e9957c0b93ea2f98182e7d885eef74f4cd03fd91", "LICENSE", "apache-2.0",
					"8707eef0533987efc5b155d64761eeb6e20793f50b9bd1a68dad1cf4719d0ed8", 12331), Licence: "apache-2.0", Class: ClassCommercial, Binding: true},
			{Role: RoleBaseModel, Name: "LivePortrait (motion, warp, landmark203 lineage)", Source: gh("KlingAIResearch/LivePortrait",
				"9b294b3d0536135442ea73cb01e6cb3ca7029dd3", "LICENSE", "mit", "75fcad03ad21369e9eeb369b97b73fc0bba7f7f3243d0a661f968bd1478207bb", 1417),
				Licence: "mit (InsightFace models excluded)", Class: ClassCommercial, Binding: true,
				Note: "LICENSE: commercial users \"should remove and replace InsightFace's detection models\""},
			{Role: RoleAudioEncoder, Name: "HuBERT streaming encoder (hubert_streaming_fix_kv.onnx)", Source: licence,
				Licence: "apache-2.0 (shipped under the repo LICENSE); upstream checkpoint not named", Class: ClassCommercial, Binding: true,
				Note: "upstream HuBERT checkpoint unverified"},
		},
		Class: ClassNonCommercial, NeedsReview: true,
		Conflicts: []string{
			"code and weights are Apache-2.0, but the shipped avatar registration path runs InsightFace's detector and 106-point landmarks, which are non-commercial research only",
			"the upstream HuBERT checkpoint behind hubert_streaming_fix_kv.onnx is not named",
		},
		Remedy:      "replace InsightFace det_10g and landmark106 with MediaPipe (Plan 40's \"Ditto with a MediaPipe detector\"), verify quality, re-record",
		RemedyClass: ClassCommercial,
	}
}
