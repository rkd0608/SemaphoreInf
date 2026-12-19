//! Drop-not-queue hand-off between a frame producer and one encoder thread.
//!
//! A realtime stream never queues frames for the encoder: a frame that waits while a newer
//! one arrives is stale, so [`FrameSlot`] holds at most one and a newer frame replaces it.
//! [`EncoderWorker`] runs the encoder on its own thread (encoding a 720p frame takes
//! milliseconds of CPU and must not stall an async runtime) and applies [`VideoFeedback`]
//! before each frame: keyframe requests and the newest target bitrate.

use super::{EncodedFrame, I420Frame, VideoEncoder, VideoError, clamp_bitrate};
use std::sync::atomic::{AtomicBool, AtomicU32, AtomicU64, Ordering};
use std::sync::{Arc, Condvar, Mutex, PoisonError};
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

/// Shortest gap between keyframes asked for with [`VideoFeedback::request_keyframe_soon`].
/// A keyframe is several times the size of a delta frame: answering every PLI, FIR or lost
/// frame at once would flood a congested link with keyframes and keep it congested.
pub const KEYFRAME_MIN_INTERVAL: Duration = Duration::from_millis(500);

/// After this many frames in a row fail to encode, the worker reports
/// [`WorkerEvent::Failed`] and stops (about one second at 30 fps).
pub const MAX_CONSECUTIVE_FAILURES: u32 = 30;

/// How often repeated encode failures are logged after the first.
const FAILURE_LOG_INTERVAL: Duration = Duration::from_secs(10);

/// Never: no keyframe produced yet.
const NEVER: u64 = u64::MAX;

/// Requests from the transport to the encoder. Cheap to share; every field is latest-wins.
#[derive(Debug)]
pub struct VideoFeedback {
    /// A keyframe the next frame must be (a reset, a new viewer, a lost reference).
    forced: AtomicBool,
    /// A keyframe the viewer asked for, granted at most once per [`KEYFRAME_MIN_INTERVAL`].
    soon: AtomicBool,
    /// When the last keyframe was produced, microseconds since `epoch`; [`NEVER`] if none.
    last_keyframe_us: AtomicU64,
    epoch: Instant,
    /// Target bitrate in bits per second; 0 means no change asked.
    bitrate_bps: AtomicU32,
    keyframe_requests: AtomicU64,
}

impl Default for VideoFeedback {
    fn default() -> Self {
        Self {
            forced: AtomicBool::new(false),
            soon: AtomicBool::new(false),
            last_keyframe_us: AtomicU64::new(NEVER),
            epoch: Instant::now(),
            bitrate_bps: AtomicU32::new(0),
            keyframe_requests: AtomicU64::new(0),
        }
    }
}

impl VideoFeedback {
    pub fn new() -> Arc<Self> {
        Arc::default()
    }

    fn micros(&self, at: Instant) -> u64 {
        u64::try_from(at.saturating_duration_since(self.epoch).as_micros()).unwrap_or(NEVER - 1)
    }

    /// The next encoded frame must be a keyframe: a reset, a new viewer, or a frame the viewer
    /// can never get (an encode error, a frame of a closed episode). Never rate-limited.
    pub fn request_keyframe(&self) {
        self.keyframe_requests.fetch_add(1, Ordering::Relaxed);
        self.forced.store(true, Ordering::Release);
    }

    /// A keyframe the viewer asked for (PLI or FIR) or that a dropped frame calls for. It is
    /// kept until granted, but at most one is granted per [`KEYFRAME_MIN_INTERVAL`] after the
    /// last keyframe.
    pub fn request_keyframe_soon(&self) {
        self.keyframe_requests.fetch_add(1, Ordering::Relaxed);
        self.soon.store(true, Ordering::Release);
    }

    /// Takes a keyframe request due now.
    pub fn take_keyframe_request(&self) -> bool {
        self.take_keyframe_request_at(Instant::now())
    }

    /// Takes a keyframe request due at `now`: a forced one, or one asked for soon whose rate
    /// limit has passed (which then stays pending until it has).
    pub fn take_keyframe_request_at(&self, now: Instant) -> bool {
        if self.forced.swap(false, Ordering::AcqRel) {
            return true;
        }
        if !self.soon.load(Ordering::Acquire) {
            return false;
        }
        let last = self.last_keyframe_us.load(Ordering::Acquire);
        let limit = u64::try_from(KEYFRAME_MIN_INTERVAL.as_micros()).unwrap_or(u64::MAX);
        let due = last == NEVER || self.micros(now).saturating_sub(last) >= limit;
        due && self.soon.swap(false, Ordering::AcqRel)
    }

