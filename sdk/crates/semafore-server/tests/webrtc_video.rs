//! A runtime-encoded world stream as a VP8 RTP track over localhost WebRTC: a real str0m
//! client peer receives VP8 frames that decode, the first being a keyframe, and a PLI makes the
//! next encoded frame a keyframe (rate-limited to one per `KEYFRAME_MIN_INTERVAL`). A peer
//! without a video section gets the encoded world frames on the data channel instead.
#![cfg(all(feature = "webrtc", feature = "video"))]

use futures_util::{SinkExt, StreamExt};
use semafore_core::protocol::binary;
use semafore_media::video::vp8::Vp8Decoder;
use semafore_media::video::{KEYFRAME_MIN_INTERVAL, vp8_is_keyframe};
use semafore_models::FakeModel;
use semafore_models::world::FakeWorld;
use semafore_server::webrtc::{CONTROL_CHANNEL, SIGNAL_PATH, WebRtc, WebRtcConfig};
use semafore_server::*;
use serde_json::{Value, json};
use std::sync::Arc;
use std::time::{Duration, Instant};
use str0m::change::SdpAnswer;
use str0m::format::Codec;
use str0m::media::{Direction, KeyframeRequestKind, MediaKind, Mid};
use str0m::net::{Protocol, Receive};
use str0m::{Candidate, Event, Input, Output, Rtc, RtcConfig};
use tokio::net::UdpSocket;
use tokio::sync::mpsc;
use tokio_tungstenite::tungstenite;

#[derive(Debug)]
enum Heard {
    Open,
    Text(String),
    Binary(Vec<u8>),
    Video { data: Vec<u8>, at: Instant },
}

enum Say {
    Text(String),
    Pli,
}

async fn start() -> String {
    let webrtc = WebRtc::bind(WebRtcConfig {
        bind: "127.0.0.1:0".parse().unwrap(),
        advertised: "127.0.0.1:0".parse().unwrap(),
    })
    .await
    .unwrap();
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let runtime = Runtime::new(Arc::new(FakeModel::echo(0)), Arc::new(NoHooks))
        .with_world(Arc::new(FakeWorld::video(30, 320, 240)))
        .with_webrtc(webrtc);
    tokio::spawn(serve(
        listener,
        Arc::new(runtime),
        tokio_util::sync::CancellationToken::new(),
    ));
    addr.to_string()
}

async fn dial(
    addr: &str,
    with_video: bool,
) -> (mpsc::Sender<Say>, mpsc::Receiver<Heard>, impl Send) {
    let udp = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let local = udp.local_addr().unwrap();
    let mut rtc = RtcConfig::new()
        .clear_codecs()
        .enable_vp8(true)
        .build(Instant::now());
    rtc.add_local_candidate(Candidate::host(local, "udp").unwrap());
    let mut change = rtc.sdp_api();
    let cid = change.add_channel(CONTROL_CHANNEL.into());
    let mid = with_video
        .then(|| change.add_media(MediaKind::Video, Direction::RecvOnly, None, None, None));
    let (offer, pending) = change.apply().unwrap();
    let mut signal = tokio_tungstenite::connect_async(format!("ws://{addr}{SIGNAL_PATH}"))
        .await
        .unwrap()
        .0;
    let msg = json!({"type": "offer", "sdp": offer.to_sdp_string()});
    signal
        .send(tungstenite::Message::Text(msg.to_string().into()))
        .await
        .unwrap();
    let answer = loop {
        if let tungstenite::Message::Text(t) = signal.next().await.unwrap().unwrap() {
            break serde_json::from_str::<Value>(t.as_str()).unwrap();
        }
    };
    let sdp = answer["sdp"].as_str().expect("an answer");
    assert_eq!(sdp.contains("m=video "), with_video, "{sdp}");
    if with_video {
        assert!(sdp.contains("VP8/90000"), "{sdp}");
    }
    rtc.sdp_api()
        .accept_answer(pending, SdpAnswer::from_sdp_string(sdp).unwrap())
        .unwrap();
    let (say, say_rx) = mpsc::channel(64);
    let (heard_tx, heard) = mpsc::channel(4096);
    tokio::spawn(drive(rtc, udp, cid, mid, say_rx, heard_tx));
    // Keep the signaling socket open: the attachment lasts as long as it does.
    (say, heard, signal)
}

