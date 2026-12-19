//! VP8 through libvpx (feature `vp8`): the realtime software encoder for hosts without a
//! hardware encoder, and a decoder for tests and probes.
//!
//! Settings follow libwebrtc's realtime VP8 profile: one pass CBR, no lookahead (output never
//! lags input), no B-frames (VP8 has none), error-resilient partitions, keyframes capped at 3x a
//! frame's budget, and the encoder never drops frames itself (dropping happens before it, see
//! [`super::pipeline`]). libvpx is BSD-3-Clause and linked from the system; the shim in
//! `csrc/vp8_shim.c` keeps libvpx struct layouts out of Rust.

// The only module in the crate that calls C.
#![allow(unsafe_code)]

use super::{
    Backend, EncodedFrame, EncoderConfig, I420Frame, VideoEncoder, VideoError, clamp_bitrate,
};
use std::ffi::{CStr, c_char, c_int, c_uint};

#[repr(C)]
struct RawEncoder {
    _private: [u8; 0],
}

#[repr(C)]
struct RawDecoder {
    _private: [u8; 0],
}

unsafe extern "C" {
    fn sema_vp8_version() -> *const c_char;
    fn sema_vp8_enc_new(
        out: *mut *mut RawEncoder,
        width: c_uint,
        height: c_uint,
        fps: c_uint,
        bitrate_kbps: c_uint,
        threads: c_uint,
        cpu_used: c_int,
        keyframe_max_dist: c_uint,
        error_resilient: c_int,
        error_out: *mut c_char,
    ) -> c_int;
    fn sema_vp8_enc_encode(
        enc: *mut RawEncoder,
        y: *const u8,
        y_stride: c_int,
        u: *const u8,
        u_stride: c_int,
        v: *const u8,
        v_stride: c_int,
        pts_ms: i64,
        force_keyframe: c_int,
    ) -> c_int;
    fn sema_vp8_enc_next(
        enc: *mut RawEncoder,
        data: *mut *const u8,
        len: *mut usize,
        keyframe: *mut c_int,
        pts_ms: *mut i64,
    ) -> c_int;
    fn sema_vp8_enc_set_bitrate(enc: *mut RawEncoder, bitrate_kbps: c_uint) -> c_int;
    fn sema_vp8_enc_error(enc: *const RawEncoder) -> *const c_char;
    fn sema_vp8_enc_free(enc: *mut RawEncoder);
    fn sema_vp8_dec_new(
        out: *mut *mut RawDecoder,
        threads: c_uint,
        error_out: *mut c_char,
    ) -> c_int;
    fn sema_vp8_dec_decode(dec: *mut RawDecoder, data: *const u8, len: usize) -> c_int;
    fn sema_vp8_dec_next(
        dec: *mut RawDecoder,
        planes: *mut *const u8,
        strides: *mut c_int,
        width: *mut c_uint,
        height: *mut c_uint,
    ) -> c_int;
    fn sema_vp8_dec_error(dec: *const RawDecoder) -> *const c_char;
    fn sema_vp8_dec_free(dec: *mut RawDecoder);
}

/// The linked libvpx version, such as `v1.17.0`.
pub fn libvpx_version() -> String {
    // SAFETY: libvpx returns a static NUL-terminated string.
    unsafe { CStr::from_ptr(sema_vp8_version()) }
        .to_string_lossy()
        .into_owned()
}

fn message(buf: &[c_char]) -> String {
    // SAFETY: the shim always writes a NUL-terminated message of at most 256 bytes into `buf`,
    // which starts zeroed.
    unsafe { CStr::from_ptr(buf.as_ptr()) }
        .to_string_lossy()
        .into_owned()
}

fn kbps(bps: u32) -> c_uint {
    clamp_bitrate(bps).div_ceil(1000)
}

fn stride(width: usize) -> Result<c_int, VideoError> {
    c_int::try_from(width).map_err(|_| VideoError::Encoder("plane too wide".into()))
}

