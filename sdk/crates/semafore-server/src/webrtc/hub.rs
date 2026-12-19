//! The WebRTC hub: one task owns the ICE UDP socket and every peer connection.
//!
//! The platform gives a runtime one UDP port, so every peer shares it; str0m's `accepts`
//! routes each datagram to its peer. The runtime is ICE lite: it answers connectivity checks
//! and never starts its own (it sits behind an egress-isolated forwarder), and it offers only
//! the platform-advertised candidate.
//!
//! str0m is Sans-I/O: every mutation of a peer is followed by draining `poll_output` until it
//! returns a timeout, sending each transmit on the socket and each event to the peer's link.

use std::collections::{HashMap, VecDeque};
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::{Duration, Instant};
use str0m::bwe::{Bitrate, BweKind};
use str0m::change::SdpOffer;
use str0m::channel::ChannelId;
use str0m::format::Codec;
use str0m::media::{Frequency, MediaKind, MediaTime, Mid};
use str0m::net::{Protocol, Receive};
use str0m::{Candidate, Event, IceConnectionState, Input, Output, Rtc, RtcConfig};
use tokio::net::UdpSocket;
use tokio::sync::{mpsc, oneshot};

/// Label of the data channel that carries runtime protocol frames.
pub const CONTROL_CHANNEL: &str = "control";
/// Events queued per peer before the link is considered stuck.
const PEER_EVENTS: usize = 1024;
/// Bytes queued for a data channel before the peer is considered stuck.
const MAX_PENDING_BYTES: usize = 8 << 20;
/// Audio sent ahead of real time, absorbing scheduling jitter.
const AUDIO_LEAD: Duration = Duration::from_millis(60);
/// How long a closing peer may take to flush what it was sent.
const CLOSE_FLUSH: Duration = Duration::from_secs(2);
/// Longest wait between hub ticks.
const MAX_TICK: Duration = Duration::from_millis(100);
/// Video sent ahead of its presentation time (frames come from the model in real time).
const VIDEO_LEAD: Duration = Duration::from_millis(10);
/// A video frame later than this re-anchors the pts clock instead of bursting to catch up.
const VIDEO_LATE: Duration = Duration::from_millis(200);
/// Bandwidth estimate a new video peer starts from.
const VIDEO_INITIAL_BITRATE_KBPS: u64 = 1_500;
/// Lowest and highest bitrates the estimator works between for a video peer.
const VIDEO_MIN_BITRATE_KBPS: u64 = 300;
const VIDEO_DESIRED_BITRATE_KBPS: u64 = 4_000;
/// Share of the egress estimate given to the video encoder (the rest covers audio, RTP and
/// FEC overhead and estimate error).
const VIDEO_BITRATE_SHARE: f64 = 0.85;
/// The 90 kHz RTP clock of video, per millisecond.
const VIDEO_RTP_PER_MS: u64 = 90;
/// Frame interval assumed until two frames have been seen (30 fps).
const VIDEO_DEFAULT_INTERVAL_MS: u64 = 33;
/// A forward pts step larger than this is a discontinuity, not a frame interval.
const VIDEO_MAX_STEP_MS: u64 = 1_000;

/// What a peer's link hears from the hub. The receiver ends when the peer is gone.
#[derive(Debug)]
pub(crate) enum PeerEvent {
    Text(String),
    Binary(Vec<u8>),
    /// One Opus packet of microphone audio and its RTP sequence number (extended to 64 bits).
    Audio {
        seq: u64,
        payload: Vec<u8>,
    },
    /// The viewer asked for a keyframe (PLI or FIR), or a queued frame was replaced.
    KeyframeRequest,
    /// The egress bandwidth estimate, already scaled to the video encoder's share (bit/s).
    VideoBitrate(u32),
}

/// A peer the hub accepted.
pub(crate) struct Opened {
    pub peer: u64,
    pub answer: String,
    /// The offer had an audio section: microphone audio arrives as RTP and output audio is
    /// sent as RTP.
    pub rtp_audio: bool,
    /// The offer had a video section: a runtime-encoded world stream is sent as VP8 RTP.
    pub rtp_video: bool,
    pub events: mpsc::Receiver<PeerEvent>,
}

