/*
 * A narrow C shim over libvpx's VP8 encoder and decoder (feature `vp8`).
 *
 * Compiled against the installed libvpx headers, so the Rust side never mirrors libvpx struct
 * layouts (vpx_codec_enc_cfg_t changes between releases). libvpx is BSD-3-Clause; this file is
 * part of semafore-media (Apache-2.0).
 *
 * Every function returns 0 on success and a negative value on failure; `sema_vp8_*_error`
 * describes the last failure.
 */
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <vpx/vp8cx.h>
#include <vpx/vp8dx.h>
#include <vpx/vpx_decoder.h>
#include <vpx/vpx_encoder.h>

typedef struct {
    vpx_codec_ctx_t codec;
    vpx_codec_enc_cfg_t cfg;
    vpx_image_t image;
    vpx_codec_iter_t iter;
    unsigned duration_ms;
    int open;
    char error[256];
} sema_vp8_enc;

typedef struct {
    vpx_codec_ctx_t codec;
    vpx_codec_iter_t iter;
    int open;
    char error[256];
} sema_vp8_dec;

static void set_error(char *dst, const char *what, vpx_codec_ctx_t *codec) {
    const char *detail = codec ? vpx_codec_error_detail(codec) : NULL;
    const char *msg = codec ? vpx_codec_error(codec) : "";
    if (detail) {
        snprintf(dst, 256, "%s: %s (%s)", what, msg, detail);
    } else {
        snprintf(dst, 256, "%s: %s", what, msg);
    }
}

const char *sema_vp8_version(void) { return vpx_codec_version_str(); }

int sema_vp8_enc_new(sema_vp8_enc **out, unsigned width, unsigned height, unsigned fps,
                     unsigned bitrate_kbps, unsigned threads, int cpu_used,
                     unsigned keyframe_max_dist, int error_resilient, char *error_out) {
    *out = NULL;
    sema_vp8_enc *enc = calloc(1, sizeof(sema_vp8_enc));
    if (!enc) {
        snprintf(error_out, 256, "out of memory");
        return -1;
    }
    vpx_codec_iface_t *iface = vpx_codec_vp8_cx();
    if (vpx_codec_enc_config_default(iface, &enc->cfg, 0) != VPX_CODEC_OK) {
        snprintf(error_out, 256, "vpx_codec_enc_config_default failed");
        free(enc);
        return -1;
    }
    vpx_codec_enc_cfg_t *cfg = &enc->cfg;
    cfg->g_w = width;
    cfg->g_h = height;
    cfg->g_threads = threads;
    /* pts and durations are milliseconds. */
    cfg->g_timebase.num = 1;
    cfg->g_timebase.den = 1000;
    cfg->g_pass = VPX_RC_ONE_PASS;
    /* Realtime: no lookahead, so every input frame comes out before the next one goes in. */
    cfg->g_lag_in_frames = 0;
    cfg->g_error_resilient = error_resilient ? VPX_ERROR_RESILIENT_DEFAULT : 0;
    cfg->rc_end_usage = VPX_CBR;
    cfg->rc_target_bitrate = bitrate_kbps;
    /* Never drop frames inside the encoder: dropping happens before it, at the one-frame slot. */
    cfg->rc_dropframe_thresh = 0;
    cfg->rc_resize_allowed = 0;
    cfg->rc_min_quantizer = 2;
    cfg->rc_max_quantizer = 56;
    cfg->rc_undershoot_pct = 100;
    cfg->rc_overshoot_pct = 15;
    cfg->rc_buf_initial_sz = 500;
    cfg->rc_buf_optimal_sz = 600;
    cfg->rc_buf_sz = 1000;
    cfg->kf_mode = keyframe_max_dist > 0 ? VPX_KF_AUTO : VPX_KF_DISABLED;
    cfg->kf_min_dist = 0;
    cfg->kf_max_dist = keyframe_max_dist;
    enc->duration_ms = fps > 0 ? (1000 + fps / 2) / fps : 33;
    if (enc->duration_ms == 0) enc->duration_ms = 1;

    if (vpx_codec_enc_init(&enc->codec, iface, cfg, 0) != VPX_CODEC_OK) {
        set_error(error_out, "vpx_codec_enc_init", &enc->codec);
        free(enc);
        return -1;
    }
    enc->open = 1;
    /* Negative cpu-used selects the realtime speed presets (-16 fastest .. -1). */
    vpx_codec_control(&enc->codec, VP8E_SET_CPUUSED, cpu_used);
    vpx_codec_control(&enc->codec, VP8E_SET_NOISE_SENSITIVITY, 0);
    vpx_codec_control(&enc->codec, VP8E_SET_STATIC_THRESHOLD, 1);
    /* Keyframes may take at most 3x a frame's budget, so a PLI does not burst the link. */
    vpx_codec_control(&enc->codec, VP8E_SET_MAX_INTRA_BITRATE_PCT, 300);
    vpx_codec_control(&enc->codec, VP8E_SET_TOKEN_PARTITIONS,
                      threads > 1 ? VP8_TWO_TOKENPARTITION : VP8_ONE_TOKENPARTITION);
    *out = enc;
    return 0;
}