/// The libvpx VP8 realtime encoder.
pub struct Vp8Encoder {
    raw: *mut RawEncoder,
    config: EncoderConfig,
    /// Frames given to libvpx so far. libvpx sees `frames * frame_ms` as pts, so its rate
    /// control gets a steady clock even when model pts restart at a reset or jump; each output
    /// frame carries its input's model pts.
    frames: i64,
}

// SAFETY: the libvpx context is owned by this value and only used through `&mut self`; libvpx
// contexts may move between threads as long as they are not used concurrently.
unsafe impl Send for Vp8Encoder {}

impl Vp8Encoder {
    pub fn new(mut config: EncoderConfig) -> Result<Self, VideoError> {
        config.validate()?;
        config.bitrate_bps = clamp_bitrate(config.bitrate_bps);
        config.speed = config.speed.clamp(1, 16);
        config.threads = config.threads.clamp(1, 16);
        let mut raw = std::ptr::null_mut();
        let mut error = [0 as c_char; 256];
        let cpu_used = -c_int::try_from(config.speed).unwrap_or(16);
        // SAFETY: `raw` and `error` outlive the call; the shim writes at most 256 bytes.
        let rc = unsafe {
            sema_vp8_enc_new(
                &raw mut raw,
                config.width,
                config.height,
                config.fps,
                kbps(config.bitrate_bps),
                config.threads,
                cpu_used,
                config.keyframe_interval.unwrap_or(0),
                c_int::from(config.error_resilient),
                error.as_mut_ptr(),
            )
        };
        if rc != 0 || raw.is_null() {
            return Err(VideoError::Encoder(message(&error)));
        }
        Ok(Self {
            raw,
            config,
            frames: 0,
        })
    }

    fn last_error(&self) -> String {
        // SAFETY: `raw` is a live encoder; the error buffer is NUL-terminated.
        unsafe { CStr::from_ptr(sema_vp8_enc_error(self.raw)) }
            .to_string_lossy()
            .into_owned()
    }
}

impl Drop for Vp8Encoder {
    fn drop(&mut self) {
        // SAFETY: `raw` came from sema_vp8_enc_new and is freed once.
        unsafe { sema_vp8_enc_free(self.raw) };
    }
}

impl VideoEncoder for Vp8Encoder {
    fn backend(&self) -> Backend {
        Backend::Vp8
    }

    fn config(&self) -> &EncoderConfig {
        &self.config
    }

    fn encode(
        &mut self,
        frame: &I420Frame,
        force_keyframe: bool,
    ) -> Result<Option<EncodedFrame>, VideoError> {
        if (frame.width(), frame.height()) != (self.config.width, self.config.height) {
            return Err(VideoError::Mismatch {
                got_w: frame.width(),
                got_h: frame.height(),
                want_w: self.config.width,
                want_h: self.config.height,
            });
        }
        let (cw, _) = frame.chroma_size();
        let fps = self.config.fps.max(1);
        // The same rounding as the shim's frame duration.
        let frame_ms = i64::from(((1000 + fps / 2) / fps).max(1));
        let pts = self.frames.saturating_mul(frame_ms);
        // SAFETY: the planes are valid for the frame's dimensions and strides, and live until
        // the call returns (libvpx copies or consumes them during vpx_codec_encode with no lag).
        let rc = unsafe {
            sema_vp8_enc_encode(
                self.raw,
                frame.y().as_ptr(),
                stride(frame.width() as usize)?,
                frame.u().as_ptr(),
                stride(cw)?,
                frame.v().as_ptr(),
                stride(cw)?,
                pts,
                c_int::from(force_keyframe),
            )
        };
        if rc != 0 {
            return Err(VideoError::Encoder(self.last_error()));
        }
        self.frames = self.frames.saturating_add(1);
        // With no lookahead, one input yields at most one frame packet; join any extras.
        let mut out: Option<EncodedFrame> = None;
        loop {
            let mut data = std::ptr::null();
            let (mut len, mut key, mut encoder_pts) = (0usize, 0 as c_int, 0i64);
            // SAFETY: out-pointers are valid; the packet stays valid until the next encode.
            let got = unsafe {
                sema_vp8_enc_next(
                    self.raw,
                    &raw mut data,
                    &raw mut len,
                    &raw mut key,
                    &raw mut encoder_pts,
                )
            };
            if got != 1 {
                break;
            }
            // SAFETY: libvpx reports `len` readable bytes at `data`.
            let bytes = unsafe { std::slice::from_raw_parts(data, len) };
            match &mut out {
                Some(f) => f.data.extend_from_slice(bytes),
                None => {
                    out = Some(EncodedFrame {
                        data: bytes.to_vec(),
                        // No lookahead: the packet is the frame just given.
                        pts_ms: frame.pts_ms,
                        keyframe: key != 0,
                    });
                }
            }
        }
        Ok(out)
    }