pub(crate) enum Command {
    Open {
        offer: String,
        reply: oneshot::Sender<Result<Opened, String>>,
    },
    /// A data channel message on the control channel.
    Data {
        peer: u64,
        binary: bool,
        data: Vec<u8>,
    },
    /// One Opus packet of output audio for `generation`.
    Audio {
        peer: u64,
        generation: u64,
        opus: Vec<u8>,
    },
    /// One encoded VP8 frame of the world stream, presented at `pts_ms` (model time).
    Video {
        peer: u64,
        pts_ms: u64,
        vp8: Vec<u8>,
    },
    /// Drops queued output audio of `generation` and older (the output was invalidated).
    Flush { peer: u64, generation: u64 },
    /// Sends what is queued, then disconnects.
    Close { peer: u64 },
}

struct QueuedAudio {
    generation: u64,
    samples: u64,
    opus: Vec<u8>,
}

/// The one video frame waiting for its presentation time.
struct QueuedVideo {
    due: Instant,
    rtp_time: u64,
    vp8: Vec<u8>,
}

/// Maps model pts to wall-clock due times and a continuous 90 kHz RTP clock.
struct VideoClock {
    /// Wall clock and pts of the anchor frame.
    anchor: Option<(Instant, u64)>,
    /// RTP time of pts 0 in the current pts epoch (episodes restart pts at 0). RTP time wraps.
    rtp_base: u64,
    last: Option<(u64, u64)>,
    /// The frame interval seen most recently, ms (the step used across a discontinuity).
    interval_ms: u64,
}

impl Default for VideoClock {
    fn default() -> Self {
        Self {
            anchor: None,
            rtp_base: 0,
            last: None,
            interval_ms: VIDEO_DEFAULT_INTERVAL_MS,
        }
    }
}

impl VideoClock {
    /// Due time and RTP time of a frame at `pts_ms` arriving at `now`. Model pts are not
    /// trusted: a step back (a new episode) or forward by more than [`VIDEO_MAX_STEP_MS`]
    /// starts a new epoch one frame interval on, so the RTP clock stays continuous, the frame
    /// plays now instead of being held or frozen, and no arithmetic can overflow.
    fn place(&mut self, pts_ms: u64, now: Instant) -> (Instant, u64) {
        if let Some((last_pts, last_rtp)) = self.last {
            let step = pts_ms.wrapping_sub(last_pts);
            if pts_ms <= last_pts || step > VIDEO_MAX_STEP_MS {
                self.rtp_base = last_rtp
                    .wrapping_add(self.interval_ms * VIDEO_RTP_PER_MS)
                    .wrapping_sub(pts_ms.wrapping_mul(VIDEO_RTP_PER_MS));
                self.anchor = None;
            } else {
                self.interval_ms = step;
            }
        }
        let due = match self.anchor {
            Some((at, pts)) => {
                match at.checked_add(Duration::from_millis(pts_ms.saturating_sub(pts))) {
                    Some(due) if now.saturating_duration_since(due) <= VIDEO_LATE => due,
                    // Late (the model or encoder stalled): play now rather than burst to catch up.
                    _ => {
                        self.anchor = Some((now, pts_ms));
                        now
                    }
                }
            }
            None => {
                self.anchor = Some((now, pts_ms));
                now
            }
        };
        let rtp = self
            .rtp_base
            .wrapping_add(pts_ms.wrapping_mul(VIDEO_RTP_PER_MS));
        self.last = Some((pts_ms, rtp));
        (due, rtp)
    }
}

struct Peer {
    rtc: Rtc,
    events: mpsc::Sender<PeerEvent>,
    control: Option<ChannelId>,
    pending: VecDeque<(bool, Vec<u8>)>,
    pending_bytes: usize,
    audio_mid: Option<Mid>,
    audio: VecDeque<QueuedAudio>,
    /// When the next output packet is due on the wire.
    audio_due: Option<Instant>,
    /// RTP time of the next output packet, 48 kHz.
    rtp_time: u64,
    video_mid: Option<Mid>,
    video: Option<QueuedVideo>,
    video_clock: VideoClock,
    closing: Option<Instant>,
    timeout: Instant,
}