    /// Records a keyframe produced at `now` (forced, asked for or periodic): it answers any
    /// request asked for soon, and starts the rate limit's interval.
    pub fn note_keyframe_at(&self, now: Instant) {
        self.last_keyframe_us
            .store(self.micros(now), Ordering::Release);
        self.soon.store(false, Ordering::Release);
    }

    /// Asks for a new target bitrate (a bandwidth estimate already scaled for headroom).
    pub fn set_target_bitrate(&self, bps: u32) {
        self.bitrate_bps.store(bps.max(1), Ordering::Release);
    }

    /// Takes a pending bitrate change.
    pub fn take_target_bitrate(&self) -> Option<u32> {
        match self.bitrate_bps.swap(0, Ordering::AcqRel) {
            0 => None,
            bps => Some(bps),
        }
    }

    /// Keyframe requests made so far, of both kinds.
    pub fn keyframe_requests(&self) -> u64 {
        self.keyframe_requests.load(Ordering::Relaxed)
    }
}

#[derive(Debug)]
struct SlotState<T> {
    item: Option<T>,
    closed: bool,
    replaced: u64,
}

/// Holds at most one item; [`FrameSlot::put`] replaces what is waiting.
#[derive(Debug)]
pub struct FrameSlot<T> {
    state: Mutex<SlotState<T>>,
    ready: Condvar,
}

impl<T> Default for FrameSlot<T> {
    fn default() -> Self {
        Self {
            state: Mutex::new(SlotState {
                item: None,
                closed: false,
                replaced: 0,
            }),
            ready: Condvar::new(),
        }
    }
}

impl<T> FrameSlot<T> {
    fn lock(&self) -> std::sync::MutexGuard<'_, SlotState<T>> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Puts `item` in the slot. Returns whether it replaced one that was still waiting.
    pub fn put(&self, item: T) -> bool {
        let mut state = self.lock();
        if state.closed {
            return false;
        }
        let replaced = state.item.replace(item).is_some();
        if replaced {
            state.replaced += 1;
        }
        drop(state);
        self.ready.notify_one();
        replaced
    }

    /// Empties the slot (a reset makes the waiting frame obsolete).
    pub fn clear(&self) -> bool {
        self.lock().item.take().is_some()
    }

    /// Waits for an item; `None` once the slot is closed.
    pub fn take(&self) -> Option<T> {
        let mut state = self.lock();
        loop {
            if let Some(item) = state.item.take() {
                return Some(item);
            }
            if state.closed {
                return None;
            }
            state = self
                .ready
                .wait(state)
                .unwrap_or_else(PoisonError::into_inner);
        }
    }

    /// Takes an item without waiting.
    pub fn try_take(&self) -> Option<T> {
        self.lock().item.take()
    }

    /// Closes the slot: waiting takers return `None`, and later puts are ignored.
    pub fn close(&self) {
        let mut state = self.lock();
        state.closed = true;
        state.item = None;
        drop(state);
        self.ready.notify_all();
    }

    /// Items replaced before they were taken (dropped frames).
    pub fn replaced(&self) -> u64 {
        self.lock().replaced
    }
}

/// One raw frame for the encoder and what the caller wants back with its output.
#[derive(Debug)]
pub struct EncodeJob<M> {
    pub width: u32,
    pub height: u32,
    pub pts_ms: u64,
    /// RGB24 or I420 bytes, told apart by length.
    pub payload: Arc<[u8]>,
    pub meta: M,
}

/// Counters of one encoder worker.
#[derive(Debug, Default)]
pub struct VideoStats {
    pub frames_in: AtomicU64,
    /// Frames replaced in the slot before the encoder took them.
    pub frames_dropped: AtomicU64,
    pub frames_encoded: AtomicU64,
    pub keyframes: AtomicU64,
    pub bytes_out: AtomicU64,
    /// Time spent converting and encoding, microseconds.
    pub encode_us: AtomicU64,
    pub errors: AtomicU64,
    /// Bitrate changes the encoder refused (frames were still encoded).
    pub bitrate_errors: AtomicU64,
    last_error: Mutex<Option<VideoError>>,
}

impl VideoStats {
    /// Why the most recent frame that failed was not encoded.
    pub fn last_error(&self) -> Option<VideoError> {
        self.last_error
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .clone()
    }

