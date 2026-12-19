//! The session's video encoder for runtime-encoded world streams (feature `video`).
//!
//! [`WorldEncoder`] owns one [`EncoderWorker`]: raw frames go in through its one-frame slot,
//! and each encoded frame leaves as a binary world frame on the session's `world_out` queue,
//! which WebSocket sends as is and WebRTC turns into a VP8 RTP track.

use crate::world::WORLD_BINARY_ID;
use semafore_core::protocol::binary::{self, WorldFrame as WireFrame};
use semafore_core::reducer::Event;
use semafore_media::video::{
    Backend, EncodeJob, EncoderConfig, EncoderWorker, VideoEncoder, VideoFeedback, WorkerEvent,
    open_encoder,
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
    /// Opens the session's VP8 encoder. Encoded frames go to `out`; if the encoder keeps
    /// failing, `events` gets `WorldFailed` for the current episode and the encoder stops.
    pub(crate) fn start(
        format: WorldFormat,
        out: mpsc::Sender<Vec<u8>>,
        events: mpsc::Sender<Event>,
        feedback: Arc<VideoFeedback>,
    ) -> Result<Self, String> {
        let encoder = open_encoder(Backend::Vp8, encoder_config(format))
            .map_err(|e| format!("video encoder: {e}"))?;
        Self::with_encoder(encoder, format, out, events, feedback)
    }

    pub(crate) fn with_encoder(
        encoder: Box<dyn VideoEncoder>,
        format: WorldFormat,
        out: mpsc::Sender<Vec<u8>>,
        events: mpsc::Sender<Event>,
        feedback: Arc<VideoFeedback>,
    ) -> Result<Self, String> {
        let episode = Arc::new(AtomicU64::new(1));
        let (current, fb) = (episode.clone(), feedback.clone());
        let mut dropped = 0u64;
        let worker = EncoderWorker::spawn(
            encoder,
            feedback.clone(),
            move |event: WorkerEvent<Meta>| {
                let (frame, meta) = match event {
                    WorkerEvent::Frame(frame, meta) => (frame, meta),
                    WorkerEvent::Failed { error, consecutive } => {
                        let reason =
                            format!("video encoder failed {consecutive} frames in a row: {error}");
                        // A plain thread, never inside the runtime: blocking_send is allowed.
                        let episode = current.load(Ordering::Acquire);
                        let _ = events.blocking_send(Event::WorldFailed { episode, reason });
                        return false;
                    }
                };
                // A frame encoded for an episode that a reset has since closed is never sent. It
                // may have consumed the reset's keyframe request (taken between the reset and its
                // encode), so ask again: the new episode must start at a keyframe.
                if meta.episode != current.load(Ordering::Acquire) {
                    fb.request_keyframe();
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
                        // Later frames reference this one: a keyframe is needed, rate-limited so
                        // a busy transport is not handed a run of large frames.
                        dropped += 1;
                        fb.request_keyframe_soon();
                        tracing::trace!(dropped, "encoded world frame dropped; transport busy");
                        true
                    }
                    Err(mpsc::error::TrySendError::Closed(_)) => false,
                }
            },
        )
        .map_err(|e| format!("video encoder thread: {e}"))?;
        // Every viewer starts at a keyframe.
        feedback.request_keyframe();
        Ok(Self {
            worker,
            episode,
            format,
        })
    }

    /// Whether the encoder has stopped (it failed, or the transport closed).
    pub(crate) fn stopped(&self) -> bool {
        self.worker.is_stopped()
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

#[cfg(test)]
mod tests {
    use super::*;
    use semafore_media::video::{EncodedFrame, I420Frame, VideoError, vp8_is_keyframe};
    use semafore_models::world::FrameCodec;
    use std::sync::Mutex;
    use std::sync::mpsc as std_mpsc;
    use std::time::Duration;

    /// Encodes nothing real: the output's first byte follows VP8's keyframe bit. Its
    /// `set_bitrate` can be made to wait on a gate, which holds the worker between taking a
    /// job and taking the keyframe request.
    /// Signals that the worker reached the gate, then waits to be released.
    type Gate = Arc<Mutex<Option<(std_mpsc::Sender<()>, std_mpsc::Receiver<()>)>>>;

    struct Gated {
        cfg: EncoderConfig,
        gate: Gate,
        fail: bool,
    }

    impl VideoEncoder for Gated {
        fn backend(&self) -> Backend {
            Backend::Vp8
        }
        fn config(&self) -> &EncoderConfig {
            &self.cfg
        }
        fn encode(
            &mut self,
            frame: &I420Frame,
            force: bool,
        ) -> Result<Option<EncodedFrame>, VideoError> {
            if self.fail {
                return Err(VideoError::Encoder("broken".into()));
            }
            Ok(Some(EncodedFrame {
                data: vec![u8::from(!force)],
                pts_ms: frame.pts_ms,
                keyframe: force,
            }))
        }
        fn set_bitrate(&mut self, _bps: u32) -> Result<(), VideoError> {
            if let Some((entered, release)) = self.gate.lock().unwrap().take() {
                entered.send(()).unwrap();
                release.recv().unwrap();
            }
            Ok(())
        }
    }

    const W: u32 = 4;
    const H: u32 = 4;

    fn format() -> WorldFormat {
        WorldFormat {
            codec: FrameCodec::Vp8,
            width: W,
            height: H,
            fps: 30,
        }
    }

    fn frame(episode: u64, seq: u64) -> WorldFrame {
        WorldFrame {
            episode,
            seq,
            action_seq: None,
            pts_ms: seq * 33,
            payload: Arc::from(vec![0u8; (W * H * 3) as usize]),
        }
    }

    /// (episode, keyframe) of the next binary world frame on `out`.
    fn next(out: &mut mpsc::Receiver<Vec<u8>>) -> (u64, bool) {
        let deadline = std::time::Instant::now() + Duration::from_secs(2);
        loop {
            if let Ok(bytes) = out.try_recv() {
                let w = binary::decode_world(&bytes).unwrap();
                return (w.episode, vp8_is_keyframe(w.payload));
            }
            assert!(std::time::Instant::now() < deadline, "no frame");
            std::thread::sleep(Duration::from_millis(1));
        }
    }

    #[test]
    fn a_reset_while_an_old_frame_is_mid_encode_still_starts_the_episode_at_a_keyframe() {
        let gate: Gate = Arc::default();
        let enc = Gated {
            cfg: EncoderConfig::realtime(W, H, 30),
            gate: Arc::clone(&gate),
            fail: false,
        };
        let (tx, mut out) = mpsc::channel(16);
        let (events, _events_rx) = mpsc::channel(4);
        let feedback = VideoFeedback::new();
        let we = WorldEncoder::with_encoder(Box::new(enc), format(), tx, events, feedback.clone())
            .unwrap();
        we.submit(frame(1, 1));
        assert_eq!(next(&mut out), (1, true));
        we.submit(frame(1, 2));
        assert_eq!(next(&mut out), (1, false));

        // The worker takes an episode-1 frame and stops before taking the keyframe request.
        let (entered_tx, entered) = std_mpsc::channel();
        let (release, release_rx) = std_mpsc::channel();
        *gate.lock().unwrap() = Some((entered_tx, release_rx));
        feedback.set_target_bitrate(1_000_000);
        we.submit(frame(1, 3));
        entered.recv_timeout(Duration::from_secs(2)).unwrap();
        // The reset lands now: its keyframe request is consumed by the old frame.
        we.reset(2);
        release.send(()).unwrap();
        we.submit(frame(2, 1));
        // The old frame is not sent, and episode 2 begins with a keyframe.
        assert_eq!(next(&mut out), (2, true));
    }

    #[test]
    fn an_encoder_that_keeps_failing_fails_the_episode_and_stops() {
        let enc = Gated {
            cfg: EncoderConfig::realtime(W, H, 30),
            gate: Arc::default(),
            fail: true,
        };
        let (tx, _out) = mpsc::channel(16);
        let (events, mut events_rx) = mpsc::channel(4);
        let we =
            WorldEncoder::with_encoder(Box::new(enc), format(), tx, events, VideoFeedback::new())
                .unwrap();
        let deadline = std::time::Instant::now() + Duration::from_secs(5);
        let mut seq = 0;
        let event = loop {
            if let Ok(e) = events_rx.try_recv() {
                break e;
            }
            assert!(std::time::Instant::now() < deadline, "no WorldFailed");
            seq += 1;
            we.submit(frame(1, seq));
            std::thread::sleep(Duration::from_millis(1));
        };
        match event {
            Event::WorldFailed { episode, reason } => {
                assert_eq!(episode, 1);
                assert!(reason.contains("video encoder failed"), "{reason}");
            }
            other => panic!("unexpected {other:?}"),
        }
        let deadline = std::time::Instant::now() + Duration::from_secs(2);
        while !we.stopped() && std::time::Instant::now() < deadline {
            std::thread::sleep(Duration::from_millis(1));
        }
        assert!(we.stopped());
    }
}