/// Runs the hub until every command sender is dropped.
pub(crate) async fn run(
    socket: UdpSocket,
    advertised: SocketAddr,
    mut commands: mpsc::Receiver<Command>,
) {
    let local = socket.local_addr().unwrap_or(advertised);
    let mut peers: HashMap<u64, Peer> = HashMap::new();
    let mut next_id = 0u64;
    let mut buf = vec![0u8; 2000];
    loop {
        let now = Instant::now();
        let wake = peers
            .values()
            .map(Peer::next_wake)
            .min()
            .unwrap_or(now + MAX_TICK)
            .min(now + MAX_TICK);
        tokio::select! {
            got = socket.recv_from(&mut buf) => {
                let Ok((n, source)) = got else { continue };
                let now = Instant::now();
                let Ok(contents) = buf[..n].try_into() else { continue };
                let input = Input::Receive(now, Receive {
                    proto: Protocol::Udp,
                    source,
                    destination: local,
                    contents,
                });
                if let Some((_, peer)) = peers.iter_mut().find(|(_, p)| p.rtc.accepts(&input)) {
                    if let Err(e) = peer.rtc.handle_input(input) {
                        tracing::info!(error = %e, "webrtc peer input failed");
                        peer.rtc.disconnect();
                    }
                    peer.drain(&socket);
                }
            }
            cmd = commands.recv() => {
                let Some(cmd) = cmd else { return };
                apply(cmd, &mut peers, &mut next_id, advertised, &socket);
            }
            () = tokio::time::sleep_until(wake.into()) => {}
        }
        let now = Instant::now();
        for peer in peers.values_mut() {
            peer.tick(now, &socket);
        }
        peers.retain(|id, p| {
            let alive = p.rtc.is_alive();
            if !alive {
                tracing::info!(peer = id, "webrtc peer gone");
            }
            alive
        });
    }
}

fn apply(
    cmd: Command,
    peers: &mut HashMap<u64, Peer>,
    next_id: &mut u64,
    advertised: SocketAddr,
    socket: &UdpSocket,
) {
    match cmd {
        Command::Open { offer, reply } => {
            *next_id += 1;
            let opened = open(*next_id, &offer, advertised).map(|(mut peer, opened)| {
                peer.drain(socket);
                peers.insert(*next_id, peer);
                opened
            });
            let _ = reply.send(opened);
        }
        Command::Data { peer, binary, data } => {
            if let Some(p) = peers.get_mut(&peer) {
                p.pending_bytes += data.len();
                p.pending.push_back((binary, data));
                if p.pending_bytes > MAX_PENDING_BYTES {
                    tracing::info!(peer, "webrtc control channel stuck; disconnecting");
                    p.rtc.disconnect();
                    return;
                }
                p.flush();
                p.drain(socket);
            }
        }
        Command::Audio {
            peer,
            generation,
            opus,
        } => {
            if let Some(p) = peers.get_mut(&peer)
                && let Some(samples) = opus_samples_48k(&opus)
            {
                p.audio.push_back(QueuedAudio {
                    generation,
                    samples: u64::from(samples),
                    opus,
                });
            }
        }
        Command::Video { peer, pts_ms, vp8 } => {
            if let Some(p) = peers.get_mut(&peer) {
                p.queue_video(pts_ms, vp8, Instant::now());
                p.write_due_video(Instant::now());
                p.drain(socket);
            }
        }
        Command::Flush { peer, generation } => {
            if let Some(p) = peers.get_mut(&peer) {
                p.audio.retain(|a| a.generation > generation);
            }
        }
        Command::Close { peer } => {
            if let Some(p) = peers.get_mut(&peer) {
                p.closing.get_or_insert(Instant::now() + CLOSE_FLUSH);
            }
        }
    }
}

