//! A burned-in timestamp for glass-to-glass probes.
//!
//! A source paints a band of [`CELLS`] square cells across the top of an RGB24 frame: two sync
//! cells (white, black), 32 bits of the wall clock in milliseconds (Unix time modulo 2^32, most
//! significant bit first) and 6 bits of a frame counter. White is a 1, black a 0. Cells are
//! `width / CELLS` pixels square, large enough to survive VP8 at realtime bitrates. A viewer
//! samples each cell's centre after decoding and compares the stamp with its own clock
//! (`apps/clients/webrtc/load.mjs` reads the same layout).

/// Cells in the band: 2 sync, 32 clock bits, 6 counter bits.
pub const CELLS: u32 = 40;
const CLOCK_BITS: u32 = 32;
const COUNTER_BITS: u32 = 6;

/// One decoded stamp.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Stamp {
    /// Unix time in milliseconds, modulo 2^32.
    pub clock_ms: u32,
    /// Frame counter modulo 64.
    pub counter: u8,
}

/// Side of one cell for a frame `width` wide (at least 4 pixels).
pub fn cell_size(width: u32) -> u32 {
    (width / CELLS).max(4)
}

/// The bits of `stamp`, in cell order after the two sync cells.
fn bits(stamp: Stamp) -> impl Iterator<Item = bool> {
    let clock = (0..CLOCK_BITS)
        .rev()
        .map(move |i| stamp.clock_ms >> i & 1 == 1);
    let counter = (0..COUNTER_BITS)
        .rev()
        .map(move |i| stamp.counter >> i & 1 == 1);
    clock.chain(counter)
}

/// Paints `stamp` into the top band of an RGB24 frame. Frames too small for the band
/// (narrower than `CELLS * 4` or shorter than one cell) are left as they are.
pub fn burn_rgb24(rgb: &mut [u8], width: u32, height: u32, stamp: Stamp) {
    let cell = cell_size(width);
    if width < CELLS * 4 || height < cell || rgb.len() != (width * height * 3) as usize {
        return;
    }
    let cells = [true, false].into_iter().chain(bits(stamp));
    for (index, white) in cells.enumerate() {
        let value = if white { 255 } else { 0 };
        let x0 = index as u32 * cell;
        for y in 0..cell {
            let row = (y * width + x0) as usize * 3;
            rgb[row..row + cell as usize * 3].fill(value);
        }
    }
}

/// Reads a stamp back from a decoded luma plane (any range), or `None` when the sync cells are
/// not clearly white then black.
pub fn read_luma(y: &[u8], width: u32, height: u32) -> Option<Stamp> {
    let cell = cell_size(width);
    if width < CELLS * 4 || height < cell || y.len() < (width * height) as usize {
        return None;
    }
    let sample = |index: u32| -> u32 {
        let (cx, cy) = (index * cell + cell / 2, cell / 2);
        let mut sum = 0u32;
        for dy in 0..3 {
            for dx in 0..3 {
                sum += u32::from(y[((cy + dy - 1) * width + cx + dx - 1) as usize]);
            }
        }
        sum / 9
    };
    let (white, black) = (sample(0), sample(1));
    if white < black + 64 {
        return None;
    }
    let threshold = (white + black) / 2;
    let mut value = 0u64;
    for index in 2..CELLS {
        value = value << 1 | u64::from(sample(index) > threshold);
    }
    Some(Stamp {
        clock_ms: u32::try_from(value >> COUNTER_BITS).unwrap_or(0),
        counter: u8::try_from(value & ((1 << COUNTER_BITS) - 1)).unwrap_or(0),
    })
}

/// Milliseconds from `stamp` to `now_ms` (Unix ms), modulo 2^32 and signed, so a stamp a
/// little ahead (clock skew) reads as a small negative delay.
pub fn delay_ms(stamp: Stamp, now_ms: u64) -> i64 {
    let now = (now_ms & u64::from(u32::MAX)) as u32;
    i64::from(now.wrapping_sub(stamp.clock_ms) as i32)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::video::I420Frame;

    #[test]
    fn a_stamp_round_trips_through_rgb_and_i420() {
        let (w, h) = (320, 64);
        let stamp = Stamp {
            clock_ms: 0xdead_beef,
            counter: 45,
        };
        let mut rgb = vec![128u8; (w * h * 3) as usize];
        burn_rgb24(&mut rgb, w, h, stamp);
        let frame = I420Frame::from_rgb24(w, h, 0, &rgb).unwrap();
        assert_eq!(read_luma(frame.y(), w, h), Some(stamp));
    }

    #[test]
    fn frames_without_a_band_read_nothing() {
        let (w, h) = (320, 64);
        assert_eq!(read_luma(&vec![128u8; (w * h) as usize], w, h), None);
        assert_eq!(read_luma(&[0u8; 100], 10, 10), None);
        let mut tiny = vec![0u8; 3 * 10 * 10];
        burn_rgb24(
            &mut tiny,
            10,
            10,
            Stamp {
                clock_ms: 1,
                counter: 1,
            },
        );
        assert!(tiny.iter().all(|&b| b == 0));
    }

    #[test]
    fn delays_wrap_and_may_be_negative() {
        let stamp = Stamp {
            clock_ms: u32::MAX - 5,
            counter: 0,
        };
        assert_eq!(delay_ms(stamp, (1u64 << 32) + 10), 16);
        let ahead = Stamp {
            clock_ms: 1_000,
            counter: 0,
        };
        assert_eq!(delay_ms(ahead, 990), -10);
    }

    #[cfg(feature = "vp8")]
    #[test]
    fn a_stamp_survives_vp8_at_a_low_bitrate() {
        use crate::video::vp8::{Vp8Decoder, Vp8Encoder};
        use crate::video::{EncoderConfig, VideoEncoder};
        let (w, h) = (640, 360);
        let mut cfg = EncoderConfig::realtime(w, h, 30);
        cfg.bitrate_bps = 300_000;
        let mut enc = Vp8Encoder::new(cfg).unwrap();
        let mut dec = Vp8Decoder::new().unwrap();
        for n in 0..60u32 {
            let mut rgb: Vec<u8> = (0..w * h * 3)
                .map(|i| ((i / 3 + n * 9) % 251) as u8)
                .collect();
            let stamp = Stamp {
                clock_ms: 1_700_000_000u32.wrapping_add(n * 33),
                counter: (n % 64) as u8,
            };
            burn_rgb24(&mut rgb, w, h, stamp);
            let frame = I420Frame::from_rgb24(w, h, u64::from(n) * 33, &rgb).unwrap();
            let out = enc.encode(&frame, false).unwrap().unwrap();
            let back = dec.decode(&out.data).unwrap().unwrap();
            assert_eq!(read_luma(back.y(), w, h), Some(stamp), "frame {n}");
        }
    }
}