    fn set_bitrate(&mut self, bps: u32) -> Result<(), VideoError> {
        let bps = clamp_bitrate(bps);
        if bps == self.config.bitrate_bps {
            return Ok(());
        }
        // SAFETY: `raw` is a live encoder.
        if unsafe { sema_vp8_enc_set_bitrate(self.raw, kbps(bps)) } != 0 {
            return Err(VideoError::Encoder(self.last_error()));
        }
        self.config.bitrate_bps = bps;
        Ok(())
    }
}

/// The libvpx VP8 decoder (tests, probes and benchmarks).
pub struct Vp8Decoder {
    raw: *mut RawDecoder,
}

// SAFETY: as for the encoder, the context is owned and used through `&mut self` only.
unsafe impl Send for Vp8Decoder {}

impl Vp8Decoder {
    pub fn new() -> Result<Self, VideoError> {
        let mut raw = std::ptr::null_mut();
        let mut error = [0 as c_char; 256];
        // SAFETY: as in Vp8Encoder::new.
        let rc = unsafe { sema_vp8_dec_new(&raw mut raw, 1, error.as_mut_ptr()) };
        if rc != 0 || raw.is_null() {
            return Err(VideoError::Decoder(message(&error)));
        }
        Ok(Self { raw })
    }

    /// Decodes one frame into packed I420 (`pts_ms` 0).
    pub fn decode(&mut self, data: &[u8]) -> Result<Option<I420Frame>, VideoError> {
        // SAFETY: `data` is valid for `len` bytes during the call.
        if unsafe { sema_vp8_dec_decode(self.raw, data.as_ptr(), data.len()) } != 0 {
            // SAFETY: `raw` is live; the message is NUL-terminated.
            let msg = unsafe { CStr::from_ptr(sema_vp8_dec_error(self.raw)) };
            return Err(VideoError::Decoder(msg.to_string_lossy().into_owned()));
        }
        let mut planes = [std::ptr::null(); 3];
        let mut strides = [0 as c_int; 3];
        let (mut w, mut h) = (0 as c_uint, 0 as c_uint);
        // SAFETY: out-pointers are valid; the image lives until the next decode.
        let got = unsafe {
            sema_vp8_dec_next(
                self.raw,
                planes.as_mut_ptr(),
                strides.as_mut_ptr(),
                &raw mut w,
                &raw mut h,
            )
        };
        if got != 1 {
            return Ok(None);
        }
        let mut frame = I420Frame::black(w, h, 0)?;
        let (cw, ch) = frame.chroma_size();
        let dims = [(w as usize, h as usize), (cw, ch), (cw, ch)];
        let (y, u, v) = frame.planes_mut();
        for ((dst, &(pw, ph)), (&src, &stride)) in [y, u, v]
            .into_iter()
            .zip(dims.iter())
            .zip(planes.iter().zip(strides.iter()))
        {
            let stride =
                usize::try_from(stride).map_err(|_| VideoError::Decoder("stride".into()))?;
            for row in 0..ph {
                // SAFETY: libvpx guarantees `ph` rows of `stride >= pw` bytes in each plane.
                let line = unsafe { std::slice::from_raw_parts(src.add(row * stride), pw) };
                dst[row * pw..(row + 1) * pw].copy_from_slice(line);
            }
        }
        Ok(Some(frame))
    }
}

impl Drop for Vp8Decoder {
    fn drop(&mut self) {
        // SAFETY: `raw` came from sema_vp8_dec_new and is freed once.
        unsafe { sema_vp8_dec_free(self.raw) };
    }
}