/* Encodes one I420 frame. Packets are then read with sema_vp8_enc_next. */
int sema_vp8_enc_encode(sema_vp8_enc *enc, const uint8_t *y, int y_stride, const uint8_t *u,
                        int u_stride, const uint8_t *v, int v_stride, int64_t pts_ms,
                        int force_keyframe) {
    vpx_image_t *img = &enc->image;
    memset(img, 0, sizeof(*img));
    img->fmt = VPX_IMG_FMT_I420;
    img->w = img->d_w = enc->cfg.g_w;
    img->h = img->d_h = enc->cfg.g_h;
    img->x_chroma_shift = 1;
    img->y_chroma_shift = 1;
    img->bps = 12;
    img->planes[VPX_PLANE_Y] = (unsigned char *)y;
    img->planes[VPX_PLANE_U] = (unsigned char *)u;
    img->planes[VPX_PLANE_V] = (unsigned char *)v;
    img->stride[VPX_PLANE_Y] = y_stride;
    img->stride[VPX_PLANE_U] = u_stride;
    img->stride[VPX_PLANE_V] = v_stride;
    vpx_enc_frame_flags_t flags = force_keyframe ? VPX_EFLAG_FORCE_KF : 0;
    enc->iter = NULL;
    if (vpx_codec_encode(&enc->codec, img, pts_ms, enc->duration_ms, flags, VPX_DL_REALTIME) !=
        VPX_CODEC_OK) {
        set_error(enc->error, "vpx_codec_encode", &enc->codec);
        return -1;
    }
    return 0;
}

/* The next compressed packet of the last encode: 1 with a packet, 0 when there are no more. */
int sema_vp8_enc_next(sema_vp8_enc *enc, const uint8_t **data, size_t *len, int *keyframe,
                      int64_t *pts_ms) {
    const vpx_codec_cx_pkt_t *pkt;
    while ((pkt = vpx_codec_get_cx_data(&enc->codec, &enc->iter)) != NULL) {
        if (pkt->kind != VPX_CODEC_CX_FRAME_PKT) continue;
        *data = (const uint8_t *)pkt->data.frame.buf;
        *len = pkt->data.frame.sz;
        *keyframe = (pkt->data.frame.flags & VPX_FRAME_IS_KEY) != 0;
        *pts_ms = pkt->data.frame.pts;
        return 1;
    }
    return 0;
}

int sema_vp8_enc_set_bitrate(sema_vp8_enc *enc, unsigned bitrate_kbps) {
    enc->cfg.rc_target_bitrate = bitrate_kbps;
    if (vpx_codec_enc_config_set(&enc->codec, &enc->cfg) != VPX_CODEC_OK) {
        set_error(enc->error, "vpx_codec_enc_config_set", &enc->codec);
        return -1;
    }
    return 0;
}

const char *sema_vp8_enc_error(const sema_vp8_enc *enc) { return enc->error; }

void sema_vp8_enc_free(sema_vp8_enc *enc) {
    if (!enc) return;
    if (enc->open) vpx_codec_destroy(&enc->codec);
    free(enc);
}

int sema_vp8_dec_new(sema_vp8_dec **out, unsigned threads, char *error_out) {
    *out = NULL;
    sema_vp8_dec *dec = calloc(1, sizeof(sema_vp8_dec));
    if (!dec) {
        snprintf(error_out, 256, "out of memory");
        return -1;
    }
    vpx_codec_dec_cfg_t cfg;
    memset(&cfg, 0, sizeof(cfg));
    cfg.threads = threads;
    if (vpx_codec_dec_init(&dec->codec, vpx_codec_vp8_dx(), &cfg, 0) != VPX_CODEC_OK) {
        set_error(error_out, "vpx_codec_dec_init", &dec->codec);
        free(dec);
        return -1;
    }
    dec->open = 1;
    *out = dec;
    return 0;
}

int sema_vp8_dec_decode(sema_vp8_dec *dec, const uint8_t *data, size_t len) {
    dec->iter = NULL;
    if (vpx_codec_decode(&dec->codec, data, (unsigned int)len, NULL, 0) != VPX_CODEC_OK) {
        set_error(dec->error, "vpx_codec_decode", &dec->codec);
        return -1;
    }
    return 0;
}

/* The next decoded image: 1 with an image (planes valid until the next decode), 0 when none. */
int sema_vp8_dec_next(sema_vp8_dec *dec, const uint8_t **planes, int *strides, unsigned *width,
                      unsigned *height) {
    vpx_image_t *img = vpx_codec_get_frame(&dec->codec, &dec->iter);
    if (!img) return 0;
    for (int i = 0; i < 3; i++) {
        planes[i] = img->planes[i];
        strides[i] = img->stride[i];
    }
    *width = img->d_w;
    *height = img->d_h;
    return 1;
}

const char *sema_vp8_dec_error(const sema_vp8_dec *dec) { return dec->error; }

void sema_vp8_dec_free(sema_vp8_dec *dec) {
    if (!dec) return;
    if (dec->open) vpx_codec_destroy(&dec->codec);
    free(dec);
}
