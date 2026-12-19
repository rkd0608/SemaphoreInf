//! VP8 encode cost (Plan 40 A2): N concurrent streams, each encoding a raw RGB24 clip in real
//! time at `--fps`, one encoder per stream on its own thread, as a session would.
//!
//! ```sh
//! cargo run --release -p semafore-media --features vp8 --example vp8_bench -- \
//!     --clip clip.rgb --width 1280 --height 720 --streams 4 --seconds 20
//! ```
//!
//! The clip is raw RGB24 frames back to back (`ffmpeg ... -pix_fmt rgb24 -f rawvideo`), looped.
//! Each frame is converted RGB24 → I420 and encoded; the two are timed separately. Prints one
//! JSON object: encode and convert ms/frame p50/p99, busy cores (convert + encode time over
//! wall time), deadline misses, delivered bitrate and, with `--psnr`, luma PSNR of the decoded
//! stream against its source (stream 0 only).

use semafore_media::video::vp8::{Vp8Decoder, Vp8Encoder, libvpx_version};
use semafore_media::video::{EncoderConfig, I420Frame, VideoEncoder};
use std::sync::Arc;
use std::time::{Duration, Instant};

struct Args {
    clip: String,
    width: u32,
    height: u32,
    fps: u32,
    streams: usize,
    seconds: u64,
    speed: u32,
    threads: u32,
    bitrate: Option<u32>,
    psnr: bool,
}

fn parse() -> Args {
    let mut a = Args {
        clip: String::new(),
        width: 1280,
        height: 720,
        fps: 30,
        streams: 1,
        seconds: 20,
        speed: 8,
        threads: 1,
        bitrate: None,
        psnr: false,
    };
    let mut it = std::env::args().skip(1);
    while let Some(flag) = it.next() {
        let mut val = || it.next().unwrap_or_else(|| panic!("{flag} needs a value"));
        match flag.as_str() {
            "--clip" => a.clip = val(),
            "--width" => a.width = val().parse().unwrap(),
            "--height" => a.height = val().parse().unwrap(),
            "--fps" => a.fps = val().parse().unwrap(),
            "--streams" => a.streams = val().parse().unwrap(),
            "--seconds" => a.seconds = val().parse().unwrap(),
            "--speed" => a.speed = val().parse().unwrap(),
            "--threads" => a.threads = val().parse().unwrap(),
            "--bitrate" => a.bitrate = Some(val().parse().unwrap()),
            "--psnr" => a.psnr = true,
            other => panic!("unknown flag {other}"),
        }
    }
    assert!(!a.clip.is_empty(), "--clip is required");
    a
}

#[derive(Default)]
struct StreamResult {
    encode_ms: Vec<f64>,
    convert_ms: Vec<f64>,
    bytes: u64,
    keyframes: u64,
    late: u64,
    busy: Duration,
    psnr: Vec<f64>,
}

fn psnr(a: &[u8], b: &[u8]) -> f64 {
    let mse = a
        .iter()
        .zip(b)
        .map(|(&x, &y)| (f64::from(x) - f64::from(y)).powi(2))
        .sum::<f64>()
        / a.len() as f64;
    if mse == 0.0 {
        99.0
    } else {
        10.0 * (65025.0 / mse).log10()
    }
}

fn run_stream(args: &Args, clip: &[u8], index: usize, start: Instant) -> StreamResult {
    let frame_len = (args.width * args.height * 3) as usize;
    let frames = clip.len() / frame_len;
    let mut cfg = EncoderConfig::realtime(args.width, args.height, args.fps);
    cfg.speed = args.speed;
    cfg.threads = args.threads;
    if let Some(b) = args.bitrate {
        cfg.bitrate_bps = b;
    }
    let mut enc = Vp8Encoder::new(cfg).unwrap();
    let mut dec = (args.psnr && index == 0).then(|| Vp8Decoder::new().unwrap());
    let period = Duration::from_secs_f64(1.0 / f64::from(args.fps));
    let total = args.seconds * u64::from(args.fps);
    let mut r = StreamResult::default();
    // Streams start staggered across one frame period, as independent sessions would.
    let offset = period.mul_f64(index as f64 / args.streams as f64);
    for n in 0..total {
        let due = start + offset + period.mul_f64(n as f64);
        let now = Instant::now();
        if due > now {
            std::thread::sleep(due - now);
        }
        let i = (n as usize + index * 7) % frames;
        let rgb = &clip[i * frame_len..(i + 1) * frame_len];
        let t0 = Instant::now();
        let frame =
            I420Frame::from_rgb24(args.width, args.height, n * 1000 / u64::from(args.fps), rgb)
                .unwrap();
        let t1 = Instant::now();
        let out = enc.encode(&frame, false).unwrap();
        let t2 = Instant::now();
        r.convert_ms.push((t1 - t0).as_secs_f64() * 1e3);
        r.encode_ms.push((t2 - t1).as_secs_f64() * 1e3);
        r.busy += t2 - t0;
        if t2 > due + period {
            r.late += 1;
        }
        if let Some(out) = out {
            r.bytes += out.data.len() as u64;
            r.keyframes += u64::from(out.keyframe);
            if let Some(d) = dec.as_mut()
                && let Some(back) = d.decode(&out.data).unwrap()
            {
                r.psnr.push(psnr(frame.y(), back.y()));
            }
        }
    }
    r
}

