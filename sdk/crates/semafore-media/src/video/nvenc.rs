//! NVENC backend placeholder (feature `nvenc`).
//!
//! H100, H200, B200, A100 and GB200 have no NVENC, so the preview encodes VP8 in software
//! ([`super::vp8`]). GPUs that have NVENC (L4, L40S, RTX PRO 6000, RTX 4090/5090) can take this
//! backend later; until then it compiles, so callers can select it behind the feature, and
//! reports [`VideoError::Unavailable`] when opened.

use super::{Backend, EncodedFrame, EncoderConfig, I420Frame, VideoEncoder, VideoError};

/// Not implemented: [`NvencEncoder::new`] always fails with [`VideoError::Unavailable`].
pub struct NvencEncoder {
    config: EncoderConfig,
}

impl NvencEncoder {
    pub fn new(config: EncoderConfig) -> Result<Self, VideoError> {
        config.validate()?;
        let _ = Self { config };
        Err(VideoError::Unavailable("nvenc"))
    }
}

impl VideoEncoder for NvencEncoder {
    fn backend(&self) -> Backend {
        Backend::Nvenc
    }

    fn config(&self) -> &EncoderConfig {
        &self.config
    }

    fn encode(&mut self, _: &I420Frame, _: bool) -> Result<Option<EncodedFrame>, VideoError> {
        Err(VideoError::Unavailable("nvenc"))
    }

    fn set_bitrate(&mut self, bps: u32) -> Result<(), VideoError> {
        self.config.bitrate_bps = bps;
        Ok(())
    }
}
