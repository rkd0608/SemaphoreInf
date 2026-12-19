//! Runtime-encoded world streams (`FrameCodec::Vp8`, feature `video`) over WebSocket: VP8 frames
//! that decode in order, a keyframe first and at every reset, and frame identity preserved.
#![cfg(feature = "video")]

use futures_util::{SinkExt, StreamExt};
use semafore_core::protocol::binary;
use semafore_media::video::vp8::Vp8Decoder;
use semafore_media::video::vp8_is_keyframe;
use semafore_models::FakeModel;
use semafore_models::world::{FakeWorld, WorldModel};
use semafore_server::*;
use serde_json::{Value, json};
use std::sync::Arc;
use std::time::Duration;
use tokio_tungstenite::tungstenite;
use tokio_util::sync::CancellationToken;

type Ws =
    tokio_tungstenite::WebSocketStream<tokio_tungstenite::MaybeTlsStream<tokio::net::TcpStream>>;

const W: u32 = 320;
const H: u32 = 240;

enum Msg {
    Json(Value),
    Frame {
        episode: u64,
        seq: u64,
        keyframe: bool,
        data: Vec<u8>,
    },
}

async fn next(ws: &mut Ws) -> Msg {
    loop {
        let msg = tokio::time::timeout(Duration::from_secs(10), ws.next())
            .await
            .expect("timed out")
            .unwrap()
            .unwrap();
        match msg {
            tungstenite::Message::Text(t) => return Msg::Json(serde_json::from_str(&t).unwrap()),
            tungstenite::Message::Binary(b) => {
                let f = binary::decode_world(&b).expect("a world frame");
                return Msg::Frame {
                    episode: f.episode,
                    seq: f.seq,
                    keyframe: vp8_is_keyframe(f.payload),
                    data: f.payload.to_vec(),
                };
            }
            _ => {}
        }
    }
}

async fn send_json(ws: &mut Ws, v: Value) {
    ws.send(tungstenite::Message::Text(v.to_string().into()))
        .await
        .unwrap();
}

async fn connect(world: Arc<dyn WorldModel>) -> (Ws, Value) {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let runtime = Runtime::new(Arc::new(FakeModel::echo(1)), Arc::new(NoHooks)).with_world(world);
    tokio::spawn(serve(listener, Arc::new(runtime), CancellationToken::new()));
    let (mut ws, _) = tokio_tungstenite::connect_async(format!("ws://{addr}/agent"))
        .await
        .unwrap();
    send_json(
        &mut ws,
        json!({"v": "1.0", "type": "runtime.hello", "payload": {"versions": ["1.0"],
            "required": ["text.control", "world.stream"], "optional": []}}),
    )
    .await;
    loop {
        if let Msg::Json(v) = next(&mut ws).await
            && v["type"] == "runtime.welcome"
        {
            return (ws, v);
        }
    }
}

/// The mean of a decoded band (rows 0..8, one third of the width): the fake writes
/// `[episode, seq, action_seq]` there in every channel.
fn band(frame: &semafore_media::video::I420Frame, third: usize) -> u8 {
    let w = frame.width() as usize;
    let (from, to) = (third * w / 3 + 8, (third + 1) * w / 3 - 8);
    let mut sum = 0u32;
    let mut n = 0u32;
    for row in 2..6 {
        for x in from..to {
            sum += u32::from(frame.y()[row * w + x]);
            n += 1;
        }
    }
    // Limited-range luma back to the full-range value the fake wrote.
    let y = f64::from(sum) / f64::from(n);
    ((y - 16.0) * 255.0 / 219.0).round().clamp(0.0, 255.0) as u8
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn vp8_frames_decode_in_order_and_resets_start_at_a_keyframe() {
    let (mut ws, welcome) = connect(Arc::new(FakeWorld::video(30, W, H))).await;
    let w = &welcome["payload"]["world"];
    assert_eq!(w["codec"], "vp8", "{welcome}");
    assert_eq!(
        (w["width"].as_u64(), w["height"].as_u64()),
        (Some(320), Some(240))
    );

    let mut decoder = Vp8Decoder::new().unwrap();
    let mut first = true;
    let mut frames = 0;
    while frames < 20 {
        let Msg::Frame {
            episode,
            seq,
            keyframe,
            data,
        } = next(&mut ws).await
        else {
            continue;
        };
        assert_eq!(episode, 1);
        if first {
            assert!(keyframe, "the stream starts at a keyframe (seq {seq})");
            first = false;
        }
        let decoded = decoder.decode(&data).unwrap().expect("a decoded frame");
        let got = band(&decoded, 1);
        let want = (seq % 256) as u8;
        assert!(got.abs_diff(want) <= 6, "seq {seq}: band reads {got}");
        frames += 1;
    }

    // Reset: the first frame of episode 2 is a keyframe, and no episode 1 frame follows it.
    let cmd = json!({"v": "1.0", "type": "world.control", "session_id": welcome["session_id"],
        "attachment_epoch": welcome["attachment_epoch"], "payload": {"op": "reset"},
        "command_window": welcome["payload"]["command_window"]["id"], "command_id": "r1"});
    send_json(&mut ws, cmd).await;
    let mut seen_two = false;
    for _ in 0..200 {
        if let Msg::Frame {
            episode,
            keyframe,
            data,
            ..
        } = next(&mut ws).await
        {
            if episode == 2 && !seen_two {
                assert!(keyframe, "episode 2 starts at a keyframe");
                // A fresh decoder (a viewer joining here) decodes from it.
                let mut fresh = Vp8Decoder::new().unwrap();
                let decoded = fresh.decode(&data).unwrap().unwrap();
                assert!(band(&decoded, 0).abs_diff(2) <= 6);
                seen_two = true;
            } else if seen_two {
                assert_eq!(episode, 2, "an old-episode frame after the reset");
                break;
            }
        }
    }
    assert!(seen_two);
}
