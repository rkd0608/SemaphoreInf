//! VP8 through libvpx: round trip, keyframes on demand, no lag and runtime bitrate.
#![cfg(feature = "vp8")]

use semafore_media::video::vp8::{Vp8Decoder, Vp8Encoder, libvpx_version};
use semafore_media::video::{EncoderConfig, I420Frame, VideoEncoder, vp8_is_keyframe};

/// A moving gradient with a bouncing square: enough motion and texture to exercise inter
/// frames, deterministic so results repeat.
fn scene(w: u32, h: u32, n: u64) -> Vec<u8> {
    let (w, h) = (w as usize, h as usize);
    let mut rgb = vec![0u8; w * h * 3];
    let n = n as usize;
    let (sx, sy) = ((n * 7) % (w - 40), (n * 5) % (h - 40));
    for y in 0..h {
        for x in 0..w {
            let i = (y * w + x) * 3;
            let inside = (sx..sx + 40).contains(&x) && (sy..sy + 40).contains(&y);
            rgb[i] = if inside {
                250
            } else {
                ((x + n * 3) % 256) as u8
            };
            rgb[i + 1] = if inside { 40 } else { ((y * 2) % 256) as u8 };
            rgb[i + 2] = if inside {
                40
            } else {
                ((x + y + n) % 256) as u8
            };
        }
    }
    rgb
}

fn psnr(a: &[u8], b: &[u8]) -> f64 {
    let mse: f64 = a
        .iter()
        .zip(b)
        .map(|(&x, &y)| (f64::from(x) - f64::from(y)).powi(2))
        .sum::<f64>()
        / a.len() as f64;
    if mse == 0.0 {
        return 99.0;
    }
    10.0 * (255.0f64 * 255.0 / mse).log10()
}

#[test]
fn libvpx_is_linked() {
    assert!(libvpx_version().starts_with('v'), "{}", libvpx_version());
}

#[test]
fn frames_round_trip_with_no_lag_and_a_leading_keyframe() {
    let (w, h) = (320, 240);
    let mut cfg = EncoderConfig::realtime(w, h, 30);
    cfg.bitrate_bps = 1_500_000;
    let mut enc = Vp8Encoder::new(cfg).unwrap();
    let mut dec = Vp8Decoder::new().unwrap();
    for n in 0..30u64 {
        let frame = I420Frame::from_rgb24(w, h, n * 33, &scene(w, h, n)).unwrap();
        // No lookahead: every input frame comes straight back out.
        let out = enc
            .encode(&frame, false)
            .unwrap()
            .expect("one frame per input");
        assert_eq!(out.pts_ms, n * 33);
        assert_eq!(out.keyframe, n == 0, "frame {n}");
        assert_eq!(vp8_is_keyframe(&out.data), out.keyframe);
        let back = dec.decode(&out.data).unwrap().expect("decoded frame");
        assert_eq!((back.width(), back.height()), (w, h));
        let q = psnr(frame.y(), back.y());
        assert!(q > 28.0, "frame {n} luma PSNR {q:.1} dB");
    }
}

#[test]
fn a_forced_keyframe_is_the_very_next_frame() {
    let (w, h) = (160, 120);
    let mut enc = Vp8Encoder::new(EncoderConfig::realtime(w, h, 30)).unwrap();
    let mut keys = Vec::new();
    for n in 0..12u64 {
        let frame = I420Frame::from_rgb24(w, h, n * 33, &scene(w, h, n)).unwrap();
        let out = enc.encode(&frame, n == 7).unwrap().unwrap();
        keys.push(out.keyframe);
    }
    let expect: Vec<bool> = (0..12).map(|n| n == 0 || n == 7).collect();
    assert_eq!(keys, expect);
}