async fn drive(
    mut rtc: Rtc,
    udp: UdpSocket,
    cid: str0m::channel::ChannelId,
    mid: Option<Mid>,
    mut say: mpsc::Receiver<Say>,
    heard: mpsc::Sender<Heard>,
) {
    let local = udp.local_addr().unwrap();
    let mut buf = vec![0u8; 2000];
    let mut open = false;
    loop {
        let timeout = loop {
            match rtc.poll_output() {
                Ok(Output::Timeout(t)) => break t,
                Ok(Output::Transmit(t)) => {
                    let _ = udp.send_to(&t.contents, t.destination).await;
                }
                Ok(Output::Event(e)) => {
                    let h = match e {
                        Event::ChannelOpen(id, _) if id == cid => {
                            open = true;
                            Some(Heard::Open)
                        }
                        Event::ChannelData(d) if d.binary => Some(Heard::Binary(d.data)),
                        Event::ChannelData(d) => {
                            Some(Heard::Text(String::from_utf8(d.data).unwrap()))
                        }
                        Event::MediaData(m) => {
                            assert_eq!(m.params.spec().codec, Codec::Vp8);
                            Some(Heard::Video {
                                data: m.data.to_vec(),
                                at: Instant::now(),
                            })
                        }
                        _ => None,
                    };
                    if let Some(h) = h
                        && heard.send(h).await.is_err()
                    {
                        return;
                    }
                }
                Err(_) => return,
            }
        };
        if !rtc.is_alive() {
            return;
        }
        let wait = timeout.saturating_duration_since(Instant::now());
        tokio::select! {
            got = udp.recv_from(&mut buf) => {
                let Ok((n, source)) = got else { return };
                let input = Input::Receive(Instant::now(), Receive {
                    proto: Protocol::Udp,
                    source,
                    destination: local,
                    contents: buf[..n].try_into().unwrap(),
                });
                if rtc.handle_input(input).is_err() {
                    return;
                }
            }
            s = say.recv(), if open => match s {
                Some(Say::Text(t)) => {
                    assert!(rtc.channel(cid).unwrap().write(false, t.as_bytes()).unwrap());
                }
                Some(Say::Pli) => {
                    rtc.writer(mid.expect("a video section"))
                        .unwrap()
                        .request_keyframe(None, KeyframeRequestKind::Pli)
                        .unwrap();
                }
                None => {
                    rtc.disconnect();
                    return;
                }
            },
            () = tokio::time::sleep(wait) => {
                if rtc.handle_input(Input::Timeout(Instant::now())).is_err() {
                    return;
                }
            }
        }
    }
}

/// Sends `runtime.hello` and checks the welcome's world codec.
async fn hello(say: &mpsc::Sender<Say>, rx: &mut mpsc::Receiver<Heard>) {
    assert!(matches!(heard(rx).await, Heard::Open));
    let hello = json!({"v": "1.0", "type": "runtime.hello", "payload": {"versions": ["1.0"],
        "required": ["text.control", "world.stream"], "optional": []}});
    say.send(Say::Text(hello.to_string())).await.unwrap();
    let welcome = loop {
        if let Heard::Text(t) = heard(rx).await {
            let v: Value = serde_json::from_str(&t).unwrap();
            if v["type"] == "runtime.welcome" {
                break v;
            }
        }
    };
    assert_eq!(welcome["payload"]["world"]["codec"], "vp8", "{welcome}");
}

async fn heard(rx: &mut mpsc::Receiver<Heard>) -> Heard {
    tokio::time::timeout(Duration::from_secs(10), rx.recv())
        .await
        .expect("timed out")
        .expect("peer ended")
}

