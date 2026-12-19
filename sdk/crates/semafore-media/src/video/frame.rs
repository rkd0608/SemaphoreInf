//! Raw frames: I420 (planar 4:2:0) and RGB24 → I420 conversion.

use super::VideoError;

/// The pixel layout a model hands over, told apart by payload length.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum RawFormat {
    /// 8-bit RGB, row-major, `width * height * 3` bytes.
    Rgb24,
    /// Planar Y, then U, then V; chroma planes are `ceil(w/2) x ceil(h/2)`.
    I420,
}

impl RawFormat {
    /// Which layout a `width x height` payload of `len` bytes is in.
    pub fn detect(width: u32, height: u32, len: usize) -> Result<Self, VideoError> {
        check_size(width, height)?;
        let rgb = rgb24_len(width, height);
        let i420 = I420Frame::len_for(width, height);
        if len == rgb {
            Ok(Self::Rgb24)
        } else if len == i420 {
            Ok(Self::I420)
        } else {
            Err(VideoError::Payload {
                width,
                height,
                rgb,
                i420,
                got: len,
            })
        }
    }
}

fn check_size(width: u32, height: u32) -> Result<(), VideoError> {
    if (2..=8192).contains(&width) && (2..=8192).contains(&height) {
        Ok(())
    } else {
        Err(VideoError::Size(width, height))
    }
}

fn rgb24_len(width: u32, height: u32) -> usize {
    width as usize * height as usize * 3
}

/// One I420 frame in a single packed buffer (strides equal plane widths).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct I420Frame {
    width: u32,
    height: u32,
    pub pts_ms: u64,
    data: Vec<u8>,
}

impl I420Frame {
    /// Bytes of a packed `width x height` I420 frame.
    pub fn len_for(width: u32, height: u32) -> usize {
        let (cw, ch) = chroma_size(width, height);
        width as usize * height as usize + 2 * cw * ch
    }

    /// Wraps packed I420 bytes.
    pub fn new(width: u32, height: u32, pts_ms: u64, data: Vec<u8>) -> Result<Self, VideoError> {
        check_size(width, height)?;
        if data.len() != Self::len_for(width, height) {
            return Err(VideoError::Payload {
                width,
                height,
                rgb: rgb24_len(width, height),
                i420: Self::len_for(width, height),
                got: data.len(),
            });
        }
        Ok(Self {
            width,
            height,
            pts_ms,
            data,
        })
    }

    /// Converts an RGB24 frame.
    pub fn from_rgb24(
        width: u32,
        height: u32,
        pts_ms: u64,
        rgb: &[u8],
    ) -> Result<Self, VideoError> {
        let mut frame = Self::black(width, height, pts_ms)?;
        rgb24_to_i420(width, height, rgb, &mut frame.data)?;
        Ok(frame)
    }

    /// Builds a frame from an RGB24 or I420 payload, whichever its length says it is.
    pub fn from_payload(
        width: u32,
        height: u32,
        pts_ms: u64,
        payload: &[u8],
    ) -> Result<Self, VideoError> {
        match RawFormat::detect(width, height, payload.len())? {
            RawFormat::Rgb24 => Self::from_rgb24(width, height, pts_ms, payload),
            RawFormat::I420 => Self::new(width, height, pts_ms, payload.to_vec()),
        }
    }

    /// A black frame (Y 16, U and V 128).
    pub fn black(width: u32, height: u32, pts_ms: u64) -> Result<Self, VideoError> {
        check_size(width, height)?;
        let luma = width as usize * height as usize;
        let mut data = vec![128u8; Self::len_for(width, height)];
        data[..luma].fill(16);
        Ok(Self {
            width,
            height,
            pts_ms,
            data,
        })
    }

    pub fn width(&self) -> u32 {
        self.width
    }

    pub fn height(&self) -> u32 {
        self.height
    }

    /// Width and height of each chroma plane.
    pub fn chroma_size(&self) -> (usize, usize) {
        chroma_size(self.width, self.height)
    }

    pub fn y(&self) -> &[u8] {
        &self.data[..self.width as usize * self.height as usize]
    }

    pub fn u(&self) -> &[u8] {
        let (start, len) = self.plane(1);
        &self.data[start..start + len]
    }

    pub fn v(&self) -> &[u8] {
        let (start, len) = self.plane(2);
        &self.data[start..start + len]
    }

    /// Mutable Y, U and V planes.
    pub fn planes_mut(&mut self) -> (&mut [u8], &mut [u8], &mut [u8]) {
        let luma = self.width as usize * self.height as usize;
        let (cw, ch) = self.chroma_size();
        let (y, chroma) = self.data.split_at_mut(luma);
        let (u, v) = chroma.split_at_mut(cw * ch);
        (y, u, v)
    }

    pub fn as_bytes(&self) -> &[u8] {
        &self.data
    }

    pub fn into_bytes(self) -> Vec<u8> {
        self.data
    }

    fn plane(&self, index: usize) -> (usize, usize) {
        let luma = self.width as usize * self.height as usize;
        let (cw, ch) = self.chroma_size();
        (luma + (index - 1) * cw * ch, cw * ch)
    }
}

fn chroma_size(width: u32, height: u32) -> (usize, usize) {
    (width.div_ceil(2) as usize, height.div_ceil(2) as usize)
}

/// BT.601 limited-range luma of one RGB pixel.
#[inline]
fn luma(r: i32, g: i32, b: i32) -> u8 {
    (((66 * r + 129 * g + 25 * b + 128) >> 8) + 16) as u8
}

