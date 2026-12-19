//! A runtime-encoded world stream as a VP8 RTP track over localhost WebRTC: a real str0m
//! client peer receives VP8 frames that decode, the first being a keyframe, and a PLI makes the
//! next encoded frame a keyframe.
#![cfg(all(feature = "webrtc", feature = "video"))]

use futures_util::{SinkExt, StreamExt};
use semafore_media::video::vp8::Vp8Decoder;
use semafore_media::video::vp8_is_keyframe;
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

async fn dial(addr: &str) -> (mpsc::Sender<Say>, mpsc::Receiver<Heard>, impl Send) {
    let udp = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let local = udp.local_addr().unwrap();
    let mut rtc = RtcConfig::new()
        .clear_codecs()
        .enable_vp8(true)
        .build(Instant::now());
    rtc.add_local_candidate(Candidate::host(local, "udp").unwrap());
    let mut change = rtc.sdp_api();
    let cid = change.add_channel(CONTROL_CHANNEL.into());
    let mid = change.add_media(MediaKind::Video, Direction::RecvOnly, None, None, None);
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
    assert!(sdp.contains("m=video "), "{sdp}");
    assert!(sdp.contains("VP8/90000"), "{sdp}");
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
    mid: Mid,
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
                    rtc.writer(mid)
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
    let (say, mut rx, _signal) = dial(&addr).await;
    assert!(matches!(heard(&mut rx).await, Heard::Open));
    let hello = json!({"v": "1.0", "type": "runtime.hello", "payload": {"versions": ["1.0"],
        "required": ["text.control", "world.stream"], "optional": []}});
    say.send(Say::Text(hello.to_string())).await.unwrap();
    let welcome = loop {
        if let Heard::Text(t) = heard(&mut rx).await {
            let v: Value = serde_json::from_str(&t).unwrap();
            if v["type"] == "runtime.welcome" {
                break v;
            }
        }
    };
    assert_eq!(welcome["payload"]["world"]["codec"], "vp8", "{welcome}");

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
        // Let a few inter frames go by first.
        for _ in 0..5 {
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