/// Builds an ICE-lite peer for `offer` that advertises only `advertised`.
fn open(id: u64, offer: &str, advertised: SocketAddr) -> Result<(Peer, Opened), String> {
    let offer = SdpOffer::from_sdp_string(offer).map_err(|e| format!("invalid offer: {e}"))?;
    let now = Instant::now();
    let wants_video = cfg!(feature = "video") && offer.to_sdp_string().contains("m=video ");
    let mut config = RtcConfig::new()
        .set_ice_lite(true)
        .clear_codecs()
        .enable_opus(true, false);
    if wants_video {
        // VP8 only at preview (ADR-154); the bandwidth estimate drives the encoder bitrate.
        config = config
            .enable_vp8(true)
            .enable_bwe(Some(Bitrate::kbps(VIDEO_INITIAL_BITRATE_KBPS)));
    }
    let mut rtc = config.build(now);
    if wants_video {
        rtc.bwe().set_bitrate(
            Bitrate::kbps(VIDEO_MIN_BITRATE_KBPS),
            Bitrate::kbps(VIDEO_DESIRED_BITRATE_KBPS),
        );
    }
    let candidate =
        Candidate::host(advertised, "udp").map_err(|e| format!("advertised address: {e}"))?;
    rtc.add_local_candidate(candidate);
    let answer = rtc
        .sdp_api()
        .accept_offer(offer)
        .map_err(|e| format!("offer refused: {e}"))?;
    let answer = answer.to_sdp_string();
    let rtp_audio = answer.contains("m=audio ");
    let rtp_video = wants_video && answer.contains("m=video ") && answer.contains("VP8/90000");
    let (events, rx) = mpsc::channel(PEER_EVENTS);
    let peer = Peer {
        rtc,
        events,
        control: None,
        pending: VecDeque::new(),
        pending_bytes: 0,
        audio_mid: None,
        audio: VecDeque::new(),
        audio_due: None,
        rtp_time: 0,
        video_mid: None,
        video: None,
        video_clock: VideoClock::default(),
        closing: None,
        timeout: now,
    };
    Ok((
        peer,
        Opened {
            peer: id,
            answer,
            rtp_audio,
            rtp_video,
            events: rx,
        },
    ))
}

impl Peer {
    fn next_wake(&self) -> Instant {
        let audio = match (self.audio.is_empty(), self.audio_due) {
            (false, Some(due)) => due.checked_sub(AUDIO_LEAD).unwrap_or(due),
            (false, None) => Instant::now(),
            (true, _) => self.timeout,
        };
        let video = self.video.as_ref().map_or(self.timeout, |v| {
            v.due.checked_sub(VIDEO_LEAD).unwrap_or(v.due)
        });
        self.timeout.min(audio).min(video)
    }

    /// Holds a frame until its presentation time. A frame still waiting is replaced, so the
    /// viewer is missing a reference: ask the encoder for a keyframe.
    fn queue_video(&mut self, pts_ms: u64, vp8: Vec<u8>, now: Instant) {
        if self.video_mid.is_none() {
            return;
        }
        let (due, rtp_time) = self.video_clock.place(pts_ms, now);
        let replaced = self
            .video
            .replace(QueuedVideo { due, rtp_time, vp8 })
            .is_some();
        if replaced {
            let _ = self.events.try_send(PeerEvent::KeyframeRequest);
        }
    }

    /// Writes the waiting video frame if it is due. Returns whether one was written.
    fn write_due_video(&mut self, now: Instant) -> bool {
        let (Some(mid), Some(next)) = (self.video_mid, self.video.as_ref()) else {
            return false;
        };
        if next.due > now + VIDEO_LEAD {
            return false;
        }
        let Some(frame) = self.video.take() else {
            return false;
        };
        let Some(writer) = self.rtc.writer(mid) else {
            return false;
        };
        let Some(pt) = writer
            .payload_params()
            .find(|p| p.spec().codec == Codec::Vp8)
            .map(|p| p.pt())
        else {
            return false;
        };
        let time = MediaTime::new(frame.rtp_time, Frequency::NINETY_KHZ);
        // str0m packetizes VP8 (RFC 7741) and paces packets when BWE is on.
        if let Err(e) = writer.write(pt, frame.due.max(now), time, Arc::<[u8]>::from(frame.vp8)) {
            tracing::debug!(error = %e, "webrtc video write failed");
        }
        true
    }

    /// Advances time: str0m's timers, paced audio and a pending close.
    fn tick(&mut self, now: Instant, socket: &UdpSocket) {
        if !self.rtc.is_alive() {
            return;
        }
        if now >= self.timeout {
            if let Err(e) = self.rtc.handle_input(Input::Timeout(now)) {
                tracing::info!(error = %e, "webrtc peer timer failed");
                self.rtc.disconnect();
                return;
            }
            self.drain(socket);
        }
        while self.write_due_audio(now) {
            self.drain(socket);
        }
        if self.write_due_video(now) {
            self.drain(socket);
        }
        if let Some(deadline) = self.closing {
            let flushed = self.pending.is_empty()
                && self
                    .control
                    .and_then(|id| self.rtc.channel(id))
                    .is_none_or(|mut c| c.buffered_amount() == 0);
            if flushed || now >= deadline {
                self.rtc.disconnect();
            }
        }
    }