    fn set_last_error(&self, e: VideoError) {
        *self
            .last_error
            .lock()
            .unwrap_or_else(PoisonError::into_inner) = Some(e);
    }
}

/// What an [`EncoderWorker`] hands its sink.
#[derive(Debug)]
pub enum WorkerEvent<M> {
    /// An encoded frame, with its job's `meta`.
    Frame(EncodedFrame, M),
    /// [`MAX_CONSECUTIVE_FAILURES`] frames in a row failed to encode; the worker has stopped.
    Failed { error: VideoError, consecutive: u32 },
}

/// An encoder on its own thread, fed through a [`FrameSlot`].
pub struct EncoderWorker<M: Send + 'static> {
    slot: Arc<FrameSlot<EncodeJob<M>>>,
    feedback: Arc<VideoFeedback>,
    stats: Arc<VideoStats>,
    stopped: Arc<AtomicBool>,
    thread: Option<JoinHandle<()>>,
}

/// Counts and logs encode failures: the first at once, repeats at most every
/// [`FAILURE_LOG_INTERVAL`].
#[derive(Default)]
struct Failures {
    consecutive: u32,
    unlogged: u64,
    logged_at: Option<Instant>,
}

impl Failures {
    fn record(&mut self, e: &VideoError) -> u32 {
        self.consecutive = self.consecutive.saturating_add(1);
        let now = Instant::now();
        match self.logged_at {
            Some(at) if now.duration_since(at) < FAILURE_LOG_INTERVAL => self.unlogged += 1,
            first => {
                if first.is_none() {
                    tracing::warn!(error = %e, "video frame failed to encode; skipped");
                } else {
                    tracing::warn!(
                        error = %e,
                        since_last_log = self.unlogged + 1,
                        consecutive = self.consecutive,
                        "video frames still failing to encode"
                    );
                }
                self.logged_at = Some(now);
                self.unlogged = 0;
            }
        }
        self.consecutive
    }
}

impl<M: Send + 'static> EncoderWorker<M> {
    /// Starts the worker. `sink` gets each encoded frame and returns `false` to stop. A frame
    /// that cannot be converted or encoded is counted, logged (rate-limited) and skipped, and
    /// the next one is forced to a keyframe so the decoder can recover; after
    /// [`MAX_CONSECUTIVE_FAILURES`] in a row the sink gets [`WorkerEvent::Failed`] and the
    /// worker stops.
    pub fn spawn<F>(
        mut encoder: Box<dyn VideoEncoder>,
        feedback: Arc<VideoFeedback>,
        mut sink: F,
    ) -> std::io::Result<Self>
    where
        F: FnMut(WorkerEvent<M>) -> bool + Send + 'static,
    {
        let slot: Arc<FrameSlot<EncodeJob<M>>> = Arc::default();
        let stats: Arc<VideoStats> = Arc::default();
        let stopped = Arc::new(AtomicBool::new(false));
        let (s, f, st, done) = (
            slot.clone(),
            feedback.clone(),
            stats.clone(),
            stopped.clone(),
        );
        let thread = std::thread::Builder::new()
            .name("semafore-video-encode".into())
            .spawn(move || {
                let mut failures = Failures::default();
                while let Some(job) = s.take() {
                    let started = Instant::now();
                    let out = encode_job(encoder.as_mut(), &f, &st, &job);
                    st.encode_us.fetch_add(
                        u64::try_from(started.elapsed().as_micros()).unwrap_or(u64::MAX),
                        Ordering::Relaxed,
                    );
                    let keep = match out {
                        Ok(Some(frame)) => {
                            failures.consecutive = 0;
                            st.frames_encoded.fetch_add(1, Ordering::Relaxed);
                            st.bytes_out
                                .fetch_add(frame.data.len() as u64, Ordering::Relaxed);
                            if frame.keyframe {
                                st.keyframes.fetch_add(1, Ordering::Relaxed);
                                f.note_keyframe_at(Instant::now());
                            }
                            sink(WorkerEvent::Frame(frame, job.meta))
                        }
                        Ok(None) => true,
                        Err(error) => {
                            st.errors.fetch_add(1, Ordering::Relaxed);
                            f.request_keyframe();
                            let consecutive = failures.record(&error);
                            st.set_last_error(error.clone());
                            if consecutive >= MAX_CONSECUTIVE_FAILURES {
                                tracing::error!(error = %error, consecutive, "video encoder stopped");
                                let _ = sink(WorkerEvent::Failed { error, consecutive });
                                false
                            } else {
                                true
                            }
                        }
                    };
                    if !keep {
                        break;
                    }
                }
                s.close();
                done.store(true, Ordering::Release);
            })?;
        Ok(Self {
            slot,
            feedback,
            stats,
            stopped,
            thread: Some(thread),
        })
    }

    /// Hands a frame to the encoder. Returns whether it replaced a frame still waiting.
    pub fn submit(&self, job: EncodeJob<M>) -> bool {
        self.stats.frames_in.fetch_add(1, Ordering::Relaxed);
        let replaced = self.slot.put(job);
        if replaced {
            self.stats.frames_dropped.fetch_add(1, Ordering::Relaxed);
        }
        replaced
    }

    /// Drops a waiting frame and forces the next one to a keyframe (a reset).
    pub fn restart(&self) {
        self.slot.clear();
        self.feedback.request_keyframe();
    }

    /// Whether the worker has stopped (its sink returned `false` or it failed).
    pub fn is_stopped(&self) -> bool {
        self.stopped.load(Ordering::Acquire)
    }

    pub fn feedback(&self) -> &Arc<VideoFeedback> {
        &self.feedback
    }

    pub fn stats(&self) -> &Arc<VideoStats> {
        &self.stats
    }

    /// Stops the worker and waits for the frame in progress to finish. Dropping the worker
    /// stops it without waiting, which is what async code wants.
    pub fn shutdown(mut self) {
        self.slot.close();
        if let Some(t) = self.thread.take() {
            let _ = t.join();
        }
    }
}

