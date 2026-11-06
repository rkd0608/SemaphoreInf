"""Installed native KV codec with tiny real CPU/CUDA storage, not a loaded serving engine."""

from types import SimpleNamespace


def check_kv_components(device: str) -> list[dict]:
    """Export committed pages, restore detached values, continue attention and reject corruption."""
    import torch
    from vllm.v1 import kv_cache_interface as native
    from vllm.v1.kv_cache_layout import KVCacheLayout
    from vllm.v1.worker.gpu_input_batch import CachedRequestState
    from vllm_omni.worker import ar_kv_codec as codec

    binding = {
        "session_id": "synthetic-component",
        "profile_sha256": "a" * 64,
        "hidden_size": 16,
        "vocab_size": 256,
        "audio_kv_dimensions": [1, 8, 2, 64, 4],
        "model_revision": "eb4141de24550a3a1a4082f718be58f46b761728",
    }
    results = []
    for layout_name, dtype in (
        ("LBHNC", torch.float32),
        ("BLNHC", torch.float32),
        ("LHBNC", torch.float32),
        ("LBNHC", torch.bfloat16),
    ):
        names = ["model.layers.0.self_attn", "model.layers.1.self_attn"]
        layout = getattr(KVCacheLayout, layout_name)
        spec = native.FullAttentionSpec(block_size=4, num_kv_heads=2, head_size=3, dtype=dtype)
        group = native.KVCacheGroupSpec(names, spec)
        strides = native.compute_layout_strides(spec, 8, 2, layout)
        size = 8 * 2 * spec.page_size_bytes
        allocation = native.KVCacheTensor(size, names, strides[0], strides[1])
        config = native.KVCacheConfig(8, [allocation], [group])
        raw = torch.empty(size, dtype=torch.int8, device=device)
        views = native.create_kv_cache_views(raw, spec, 8, layout, allocation)
        for index, view in enumerate(views):
            view.fill_(float("nan"))
            view[5] = torch.arange(48, device=device).reshape(2, 4, 6) / 10 + index
            view[2, :, :3] = torch.arange(36, device=device).reshape(2, 3, 6) / 10 + index + 1
        request = CachedRequestState(
            "component", list(range(8)), [], None, None, ([5, 2, 7],), 4, []
        )
        runner = SimpleNamespace(
            kv_cache_config=config,
            kv_caches=views,
            requests={"component": request},
            cache_config=SimpleNamespace(get_resolved_kv_cache_layout=lambda value=layout: value),
            shared_kv_cache_layers={},
            _kernel_block_sizes=[4],
        )
        plan = {
            "request_id": "component",
            "computed_tokens": 7,
            "spec": {
                "block_size": 4,
                "num_heads": 2,
                "head_size": 3,
                "dtype": str(dtype).removeprefix("torch."),
            },
            "layer_names": names,
            "block_ids": [5, 2, 7],
            "num_blocks": 8,
        }
        # The barrier/scheduler are explicit collaborators. Real copy/codec/view
        # implementations execute; no native session authority is implied here.
        if device == "cuda":
            torch.cuda.synchronize()
        image = codec.export_ar_kv_component(runner, plan, binding, require_idle=lambda: None)
        restored = codec.stage_ar_kv_restore(image, binding=binding)
        for name, view in zip(names, views, strict=True):
            host_pages = restored.layer_pages[name]
            expected = torch.cat([view[5], view[2, :, :3]], dim=1)
            logical = host_pages.permute(1, 0, 2, 3).reshape(2, -1, 6)[:, :7]
            if not torch.equal(logical, expected.cpu()) or torch.count_nonzero(host_pages[1, :, 3]):
                raise RuntimeError("native_kv_host_values_or_zero_tail_mismatch")
            # New device storage, deliberately independent of the original pool.
            target = host_pages.to(device=device, copy=True)
            next_kv = (torch.arange(12, device=device).reshape(2, 6) / 20).to(dtype)
            target[1, :, 3].copy_(next_kv)
            source_values = torch.cat([expected, next_kv[:, None, :]], dim=1)
            target_values = target.permute(1, 0, 2, 3).reshape(2, -1, 6)
            query = torch.arange(6, device=device).reshape(1, 2, 1, 3).to(dtype) / 5
            source_attention = torch.nn.functional.scaled_dot_product_attention(
                query, source_values[:, :, :3][None], source_values[:, :, 3:][None]
            )
            target_attention = torch.nn.functional.scaled_dot_product_attention(
                query, target_values[:, :, :3][None], target_values[:, :, 3:][None]
            )
            if not torch.equal(source_attention, target_attention):
                raise RuntimeError("native_kv_attention_continuation_mismatch")
            if not bool(torch.isnan(view[2, :, 3]).all() and torch.isnan(view[7]).all()):
                raise RuntimeError("native_kv_source_tail_changed")
            if target.untyped_storage()._cdata == view.untyped_storage()._cdata:
                raise RuntimeError("native_kv_target_aliases_source")
        try:
            codec.stage_ar_kv_restore(image[:-1] + bytes([image[-1] ^ 1]), binding=binding)
        except codec.KVCodecError:
            pass
        else:
            raise RuntimeError("native_kv_corruption_not_refused")
        # A finite committed row is mandatory; NaN outside it was allowed above.
        views[0][5, 0, 0, 0] = float("nan")
        try:
            codec.export_ar_kv_component(runner, plan, binding, require_idle=lambda: None)
        except codec.KVCodecError as exc:
            if str(exc) != "kv_codec_nonfinite_committed_rows":
                raise
        else:
            raise RuntimeError("native_kv_nonfinite_committed_row_not_refused")
        results.append(
            {
                "layout": layout_name,
                "dtype": str(dtype),
                "status": "pass",
                "component_bytes": len(image),
                "device": device,
                "scope": "native codec and attention on synthetic pages; no allocator activation",
            }
        )
    return results
