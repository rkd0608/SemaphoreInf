//! Video encoding for realtime sessions (Plan 40 A2, ADR-154).
//!
//! The runtime owns encoding: a model hands over host-memory frames (I420, or RGB24 that is
//! converted here) with presentation times in milliseconds, and one encoder per session turns
//! them into compressed frames for WebRTC or `world.stream`.
//!
//! - [`frame`]: [`I420Frame`] and RGB24 → I420 conversion (BT.601, limited range).
//! - [`VideoEncoder`]: the backend trait. [`vp8`] (feature `vp8`) is the libvpx VP8 realtime
//!   encoder used on hosts without a hardware encoder (H100 has no NVENC); `nvenc` (feature
//!   `nvenc`) is a compile-gated placeholder for GPUs that have one.
//! - [`stamp`]: a burned-in clock band for glass-to-glass probes.
//! - [`pipeline`]: drop-not-queue hand-off. At most one frame waits for the encoder; a newer
//!   frame replaces it. Keyframe requests (PLI/FIR, resets, a dropped encoded frame) and
//!   bandwidth estimates reach the encoder through [`VideoFeedback`].

pub mod frame;
#[cfg(feature = "nvenc")]
pub mod nvenc;
pub mod pipeline;
pub mod stamp;
#[cfg(feature = "vp8")]
pub mod vp8;

pub use frame::{I420Frame, RawFormat, rgb24_to_i420};
pub use pipeline::{
    EncodeJob, EncoderWorker, FrameSlot, KEYFRAME_MIN_INTERVAL, MAX_CONSECUTIVE_FAILURES,
    VideoFeedback, VideoStats, WorkerEvent,
};

/// Longest side of a frame, in pixels.
pub const MAX_SIDE: u32 = 8192;
/// Most pixels in one frame: 4096x2304 (room for 4K UHD). Bounds the memory one frame takes
/// (about 28 MiB as RGB24) whatever its shape.
pub const MAX_PIXELS: u64 = 4096 * 2304;

/// Checks that `width`x`height` is a frame size the encoders accept.
pub fn check_size(width: u32, height: u32) -> Result<(), VideoError> {
    let sides = (2..=MAX_SIDE).contains(&width) && (2..=MAX_SIDE).contains(&height);
    if sides && u64::from(width) * u64::from(height) <= MAX_PIXELS {
        Ok(())
    } else {
        Err(VideoError::Size(width, height))
    }
}

/// Lowest bitrate an encoder accepts, bits per second.
pub const MIN_BITRATE_BPS: u32 = 100_000;
/// Highest bitrate an encoder accepts, bits per second.
pub const MAX_BITRATE_BPS: u32 = 20_000_000;

#[derive(Clone, Debug, thiserror::Error, PartialEq, Eq)]
pub enum VideoError {
    #[error(
        "video frames must be 2 to 8192 pixels a side and at most 4096x2304 pixels in all, not {0}x{1}"
    )]
    Size(u32, u32),
    #[error("a {width}x{height} frame is {rgb} bytes as RGB24 or {i420} as I420, not {got}")]
    Payload {
        width: u32,
        height: u32,
        rgb: usize,
        i420: usize,
        got: usize,
    },
    #[error("the frame is {got_w}x{got_h} but the encoder is {want_w}x{want_h}")]
    Mismatch {
        got_w: u32,
        got_h: u32,
        want_w: u32,
        want_h: u32,
    },
    #[error("fps must be 1..=240, not {0}")]
    Fps(u32),
    #[error("the {0} video backend is not available in this build")]
    Unavailable(&'static str),
    #[error("video encoder: {0}")]
    Encoder(String),
    #[error("video decoder: {0}")]
    Decoder(String),
}

/// Encoder backends.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Backend {
    /// libvpx VP8 in software on host CPU cores (feature `vp8`).
    Vp8,
    /// NVIDIA NVENC (feature `nvenc`; not implemented yet).
    Nvenc,
}

/// How an encoder is set up. Bitrate changes at run time with [`VideoEncoder::set_bitrate`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct EncoderConfig {
    pub width: u32,
    pub height: u32,
    pub fps: u32,
    /// Target bitrate, bits per second.
    pub bitrate_bps: u32,
    /// Encoder threads. One stream per core is the planning unit; more threads cut latency.
    pub threads: u32,
    /// Realtime speed preset, 1 (best quality) to 16 (fastest). libvpx `cpu-used` is its
    /// negative.
    pub speed: u32,
    /// Frames between automatic keyframes; `None` sends keyframes only when asked (PLI/FIR,
    /// resets), which is what WebRTC wants.
    pub keyframe_interval: Option<u32>,
    /// Error-resilient bitstream (partitions decodable after loss).
    pub error_resilient: bool,
}

impl EncoderConfig {
    /// Realtime defaults for a stream: about 0.07 bits per pixel (2 Mbit/s at 1280x720x30),
    /// speed 8, one thread, a keyframe every 10 s as a safety net, error resilient.
    pub fn realtime(width: u32, height: u32, fps: u32) -> Self {
        Self {
            width,
            height,
            fps,
            bitrate_bps: default_bitrate(width, height, fps),
            threads: 1,
            speed: 8,
            keyframe_interval: Some(fps.max(1).saturating_mul(10)),
            error_resilient: true,
        }
    }