/// The next video frame, checking that no world frame arrives on the data channel.
async fn video(rx: &mut mpsc::Receiver<Heard>) -> (Vec<u8>, Instant) {
    loop {
        match heard(rx).await {
            Heard::Video { data, at } => return (data, at),
            Heard::Binary(b) => panic!("world frames must go as RTP ({} bytes)", b.len()),
            _ => {}
        }
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_world_stream_is_a_vp8_track_and_a_pli_brings_a_keyframe() {
    let addr = start().await;
    let (say, mut rx, _signal) = dial(&addr, true).await;
    hello(&say, &mut rx).await;

    // The track starts at a keyframe and every frame decodes; frames arrive about 33 ms apart.
    let mut decoder = Vp8Decoder::new().unwrap();
    let (first, t0) = video(&mut rx).await;
    assert!(vp8_is_keyframe(&first), "the track starts at a keyframe");
    let back = decoder.decode(&first).unwrap().expect("decoded");
    assert_eq!((back.width(), back.height()), (320, 240));
    let mut last = t0;
    for _ in 0..29 {
        let (data, at) = video(&mut rx).await;
        assert!(decoder.decode(&data).unwrap().is_some());
        last = at;
    }
    let span = last - t0;
    assert!(
        span > Duration::from_millis(700) && span < Duration::from_millis(1500),
        "30 frames over {span:?}, not paced at 30 fps"
    );

    // A PLI: the next frame the encoder makes is a keyframe. One frame may already be in
    // flight (encoded or on the wire before the request arrived).
    for round in 0..3 {
        // Let the keyframe rate limit's interval pass since the last keyframe.
        let frames = KEYFRAME_MIN_INTERVAL.as_millis() / 33 + 3;
        for _ in 0..frames {
            let (data, _) = video(&mut rx).await;
            assert!(decoder.decode(&data).unwrap().is_some());
        }
        let asked = Instant::now();
        say.send(Say::Pli).await.unwrap();
        let mut before = 0;
        let latency = loop {
            let (data, at) = video(&mut rx).await;
            assert!(decoder.decode(&data).unwrap().is_some());
            if vp8_is_keyframe(&data) {
                break at - asked;
            }
            before += 1;
        };
        eprintln!("PLI round {round}: keyframe after {before} inter frame(s), {latency:?}");
        assert!(
            before <= 1,
            "round {round}: {before} inter frames before the keyframe"
        );
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_pli_storm_brings_at_most_one_keyframe_per_interval() {
    let addr = start().await;
    let (say, mut rx, _signal) = dial(&addr, true).await;
    hello(&say, &mut rx).await;
    let mut decoder = Vp8Decoder::new().unwrap();
    let mut keyframes = Vec::new();
    let started = Instant::now();
    // About 2 s of PLIs on every frame.
    while started.elapsed() < Duration::from_secs(2) {
        let (data, at) = video(&mut rx).await;
        assert!(decoder.decode(&data).unwrap().is_some());
        if vp8_is_keyframe(&data) {
            keyframes.push(at);
        }
        say.send(Say::Pli).await.unwrap();
    }
    let gaps: Vec<_> = keyframes.windows(2).map(|w| w[1] - w[0]).collect();
    eprintln!(
        "keyframes under a PLI storm: {} over 2 s, gaps {gaps:?}",
        keyframes.len()
    );
    assert!(keyframes.len() >= 3, "PLIs are still answered: {gaps:?}");
    // Frame arrival jitters a little around the encoder's interval.
    let floor = KEYFRAME_MIN_INTERVAL - Duration::from_millis(40);
    assert!(
        gaps.iter().all(|g| *g >= floor),
        "keyframes too close: {gaps:?}"
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_peer_without_a_video_section_gets_vp8_world_frames_on_the_data_channel() {
    let addr = start().await;
    let (say, mut rx, _signal) = dial(&addr, false).await;
    hello(&say, &mut rx).await;
    let mut decoder = Vp8Decoder::new().unwrap();
    let mut got = 0;
    while got < 10 {
        match heard(&mut rx).await {
            Heard::Binary(b) => {
                let f = binary::decode_world(&b).expect("a world frame");
                assert_eq!(f.episode, 1);
                if got == 0 {
                    assert!(vp8_is_keyframe(f.payload), "starts at a keyframe");
                }
                let back = decoder.decode(f.payload).unwrap().expect("decoded");
                assert_eq!((back.width(), back.height()), (320, 240));
                got += 1;
            }
            Heard::Video { .. } => panic!("no video section was offered"),
            _ => {}
        }
    }
}