/// BT.601 limited-range chroma of one (averaged) RGB pixel.
#[inline]
fn chroma(r: i32, g: i32, b: i32) -> (u8, u8) {
    let u = ((-38 * r - 74 * g + 112 * b + 128) >> 8) + 128;
    let v = ((112 * r - 94 * g - 18 * b + 128) >> 8) + 128;
    (u.clamp(0, 255) as u8, v.clamp(0, 255) as u8)
}

/// Converts RGB24 into packed I420 `out` (BT.601, limited range; chroma from the 2x2 average,
/// edge pixels repeated for odd sizes).
pub fn rgb24_to_i420(
    width: u32,
    height: u32,
    rgb: &[u8],
    out: &mut [u8],
) -> Result<(), VideoError> {
    check_size(width, height)?;
    let (w, h) = (width as usize, height as usize);
    let (cw, ch) = chroma_size(width, height);
    if rgb.len() != w * h * 3 || out.len() != I420Frame::len_for(width, height) {
        return Err(VideoError::Payload {
            width,
            height,
            rgb: w * h * 3,
            i420: I420Frame::len_for(width, height),
            got: rgb.len(),
        });
    }
    let (y_plane, chroma_planes) = out.split_at_mut(w * h);
    let (u_plane, v_plane) = chroma_planes.split_at_mut(cw * ch);
    for (row, y_row) in y_plane.chunks_exact_mut(w).enumerate() {
        let src = &rgb[row * w * 3..(row + 1) * w * 3];
        let (pixels, _) = src.as_chunks::<3>();
        for (y, [r, g, b]) in y_row.iter_mut().zip(pixels) {
            *y = luma(i32::from(*r), i32::from(*g), i32::from(*b));
        }
    }
    for cy in 0..ch {
        let r0 = 2 * cy;
        let r1 = (r0 + 1).min(h - 1);
        for cx in 0..cw {
            let c0 = 2 * cx;
            let c1 = (c0 + 1).min(w - 1);
            let (mut r, mut g, mut b) = (0i32, 0i32, 0i32);
            for (row, col) in [(r0, c0), (r0, c1), (r1, c0), (r1, c1)] {
                let i = (row * w + col) * 3;
                r += i32::from(rgb[i]);
                g += i32::from(rgb[i + 1]);
                b += i32::from(rgb[i + 2]);
            }
            let (u, v) = chroma((r + 2) / 4, (g + 2) / 4, (b + 2) / 4);
            u_plane[cy * cw + cx] = u;
            v_plane[cy * cw + cx] = v;
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn solid(w: u32, h: u32, rgb: [u8; 3]) -> Vec<u8> {
        rgb.iter()
            .copied()
            .cycle()
            .take(w as usize * h as usize * 3)
            .collect()
    }

    #[test]
    fn primaries_convert_to_bt601_limited_range() {
        for (rgb, yuv) in [
            ([0, 0, 0], (16, 128, 128)),
            ([255, 255, 255], (235, 128, 128)),
            ([255, 0, 0], (82, 90, 240)),
            ([0, 255, 0], (144, 54, 34)),
            ([0, 0, 255], (41, 240, 110)),
        ] {
            let f = I420Frame::from_rgb24(4, 2, 0, &solid(4, 2, rgb)).unwrap();
            assert!(f.y().iter().all(|&y| y == yuv.0), "{rgb:?} y {:?}", f.y());
            assert!(f.u().iter().all(|&u| u == yuv.1), "{rgb:?} u {:?}", f.u());
            assert!(f.v().iter().all(|&v| v == yuv.2), "{rgb:?} v {:?}", f.v());
        }
    }

    #[test]
    fn odd_sizes_round_chroma_up() {
        assert_eq!(I420Frame::len_for(5, 3), 15 + 2 * 3 * 2);
        let f = I420Frame::from_rgb24(5, 3, 7, &solid(5, 3, [255, 255, 255])).unwrap();
        assert_eq!(f.chroma_size(), (3, 2));
        assert_eq!(f.pts_ms, 7);
        assert!(f.u().iter().all(|&u| u == 128));
    }

    #[test]
    fn payload_layout_is_detected_by_length() {
        assert_eq!(RawFormat::detect(4, 4, 48), Ok(RawFormat::Rgb24));
        assert_eq!(RawFormat::detect(4, 4, 24), Ok(RawFormat::I420));
        assert!(matches!(
            RawFormat::detect(4, 4, 10),
            Err(VideoError::Payload { got: 10, .. })
        ));
        assert_eq!(RawFormat::detect(1, 4, 12), Err(VideoError::Size(1, 4)));
        let i420 = I420Frame::black(4, 4, 0).unwrap();
        let back = I420Frame::from_payload(4, 4, 0, i420.as_bytes()).unwrap();
        assert_eq!(back, i420);
    }

    #[test]
    fn chroma_averages_each_two_by_two_block() {
        // Left column red, right column blue: one chroma sample averages both.
        let rgb = [255, 0, 0, 0, 0, 255, 255, 0, 0, 0, 0, 255];
        let f = I420Frame::from_rgb24(2, 2, 0, &rgb).unwrap();
        let (u, v) = chroma(128, 0, 128);
        assert_eq!((f.u()[0], f.v()[0]), (u, v));
    }

    #[test]
    fn wrong_lengths_are_refused() {
        assert!(I420Frame::new(4, 4, 0, vec![0; 23]).is_err());
        assert!(I420Frame::from_rgb24(4, 4, 0, &[0; 47]).is_err());
    }
}