    pub fn validate(&self) -> Result<(), VideoError> {
        check_size(self.width, self.height)?;
        if !(1..=240).contains(&self.fps) {
            return Err(VideoError::Fps(self.fps));
        }
        Ok(())
    }
}

/// About 0.07 bits per pixel per frame, within [`MIN_BITRATE_BPS`]..=[`MAX_BITRATE_BPS`].
pub fn default_bitrate(width: u32, height: u32, fps: u32) -> u32 {
    let bps = u64::from(width) * u64::from(height) * u64::from(fps) * 7 / 100;
    clamp_bitrate(u32::try_from(bps).unwrap_or(MAX_BITRATE_BPS))
}

pub fn clamp_bitrate(bps: u32) -> u32 {
    bps.clamp(MIN_BITRATE_BPS, MAX_BITRATE_BPS)
}

/// One compressed frame.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct EncodedFrame {
    pub data: Vec<u8>,
    pub pts_ms: u64,
    pub keyframe: bool,
}

/// A video encoder backend. One per stream; not shared between threads.
pub trait VideoEncoder: Send {
    fn backend(&self) -> Backend;
    fn config(&self) -> &EncoderConfig;
    /// Encodes one frame. `None` when the encoder produced nothing for it (rate control
    /// skipped it). Realtime backends have no lookahead: output never lags input.
    fn encode(
        &mut self,
        frame: &I420Frame,
        force_keyframe: bool,
    ) -> Result<Option<EncodedFrame>, VideoError>;
    /// Changes the target bitrate (clamped to the accepted range) from the next frame on.
    fn set_bitrate(&mut self, bps: u32) -> Result<(), VideoError>;
}

/// Opens an encoder for `backend`.
pub fn open_encoder(
    backend: Backend,
    config: EncoderConfig,
) -> Result<Box<dyn VideoEncoder>, VideoError> {
    config.validate()?;
    match backend {
        #[cfg(feature = "vp8")]
        Backend::Vp8 => Ok(Box::new(vp8::Vp8Encoder::new(config)?)),
        #[cfg(not(feature = "vp8"))]
        Backend::Vp8 => Err(VideoError::Unavailable("vp8")),
        #[cfg(feature = "nvenc")]
        Backend::Nvenc => Ok(Box::new(nvenc::NvencEncoder::new(config)?)),
        #[cfg(not(feature = "nvenc"))]
        Backend::Nvenc => Err(VideoError::Unavailable("nvenc")),
    }
}

/// Whether a VP8 frame is a keyframe (RFC 6386 §9.1: bit 0 of the frame tag is 0).
pub fn vp8_is_keyframe(frame: &[u8]) -> bool {
    frame.first().is_some_and(|b| b & 1 == 0)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn default_bitrates_scale_with_pixels_and_stay_in_range() {
        assert_eq!(default_bitrate(1280, 720, 30), 1_935_360);
        assert_eq!(default_bitrate(1024, 512, 30), 1_101_004);
        assert_eq!(default_bitrate(16, 16, 1), MIN_BITRATE_BPS);
        assert_eq!(default_bitrate(8192, 8192, 240), MAX_BITRATE_BPS);
    }

    #[test]
    fn configs_are_validated() {
        assert!(EncoderConfig::realtime(1280, 720, 30).validate().is_ok());
        assert_eq!(
            EncoderConfig::realtime(1, 720, 30).validate(),
            Err(VideoError::Size(1, 720))
        );
        assert!(EncoderConfig::realtime(3840, 2160, 30).validate().is_ok());
        assert!(EncoderConfig::realtime(8192, 1024, 30).validate().is_ok());
        // A long thin frame within the side limit but over the pixel budget.
        assert_eq!(
            EncoderConfig::realtime(8192, 2048, 30).validate(),
            Err(VideoError::Size(8192, 2048))
        );
        assert_eq!(
            EncoderConfig::realtime(64, 64, 0).validate(),
            Err(VideoError::Fps(0))
        );
    }

    #[test]
    fn vp8_keyframe_bit_is_inverted() {
        assert!(vp8_is_keyframe(&[0x10, 0x02]));
        assert!(!vp8_is_keyframe(&[0x11, 0x02]));
        assert!(!vp8_is_keyframe(&[]));
    }

    #[test]
    fn missing_backends_say_so() {
        let cfg = EncoderConfig::realtime(64, 64, 30);
        #[cfg(not(feature = "nvenc"))]
        assert_eq!(
            open_encoder(Backend::Nvenc, cfg).err(),
            Some(VideoError::Unavailable("nvenc"))
        );
        #[cfg(not(feature = "vp8"))]
        assert_eq!(
            open_encoder(Backend::Vp8, cfg).err(),
            Some(VideoError::Unavailable("vp8"))
        );
        let _ = cfg;
    }
}