fn pct(v: &mut [f64], p: f64) -> f64 {
    v.sort_by(f64::total_cmp);
    let i = ((v.len() as f64 - 1.0) * p).round() as usize;
    v[i.min(v.len() - 1)]
}

fn main() {
    let args = Arc::new(parse());
    let clip = Arc::new(std::fs::read(&args.clip).expect("read clip"));
    let start = Instant::now() + Duration::from_millis(50);
    let handles: Vec<_> = (0..args.streams)
        .map(|i| {
            let (a, c) = (args.clone(), clip.clone());
            std::thread::spawn(move || run_stream(&a, &c, i, start))
        })
        .collect();
    let results: Vec<StreamResult> = handles.into_iter().map(|h| h.join().unwrap()).collect();
    let wall = start.elapsed().as_secs_f64();
    let mut enc: Vec<f64> = results.iter().flat_map(|r| r.encode_ms.clone()).collect();
    let mut conv: Vec<f64> = results.iter().flat_map(|r| r.convert_ms.clone()).collect();
    let mut total: Vec<f64> = results
        .iter()
        .flat_map(|r| r.encode_ms.iter().zip(&r.convert_ms).map(|(a, b)| a + b))
        .collect();
    let frames = enc.len() as f64;
    let busy: f64 = results.iter().map(|r| r.busy.as_secs_f64()).sum();
    let bytes: u64 = results.iter().map(|r| r.bytes).sum();
    let late: u64 = results.iter().map(|r| r.late).sum();
    let keys: u64 = results.iter().map(|r| r.keyframes).sum();
    let seconds = args.seconds as f64;
    let mut psnrs = results[0].psnr.clone();
    let psnr_mean = (!psnrs.is_empty()).then(|| psnrs.iter().sum::<f64>() / psnrs.len() as f64);
    let psnr_p5 = (!psnrs.is_empty()).then(|| pct(&mut psnrs, 0.05));
    let target = EncoderConfig::realtime(args.width, args.height, args.fps).bitrate_bps;
    println!(
        "{}",
        serde_like(&[
            ("libvpx", format!("\"{}\"", libvpx_version())),
            ("width", args.width.to_string()),
            ("height", args.height.to_string()),
            ("fps", args.fps.to_string()),
            ("streams", args.streams.to_string()),
            ("speed", args.speed.to_string()),
            ("threads", args.threads.to_string()),
            (
                "target_kbps",
                (args.bitrate.unwrap_or(target) / 1000).to_string()
            ),
            ("frames", (frames as u64).to_string()),
            ("encode_ms_p50", format!("{:.2}", pct(&mut enc, 0.5))),
            ("encode_ms_p99", format!("{:.2}", pct(&mut enc, 0.99))),
            ("convert_ms_p50", format!("{:.2}", pct(&mut conv, 0.5))),
            ("convert_ms_p99", format!("{:.2}", pct(&mut conv, 0.99))),
            ("total_ms_p50", format!("{:.2}", pct(&mut total, 0.5))),
            ("total_ms_p99", format!("{:.2}", pct(&mut total, 0.99))),
            ("busy_cores_total", format!("{:.3}", busy / wall)),
            (
                "busy_cores_per_stream",
                format!("{:.3}", busy / wall / args.streams as f64)
            ),
            ("late_frames", late.to_string()),
            ("keyframes", keys.to_string()),
            (
                "kbps_per_stream",
                format!(
                    "{:.0}",
                    bytes as f64 * 8.0 / seconds / 1000.0 / args.streams as f64
                ),
            ),
            (
                "psnr_y_mean",
                psnr_mean.map_or("null".into(), |p| format!("{p:.2}"))
            ),
            (
                "psnr_y_p5",
                psnr_p5.map_or("null".into(), |p| format!("{p:.2}"))
            ),
            ("wall_s", format!("{wall:.2}")),
        ])
    );
}

/// A flat JSON object from pre-rendered values (keeps the example free of extra dependencies).
fn serde_like(fields: &[(&str, String)]) -> String {
    let body: Vec<String> = fields
        .iter()
        .map(|(k, v)| format!("\"{k}\": {v}"))
        .collect();
    format!("{{{}}}", body.join(", "))
}