#[test]
fn a_decoder_joining_mid_stream_needs_the_forced_keyframe() {
    let (w, h) = (160, 120);
    let mut enc = Vp8Encoder::new(EncoderConfig::realtime(w, h, 30)).unwrap();
    let frames: Vec<_> = (0..6u64)
        .map(|n| {
            let f = I420Frame::from_rgb24(w, h, n * 33, &scene(w, h, n)).unwrap();
            enc.encode(&f, n == 4).unwrap().unwrap()
        })
        .collect();
    // A fresh decoder (a new viewer, or one that lost frames) starts at the keyframe.
    let mut dec = Vp8Decoder::new().unwrap();
    assert!(dec.decode(&frames[4].data).unwrap().is_some());
    assert!(dec.decode(&frames[5].data).unwrap().is_some());
}

#[test]
fn bitrate_changes_at_run_time() {
    let (w, h) = (320, 240);
    let mut cfg = EncoderConfig::realtime(w, h, 30);
    cfg.bitrate_bps = 3_000_000;
    let mut enc = Vp8Encoder::new(cfg).unwrap();
    let size = |enc: &mut Vp8Encoder, from: u64| -> usize {
        (from..from + 45)
            .map(|n| {
                let f = I420Frame::from_rgb24(w, h, n * 33, &scene(w, h, n)).unwrap();
                enc.encode(&f, false).unwrap().map_or(0, |o| o.data.len())
            })
            .sum()
    };
    let high = size(&mut enc, 0);
    enc.set_bitrate(200_000).unwrap();
    assert_eq!(enc.config().bitrate_bps, 200_000);
    let _settle = size(&mut enc, 45);
    let low = size(&mut enc, 90);
    assert!(low * 3 < high, "high {high} bytes, low {low} bytes");
}

#[test]
fn frames_of_another_size_are_refused() {
    let mut enc = Vp8Encoder::new(EncoderConfig::realtime(64, 64, 30)).unwrap();
    let frame = I420Frame::black(32, 32, 0).unwrap();
    assert!(enc.encode(&frame, false).is_err());
}

#[test]
fn odd_dimensions_round_trip() {
    let (w, h) = (321, 241);
    let mut cfg = EncoderConfig::realtime(w, h, 30);
    cfg.bitrate_bps = 1_500_000;
    let mut enc = Vp8Encoder::new(cfg).unwrap();
    let mut dec = Vp8Decoder::new().unwrap();
    for n in 0..10u64 {
        let frame = I420Frame::from_rgb24(w, h, n * 33, &scene(w, h, n)).unwrap();
        assert_eq!(frame.chroma_size(), (161, 121));
        let out = enc
            .encode(&frame, false)
            .unwrap()
            .expect("one frame per input");
        let back = dec.decode(&out.data).unwrap().expect("decoded frame");
        assert_eq!((back.width(), back.height()), (w, h));
        let q = psnr(frame.y(), back.y());
        assert!(q > 28.0, "frame {n} luma PSNR {q:.1} dB");
    }
}

#[test]
fn model_pts_going_back_or_jumping_keeps_encoding_and_is_carried_through() {
    let (w, h) = (160, 120);
    let mut enc = Vp8Encoder::new(EncoderConfig::realtime(w, h, 30)).unwrap();
    let mut dec = Vp8Decoder::new().unwrap();
    // An episode, a reset back to pts 0 (forced keyframe), then a huge forward jump.
    let pts: Vec<u64> = (0..10)
        .map(|n| 1_000 + n * 33)
        .chain((0..10).map(|n| n * 33))
        .chain((0..10).map(|n| u64::MAX / 2 + n * 33))
        .collect();
    for (i, &p) in pts.iter().enumerate() {
        let frame = I420Frame::from_rgb24(w, h, p, &scene(w, h, i as u64)).unwrap();
        let out = enc
            .encode(&frame, i == 10)
            .unwrap()
            .expect("one frame per input");
        assert_eq!(out.pts_ms, p, "frame {i}");
        assert_eq!(out.keyframe, i == 0 || i == 10, "frame {i}");
        assert!(dec.decode(&out.data).unwrap().is_some(), "frame {i}");
    }
}
