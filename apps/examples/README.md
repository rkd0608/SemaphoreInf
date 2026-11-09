# Black-box app specs

`qwen3_omni.json` declares the upstream container, its own bundled deployment config,
the pinned model revision, two H100s and one session per replica. The image digest is
copied from `infra/validation/pins.json`; the config path follows that source's
`docker/Dockerfile.cuda` (`/app/vllm-omni/vllm_omni/deploy/`). The command listens on
all container interfaces so a container runner can expose its port.

This is a validated configuration, **not a successful container or GPU run**. The
image, startup command, endpoint and GPU layout still need the B5 black-box proof.
`min_warm: 0` avoids requesting warm GPUs merely by loading an example.

Specs accept a maximum of 64 KiB and reject unknown fields. `path` defaults to `/`,
`sessions_per_replica` to `1`, and `recycle` to `restart_after_session` when omitted.
Other operational fields must be supplied explicitly. A CPU app uses
`"gpu": {"type": "", "count": 0}`. `env` is an optional list of `KEY=value`
entries; credential-like keys are refused and credentials belong in runtime injection.
The command is an argument array, with no shell interpolation by the spec parser.

`echo.json` embeds the CPU fixture from `../echo/server.py` and runs in a cached,
digest-pinned Python container. Its real Docker lifecycle passed locally; see
[run instructions](../echo/README.md) and [B2 evidence](../../docs/verification/black-box-app-replica.md).
A second serving-stack model example still belongs with B5's actual selected image;
the echo fixture is not a second model qualification.