    /// Writes the next output packet if it is due. Returns whether one was written.
    fn write_due_audio(&mut self, now: Instant) -> bool {
        let Some(mid) = self.audio_mid else {
            self.audio.clear();
            return false;
        };
        let Some(next) = self.audio.front() else {
            return false;
        };
        let due = match self.audio_due {
            // After a pause, the stream restarts now; RTP time skips the silence.
            Some(due) if due + AUDIO_LEAD >= now => due,
            Some(due) => {
                let idle = now.saturating_duration_since(due);
                self.rtp_time += u64::try_from(idle.as_micros() * 48 / 1000).unwrap_or(0);
                now
            }
            None => now,
        };
        if due > now + AUDIO_LEAD {
            return false;
        }
        let samples = next.samples;
        let Some(item) = self.audio.pop_front() else {
            return false;
        };
        let Some(writer) = self.rtc.writer(mid) else {
            return false;
        };
        let Some(pt) = writer
            .payload_params()
            .find(|p| p.spec().codec == Codec::Opus)
            .map(|p| p.pt())
        else {
            return false;
        };
        let time = MediaTime::new(self.rtp_time, Frequency::FORTY_EIGHT_KHZ);
        if let Err(e) = writer.write(pt, due, time, Arc::<[u8]>::from(item.opus)) {
            tracing::debug!(error = %e, "webrtc audio write failed");
        }
        self.rtp_time += samples;
        self.audio_due = Some(due + Duration::from_micros(samples * 1000 / 48));
        true
    }

    /// Moves queued control messages into the data channel while it has room.
    fn flush(&mut self) {
        let Some(id) = self.control else { return };
        while let Some((binary, data)) = self.pending.front() {
            let Some(mut channel) = self.rtc.channel(id) else {
                return;
            };
            match channel.write(*binary, data) {
                Ok(true) => {
                    self.pending_bytes -= data.len();
                    self.pending.pop_front();
                }
                Ok(false) => return,
                Err(e) => {
                    tracing::info!(error = %e, "webrtc channel write failed");
                    self.rtc.disconnect();
                    return;
                }
            }
        }
    }

    /// Drains str0m's output until its next timeout.
    fn drain(&mut self, socket: &UdpSocket) {
        while self.rtc.is_alive() {
            match self.rtc.poll_output() {
                Ok(Output::Timeout(t)) => {
                    self.timeout = t;
                    return;
                }
                Ok(Output::Transmit(t)) => {
                    // UDP is lossy anyway: a full socket buffer drops the datagram.
                    let _ = socket.try_send_to(&t.contents, t.destination);
                }
                Ok(Output::Event(e)) => self.on_event(e),
                Err(e) => {
                    tracing::info!(error = %e, "webrtc peer failed");
                    self.rtc.disconnect();
                }
            }
        }
    }

    fn on_event(&mut self, event: Event) {
        match event {
            Event::ChannelOpen(id, label) if label == CONTROL_CHANNEL => {
                self.control = Some(id);
                self.flush();
            }
            Event::ChannelBufferedAmountLow(_) => self.flush(),
            Event::ChannelData(d) if Some(d.id) == self.control => {
                let event = if d.binary {
                    PeerEvent::Binary(d.data)
                } else {
                    match String::from_utf8(d.data) {
                        Ok(text) => PeerEvent::Text(text),
                        Err(_) => PeerEvent::Binary(Vec::new()),
                    }
                };
                // Control frames are reliable: a link that cannot keep up ends the peer.
                if self.events.try_send(event).is_err() {
                    self.rtc.disconnect();
                }
            }
            Event::MediaAdded(m) if m.kind == MediaKind::Audio => self.audio_mid = Some(m.mid),
            Event::MediaAdded(m) if m.kind == MediaKind::Video => self.video_mid = Some(m.mid),
            Event::KeyframeRequest(r) if Some(r.mid) == self.video_mid => {
                // Keyframe requests are latest-wins: a full queue already holds one.
                let _ = self.events.try_send(PeerEvent::KeyframeRequest);
            }
            Event::EgressBitrateEstimate(
                BweKind::Twcc { estimate, .. } | BweKind::Remb { estimate, .. },
            ) if self.video_mid.is_some() => {
                let bps = (estimate.as_f64() * VIDEO_BITRATE_SHARE) as u64;
                let bps = u32::try_from(bps).unwrap_or(u32::MAX);
                let _ = self.events.try_send(PeerEvent::VideoBitrate(bps));
            }
            Event::MediaData(m) if m.params.spec().codec == Codec::Opus => {
                // Audio is lossy: a full queue drops the packet and the track reports a gap.
                let _ = self.events.try_send(PeerEvent::Audio {
                    seq: **m.seq_range.end(),
                    payload: m.data.to_vec(),
                });
            }
            Event::IceConnectionStateChange(IceConnectionState::Disconnected) => {
                self.rtc.disconnect();
            }
            _ => {}
        }
    }
}

