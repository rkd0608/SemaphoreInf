//! A runtime-encoded world for glass-to-glass probes (Plan 40 A2).
//!
//! Serves the Semafore Runtime with a world model whose raw RGB24 frames carry a burned-in
//! wall-clock stamp ([`semafore_media::video::stamp`]); the runtime encodes them to VP8 and
//! sends them on WebSocket or, with a video section in the offer, as a VP8 RTP track. A viewer
//! that reads the stamp after decoding measures generation-to-display latency on its own clock
//! (`pkg/loadtest` glass probe; exact when viewer and runtime share a clock).
//!
//! ```sh
//! SEMA_WEBRTC_ICE_UDP_PORT=40000 PORT=8765 GLASS_WIDTH=1280 GLASS_HEIGHT=720 \
//!   cargo run --release -p semafore-server --features webrtc,video --example glass_world
//! ```

use semafore_media::video::stamp::{Stamp, burn_rgb24};
use semafore_models::world::{
    FrameCodec, WorldCapabilities, WorldConnection, WorldControl, WorldEvent, WorldFormat,
    WorldFrame, WorldModel, WorldSetup,
};
use semafore_models::{BoxFuture, FakeModel, ModelError};
use semafore_server::webrtc::{WebRtc, WebRtcConfig};
use semafore_server::{NoHooks, Runtime, bind_addr_from_env, serve};
use std::sync::Arc;
use std::time::{Duration, SystemTime, UNIX_EPOCH};
use tokio::sync::{mpsc, watch};
use tokio_util::sync::CancellationToken;

#[derive(Clone, Copy)]
struct ClockWorld {
    format: WorldFormat,
}

fn now_ms() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| u64::try_from(d.as_millis()).unwrap_or(0))
}

/// A moving gradient with the clock band on top, stamped as the frame is generated.
fn paint(width: u32, height: u32, seq: u64) -> Vec<u8> {
    let (w, h) = (width as usize, height as usize);
    let mut rgb = vec![0u8; w * h * 3];
    let shift = seq as usize * 6;
    for y in 0..h {
        for x in 0..w {
            let i = (y * w + x) * 3;
            rgb[i] = ((x + shift) % 256) as u8;
            rgb[i + 1] = ((y + shift / 2) % 256) as u8;
            rgb[i + 2] = ((x + y) % 256) as u8;
        }
    }
    let stamp = Stamp {
        clock_ms: (now_ms() & u64::from(u32::MAX)) as u32,
        counter: (seq % 64) as u8,
    };
    burn_rgb24(&mut rgb, width, height, stamp);
    rgb
}

async fn generate(
    format: WorldFormat,
    mut control: mpsc::Receiver<WorldControl>,
    events: mpsc::Sender<WorldEvent>,
    cancel: CancellationToken,
) {
    let period = Duration::from_micros(1_000_000 / u64::from(format.fps));
    let mut tick = tokio::time::interval(period);
    tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
    let (mut episode, mut seq, mut start) = (1u64, 0u64, tokio::time::Instant::now());
    loop {
        tokio::select! {
            () = cancel.cancelled() => return,
            c = control.recv() => match c {
                Some(WorldControl::Reset { episode: next, .. }) => {
                    (episode, seq, start) = (next, 0, tokio::time::Instant::now());
                }
                Some(_) => {}
                None => return,
            },
            _ = tick.tick() => {
                seq += 1;
                let frame = WorldFrame {
                    episode,
                    seq,
                    action_seq: None,
                    pts_ms: u64::try_from(start.elapsed().as_millis()).unwrap_or(0),
                    payload: Arc::from(paint(format.width, format.height, seq)),
                };
                // Never wait for the runtime: a full queue drops the frame.
                let _ = events.try_send(WorldEvent::Frame(frame));
            }
        }
    }
}

impl WorldModel for ClockWorld {
    fn name(&self) -> &str {
        "glass-world"
    }

    fn format(&self) -> WorldFormat {
        self.format
    }

    fn capabilities(&self) -> WorldCapabilities {
        WorldCapabilities {
            reset: true,
            ..WorldCapabilities::default()
        }
    }

    fn connect(
        &self,
        _setup: WorldSetup,
        cancel: CancellationToken,
    ) -> BoxFuture<Result<WorldConnection, ModelError>> {
        let format = self.format;
        Box::pin(async move {
            let (actions, _) = watch::channel(None);
            let (control, control_rx) = mpsc::channel(16);
            let (events_tx, events) = mpsc::channel(2);
            tokio::spawn(generate(format, control_rx, events_tx, cancel));
            Ok(WorldConnection {
                actions,
                control,
                events,
            })
        })
    }
}

fn env_u32(name: &str, default: u32) -> u32 {
    std::env::var(name)
        .ok()
        .and_then(|v| v.parse().ok())
        .unwrap_or(default)
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let world = ClockWorld {
        format: WorldFormat {
            codec: FrameCodec::Vp8,
            width: env_u32("GLASS_WIDTH", 1280),
            height: env_u32("GLASS_HEIGHT", 720),
            fps: env_u32("GLASS_FPS", 30),
        },
    };
    let mut runtime =
        Runtime::new(Arc::new(FakeModel::echo(0)), Arc::new(NoHooks)).with_world(Arc::new(world));
    if let Some(config) = WebRtcConfig::from_env()? {
        let webrtc = WebRtc::bind(config).await?;
        eprintln!("webrtc ice on {}", webrtc.local_addr());
        runtime = runtime.with_webrtc(webrtc);
    }
    let listener = tokio::net::TcpListener::bind(bind_addr_from_env()?).await?;
    eprintln!("glass world on http://{}", listener.local_addr()?);
    serve(listener, Arc::new(runtime), CancellationToken::new()).await?;
    Ok(())
}