impl<M: Send + 'static> Drop for EncoderWorker<M> {
    fn drop(&mut self) {
        // The thread finishes the frame in progress (milliseconds), sees the closed slot and
        // exits on its own; it owns the encoder, so nothing outlives it. Not joining keeps a
        // session's teardown from blocking an async runtime thread.
        self.slot.close();
    }
}

fn encode_job<M>(
    encoder: &mut dyn VideoEncoder,
    feedback: &VideoFeedback,
    stats: &VideoStats,
    job: &EncodeJob<M>,
) -> Result<Option<EncodedFrame>, VideoError> {
    let cfg = *encoder.config();
    if (job.width, job.height) != (cfg.width, cfg.height) {
        return Err(VideoError::Mismatch {
            got_w: job.width,
            got_h: job.height,
            want_w: cfg.width,
            want_h: cfg.height,
        });
    }
    if let Some(bps) = feedback.take_target_bitrate()
        && let Err(e) = encoder.set_bitrate(clamp_bitrate(bps))
    {
        // Not fatal: the frame is still encoded at the bitrate in force.
        stats.bitrate_errors.fetch_add(1, Ordering::Relaxed);
        tracing::warn!(error = %e, bps, "video encoder refused a bitrate change");
    }
    let frame = I420Frame::from_payload(job.width, job.height, job.pts_ms, &job.payload)?;
    let force = feedback.take_keyframe_request();
    match encoder.encode(&frame, force) {
        Ok(out) => Ok(out),
        Err(e) => {
            if force {
                feedback.request_keyframe();
            }
            Err(e)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::super::{Backend, EncoderConfig};
    use super::*;
    use std::sync::mpsc;
    use std::time::Duration;

    #[test]
    fn the_slot_keeps_only_the_newest_item() {
        let slot = FrameSlot::default();
        assert!(!slot.put(1));
        assert!(slot.put(2));
        assert!(slot.put(3));
        assert_eq!(slot.replaced(), 2);
        assert_eq!(slot.try_take(), Some(3));
        assert_eq!(slot.try_take(), None);
        slot.put(4);
        assert!(slot.clear());
        slot.close();
        assert_eq!(slot.take(), None);
        assert!(!slot.put(5));
    }

    #[test]
    fn closing_wakes_a_waiting_taker() {
        let slot: Arc<FrameSlot<u8>> = Arc::default();
        let s = slot.clone();
        let t = std::thread::spawn(move || s.take());
        std::thread::sleep(Duration::from_millis(20));
        slot.close();
        assert_eq!(t.join().unwrap(), None);
    }

    #[test]
    fn keyframes_asked_for_soon_are_rate_limited_but_never_lost() {
        let f = VideoFeedback::new();
        let t0 = Instant::now();
        // None produced yet: granted at once.
        f.request_keyframe_soon();
        assert!(f.take_keyframe_request_at(t0));
        f.note_keyframe_at(t0);
        // A storm of PLIs right after a keyframe is held back, not dropped.
        let soon = t0 + Duration::from_millis(100);
        for _ in 0..10 {
            f.request_keyframe_soon();
        }
        assert!(!f.take_keyframe_request_at(soon));
        assert!(!f.take_keyframe_request_at(t0 + Duration::from_millis(499)));
        assert!(f.take_keyframe_request_at(t0 + KEYFRAME_MIN_INTERVAL));
        assert!(!f.take_keyframe_request_at(t0 + Duration::from_secs(5)));
        // A forced request (a reset) ignores the limit.
        f.note_keyframe_at(t0 + Duration::from_secs(5));
        f.request_keyframe();
        assert!(f.take_keyframe_request_at(t0 + Duration::from_millis(5_001)));
        // A periodic keyframe answers a pending soft request.
        f.request_keyframe_soon();
        f.note_keyframe_at(t0 + Duration::from_secs(9));
        assert!(!f.take_keyframe_request_at(t0 + Duration::from_secs(20)));
    }

    #[test]
    fn feedback_is_latest_wins_and_taken_once() {
        let f = VideoFeedback::new();
        assert!(!f.take_keyframe_request());
        f.request_keyframe();
        f.request_keyframe();
        assert!(f.take_keyframe_request());
        assert!(!f.take_keyframe_request());
        assert_eq!(f.keyframe_requests(), 2);
        f.set_target_bitrate(500_000);
        f.set_target_bitrate(700_000);
        assert_eq!(f.take_target_bitrate(), Some(700_000));
        assert_eq!(f.take_target_bitrate(), None);
    }

    /// A fake encoder that records what it was asked and can be slowed down.
    struct Fake {
        cfg: EncoderConfig,
        delay: Duration,
        calls: Arc<Mutex<Vec<(u64, bool, u32)>>>,
        refuse_bitrate: bool,
    }

    impl VideoEncoder for Fake {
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
            std::thread::sleep(self.delay);
            self.calls
                .lock()
                .unwrap()
                .push((frame.pts_ms, force, self.cfg.bitrate_bps));
            Ok(Some(EncodedFrame {
                data: vec![u8::from(!force)],
                pts_ms: frame.pts_ms,
                keyframe: force,
            }))
        }
        fn set_bitrate(&mut self, bps: u32) -> Result<(), VideoError> {
            if self.refuse_bitrate {
                return Err(VideoError::Encoder("bitrate refused".into()));
            }
            self.cfg.bitrate_bps = bps;
            Ok(())
        }
    }

    /// A sink that forwards frames and stops on failure.
    fn frames(e: WorkerEvent<u64>, tx: &mpsc::Sender<EncodedFrame>) -> bool {
        match e {
            WorkerEvent::Frame(f, _) => tx.send(f).is_ok(),
            WorkerEvent::Failed { .. } => false,
        }
    }

    fn job(pts_ms: u64) -> EncodeJob<u64> {
        EncodeJob {
            width: 4,
            height: 4,
            pts_ms,
            payload: Arc::from(vec![0u8; 48]),
            meta: pts_ms,
        }
    }

    #[test]
    fn a_slow_encoder_drops_waiting_frames_instead_of_queueing_them() {
        let calls = Arc::default();
        let fake = Fake {
            cfg: EncoderConfig::realtime(4, 4, 30),
            delay: Duration::from_millis(30),
            calls: Arc::clone(&calls),
            refuse_bitrate: false,
        };
        let (tx, rx) = mpsc::channel();
        let worker = EncoderWorker::spawn(Box::new(fake), VideoFeedback::new(), move |e| match e {
            WorkerEvent::Frame(f, m) => tx.send((f.pts_ms, m)).is_ok(),
            WorkerEvent::Failed { .. } => false,
        })
        .unwrap();
        for pts in 0..10 {
            worker.submit(job(pts));
            std::thread::sleep(Duration::from_millis(2));
        }
        std::thread::sleep(Duration::from_millis(120));
        worker.shutdown();
        let got: Vec<_> = rx.try_iter().collect();
        // The first frame is taken at once; the rest collapse to the newest.
        assert!(got.len() < 5, "{got:?}");
        assert_eq!(got.first(), Some(&(0, 0)));
        assert_eq!(got.last(), Some(&(9, 9)));
    }

    #[test]
    fn feedback_applies_to_the_next_frame() {
        let calls: Arc<Mutex<Vec<(u64, bool, u32)>>> = Arc::default();
        let fake = Fake {
            cfg: EncoderConfig::realtime(4, 4, 30),
            delay: Duration::ZERO,
            calls: Arc::clone(&calls),
            refuse_bitrate: false,
        };
        let feedback = VideoFeedback::new();
        let (tx, rx) = mpsc::channel();
        let worker =
            EncoderWorker::spawn(Box::new(fake), feedback.clone(), move |e| frames(e, &tx))
                .unwrap();
        worker.submit(job(1));
        let first = rx.recv_timeout(Duration::from_secs(2)).unwrap();
        assert!(!first.keyframe);
        feedback.request_keyframe();
        feedback.set_target_bitrate(1);
        worker.submit(job(2));
        let second = rx.recv_timeout(Duration::from_secs(2)).unwrap();
        assert!(second.keyframe);
        worker.restart();
        worker.submit(job(3));
        assert!(rx.recv_timeout(Duration::from_secs(2)).unwrap().keyframe);
        worker.shutdown();
        let calls = calls.lock().unwrap().clone();
        assert_eq!(calls[1].2, super::super::MIN_BITRATE_BPS);
    }

    #[test]
    fn a_frame_of_the_wrong_size_is_skipped_and_forces_a_keyframe() {
        let fake = Fake {
            cfg: EncoderConfig::realtime(8, 8, 30),
            delay: Duration::ZERO,
            calls: Arc::default(),
            refuse_bitrate: false,
        };
        let feedback = VideoFeedback::new();
        let (tx, rx) = mpsc::channel();
        let worker =
            EncoderWorker::spawn(Box::new(fake), feedback.clone(), move |e| frames(e, &tx))
                .unwrap();
        worker.submit(job(1));
        std::thread::sleep(Duration::from_millis(50));
        assert_eq!(worker.stats().errors.load(Ordering::Relaxed), 1);
        assert!(matches!(
            worker.stats().last_error(),
            Some(VideoError::Mismatch { got_w: 4, .. })
        ));
        assert!(rx.try_recv().is_err());
        assert!(feedback.take_keyframe_request());
    }

    #[test]
    fn a_refused_bitrate_change_still_encodes_the_frame() {
        let fake = Fake {
            cfg: EncoderConfig::realtime(4, 4, 30),
            delay: Duration::ZERO,
            calls: Arc::default(),
            refuse_bitrate: true,
        };
        let feedback = VideoFeedback::new();
        let (tx, rx) = mpsc::channel();
        let worker =
            EncoderWorker::spawn(Box::new(fake), feedback.clone(), move |e| frames(e, &tx))
                .unwrap();
        feedback.set_target_bitrate(900_000);
        worker.submit(job(1));
        assert!(rx.recv_timeout(Duration::from_secs(2)).is_ok());
        assert_eq!(worker.stats().bitrate_errors.load(Ordering::Relaxed), 1);
        assert_eq!(worker.stats().errors.load(Ordering::Relaxed), 0);
        worker.shutdown();
    }

    #[test]
    fn repeated_failures_report_once_and_stop_the_worker() {
        let fake = Fake {
            cfg: EncoderConfig::realtime(8, 8, 30),
            delay: Duration::ZERO,
            calls: Arc::default(),
            refuse_bitrate: false,
        };
        let (tx, rx) = mpsc::channel();
        let worker = EncoderWorker::spawn(Box::new(fake), VideoFeedback::new(), move |e| {
            if let WorkerEvent::Failed { consecutive, .. } = e {
                let _ = tx.send(consecutive);
            }
            true
        })
        .unwrap();
        for pts in 0..u64::from(MAX_CONSECUTIVE_FAILURES) + 5 {
            worker.submit(job(pts));
            // Let each frame be taken so none is replaced in the slot.
            let deadline = Instant::now() + Duration::from_secs(2);
            while worker.slot.lock().item.is_some() && Instant::now() < deadline {
                std::thread::sleep(Duration::from_millis(1));
            }
        }
        assert_eq!(
            rx.recv_timeout(Duration::from_secs(2)).unwrap(),
            MAX_CONSECUTIVE_FAILURES
        );
        let deadline = Instant::now() + Duration::from_secs(2);
        while !worker.is_stopped() && Instant::now() < deadline {
            std::thread::sleep(Duration::from_millis(1));
        }
        assert!(worker.is_stopped());
        assert_eq!(
            worker.stats().errors.load(Ordering::Relaxed),
            u64::from(MAX_CONSECUTIVE_FAILURES)
        );
        assert!(rx.try_recv().is_err(), "reported once");
    }
}