/// Samples at 48 kHz in an Opus packet, from its TOC byte (RFC 6716 §3.1).
pub(crate) fn opus_samples_48k(packet: &[u8]) -> Option<u32> {
    let toc = *packet.first()?;
    let config = toc >> 3;
    let per_frame = match config {
        0..=11 => [480, 960, 1920, 2880][usize::from(config % 4)],
        12..=15 => [480, 960][usize::from(config % 2)],
        _ => [120, 240, 480, 960][usize::from(config % 4)],
    };
    let frames = match toc & 3 {
        0 => 1,
        1 | 2 => 2,
        _ => u32::from(*packet.get(1)? & 0x3f),
    };
    (frames > 0).then_some(per_frame * frames)
}

#[cfg(test)]
mod tests {
    use super::{Duration, Instant, VIDEO_RTP_PER_MS, VideoClock, opus_samples_48k};

    #[test]
    fn the_video_clock_paces_by_pts_and_survives_resets_and_absurd_pts() {
        let t0 = Instant::now();
        let mut c = VideoClock::default();
        let (d0, r0) = c.place(0, t0);
        assert_eq!(d0, t0);
        // Frames arriving early are due at their pts.
        let (d1, r1) = c.place(40, t0);
        assert_eq!(d1, t0 + Duration::from_millis(40));
        assert_eq!(r1 - r0, 40 * VIDEO_RTP_PER_MS);
        // A reset to pts 0 continues RTP one *observed* interval (40 ms) on, playing now.
        let now = t0 + Duration::from_millis(50);
        let (d2, r2) = c.place(0, now);
        assert_eq!(d2, now);
        assert_eq!(r2 - r1, 40 * VIDEO_RTP_PER_MS);
        // A forward jump far past a frame interval re-anchors instead of freezing the video.
        let now = t0 + Duration::from_millis(90);
        let (d3, r3) = c.place(3_600_000, now);
        assert_eq!(d3, now);
        assert_eq!(r3.wrapping_sub(r2), 40 * VIDEO_RTP_PER_MS);
        // Absurd pts never panic.
        let (d4, _) = c.place(u64::MAX, now);
        assert_eq!(d4, now);
        let (d5, _) = c.place(u64::MAX - 1, now);
        assert_eq!(d5, now);
        let (d6, _) = c.place(u64::MAX, now);
        assert!(d6 >= now);
        // A frame arriving long after its pts re-anchors to now.
        let mut c = VideoClock::default();
        c.place(0, t0);
        let late = t0 + Duration::from_secs(5);
        assert_eq!(c.place(33, late).0, late);
    }

    #[test]
    fn opus_packet_durations_follow_the_toc_byte() {
        // config 1 (SILK 20 ms), one frame.
        assert_eq!(opus_samples_48k(&[1 << 3]), Some(960));
        // config 15 (hybrid 20 ms), two frames.
        assert_eq!(opus_samples_48k(&[(15 << 3) | 1]), Some(1920));
        // config 31 (CELT 20 ms), code 3 with three frames.
        assert_eq!(opus_samples_48k(&[(31 << 3) | 3, 3]), Some(2880));
        // config 16 (CELT 2.5 ms).
        assert_eq!(opus_samples_48k(&[16 << 3]), Some(120));
        // config 3 (SILK 60 ms).
        assert_eq!(opus_samples_48k(&[3 << 3]), Some(2880));
        assert_eq!(opus_samples_48k(&[]), None);
        assert_eq!(opus_samples_48k(&[3]), None);
        assert_eq!(opus_samples_48k(&[3, 0]), None);
    }
}
