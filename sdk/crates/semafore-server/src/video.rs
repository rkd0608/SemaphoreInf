//! The session's video encoder for runtime-encoded world streams (feature `video`).
//!
//! [`WorldEncoder`] owns one [`EncoderWorker`]: raw frames go in through its one-frame slot,
//! and each encoded frame leaves as a binary world frame on the session's `world_out` queue,
//! which WebSocket sends as is and WebRTC turns into a VP8 RTP track.

use crate::world::WORLD_BINARY_ID;
use semafore_core::protocol::binary::{self, WorldFrame as WireFrame};
use semafore_media::video::{
    Backend, EncodeJob, EncoderConfig, EncoderWorker, VideoFeedback, open_encoder,
};
use semafore_models::world::{WorldFormat, WorldFrame};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use tokio::sync::mpsc;

/// Encoder settings from the environment, over [`EncoderConfig::realtime`] defaults:
/// `SEMAFORE_VIDEO_BITRATE_BPS`, `SEMAFORE_VIDEO_SPEED` (1-16), `SEMAFORE_VIDEO_THREADS` and
/// `SEMAFORE_VIDEO_KEYFRAME_INTERVAL` (frames; 0 = only on request).
pub fn encoder_config(format: WorldFormat) -> EncoderConfig {
    let mut cfg = EncoderConfig::realtime(format.width, format.height, format.fps);
    let var = |name: &str| std::env::var(name).ok().and_then(|v| v.parse::<u32>().ok());
    if let Some(bps) = var("SEMAFORE_VIDEO_BITRATE_BPS") {
        cfg.bitrate_bps = bps;
    }
    if let Some(speed) = var("SEMAFORE_VIDEO_SPEED") {
        cfg.speed = speed;
    }
    if let Some(threads) = var("SEMAFORE_VIDEO_THREADS") {
        cfg.threads = threads;
    }
    if let Some(interval) = var("SEMAFORE_VIDEO_KEYFRAME_INTERVAL") {
        cfg.keyframe_interval = (interval > 0).then_some(interval);
    }
    cfg
}

/// Frame identity carried through the encoder.
struct Meta {
    episode: u64,
    seq: u64,
    action_seq: Option<u64>,
}

pub(crate) struct WorldEncoder {
    worker: EncoderWorker<Meta>,
    episode: Arc<AtomicU64>,
    format: WorldFormat,
}

impl WorldEncoder {
    pub(crate) fn start(
        format: WorldFormat,
        out: mpsc::Sender<Vec<u8>>,
        feedback: Arc<VideoFeedback>,
    ) -> Result<Self, String> {
        let encoder = open_encoder(Backend::Vp8, encoder_config(format))
            .map_err(|e| format!("video encoder: {e}"))?;
        let episode = Arc::new(AtomicU64::new(1));
        let (current, fb) = (episode.clone(), feedback.clone());
        let mut dropped = 0u64;
        let worker = EncoderWorker::spawn(encoder, feedback.clone(), move |frame, meta: Meta| {
            // A frame encoded for an episode that a reset has since closed is never sent.
            if meta.episode != current.load(Ordering::Acquire) {
                return true;
            }
            let bytes = binary::encode_world(&WireFrame {
                binary_id: WORLD_BINARY_ID,
                episode: meta.episode,
                seq: meta.seq,
                action_seq: meta.action_seq,
                pts_ms: frame.pts_ms,
                payload: &frame.data,
            });
            match out.try_send(bytes) {
                Ok(()) => true,
                Err(mpsc::error::TrySendError::Full(_)) => {
                    // Later frames reference this one: the next must be a keyframe.
                    dropped += 1;
                    fb.request_keyframe();
                    tracing::trace!(dropped, "encoded world frame dropped; transport busy");
                    true
                }
                Err(mpsc::error::TrySendError::Closed(_)) => false,
            }
        })
        .map_err(|e| format!("video encoder thread: {e}"))?;
        // Every viewer starts at a keyframe.
        feedback.request_keyframe();
        Ok(Self {
            worker,
            episode,
            format,
        })
    }

    pub(crate) fn submit(&self, frame: WorldFrame) {
        self.worker.submit(EncodeJob {
            width: self.format.width,
            height: self.format.height,
            pts_ms: frame.pts_ms,
            payload: frame.payload,
            meta: Meta {
                episode: frame.episode,
                seq: frame.seq,
                action_seq: frame.action_seq,
            },
        });
    }

    /// A new episode: drop the waiting frame and start it at a keyframe.
    pub(crate) fn reset(&self, episode: u64) {
        self.episode.store(episode, Ordering::Release);
        self.worker.restart();
    }
}

impl Drop for WorldEncoder {
    fn drop(&mut self) {
        let s = self.worker.stats();
        tracing::debug!(
            frames_in = s.frames_in.load(Ordering::Relaxed),
            dropped = s.frames_dropped.load(Ordering::Relaxed),
            encoded = s.frames_encoded.load(Ordering::Relaxed),
            keyframes = s.keyframes.load(Ordering::Relaxed),
            encode_us = s.encode_us.load(Ordering::Relaxed),
            "world encoder stopped"
        );
    }
}
