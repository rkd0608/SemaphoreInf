# Appointment voice agent

A bicycle repair shop receptionist for the Semafore customer test. PersonaPlex handles the live
conversation and can discuss available times. The caller confirms on the booking desk. SQLite is
the source of truth for the demo calendar. Confirmation is idempotent and competing callers cannot
book the same slot. A caller can cancel using the confirmation code. The included times are simulated
and there is no external calendar integration. For another schedule, point `BOOKING_SCHEDULE_FILE`
at a JSON object with stable slot IDs and date, time, and timezone labels.

## Local booking desk

Create a Python 3.11 virtual environment, install `requirements.txt`, and run `python booking.py`.
Open <http://127.0.0.1:8092>. The desk works on its own. It binds to loopback and stores bookings in
`appointments.sqlite3`. Set `BOOKING_DB` to choose a different database.

## Host the booking desk

The model and calendar have different lifecycles. Sema runs the GPU voice container from
`Dockerfile` and `app.json`. The booking desk runs as a small web service on a host with persistent
disk, so a GPU recycle does not reset the calendar. `Dockerfile.booking` builds NVIDIA’s browser
client from the same source commit and includes it in the desk image. The browser uses the desk’s
same-origin WebSocket. The desk forwards audio to Sema with a fresh grant.

The supplied Compose configuration runs a single desk behind a TLS reverse proxy, with a persistent
SQLite volume and a cap on simultaneous calls. Point the DNS for `BOOKING_HOST` at that host.
Provide a randomly generated `BOOKING_ACCESS_CODE` of at least 24 characters, and set
`VOICE_WS`, `SEMA_API_ORIGIN`, `SEMA_ORG`, `SEMA_APP`, and an app-scoped `SEMA_API_KEY` through the
host environment. Use separate access codes and credentials for each trial environment. The Sema key
stays in the booking service. A signed HTTPS-only cookie protects the desk and voice routes. Run
`docker compose up -d --build` on the authorized desk host and open its HTTPS URL.

To supply a different schedule in Compose, mount the schedule file read-only into the desk
container and set `BOOKING_SCHEDULE_FILE` to that path. Reuse the same slot IDs for the same physical
appointments. Keep a single desk instance on a local persistent volume and back up that volume.
The public URL currently expects an invitation access code and has no external booking provider.

## Add live voice

The GPU image uses NVIDIA's upstream PersonaPlex server at the revision in the Dockerfile. Obtain
the gated weights from the [official model repository](https://huggingface.co/nvidia/personaplex-7b-v1)
in an environment with sufficient disk space. Accept the model terms and keep download credentials
in that environment. Use one recorded model revision. Unpack the official voice archive as trusted
input, outside the model server. Place the three model/tokenizer files from `serve-voice.sh` and
the extracted `voices/` directory into the weights folder. For local mode, build NVIDIA’s pinned
browser client or use its supplied browser bundle, and keep that directory separate from weights.

- **Direct arm.** On a CUDA GPU host, build the image, mount that folder read-only at
  `/semaphore/artifacts`, and expose port 8998 to the authorized client. Start the local desk with
  `VOICE_WS=ws://127.0.0.1:8998/api/chat VOICE_UI_DIR=/absolute/path/to/dist python booking.py`
  when the port is local or securely forwarded. Open the voice call from the desk.
- **Sema arm.** Use the same image and weights. Stage the verified files under `./weights` or use
  the supported pinned artifact delivery path, then deploy the supplied `app.json` on approved
  GPU placement. The first pass uses one concurrent call per replica. Start the local desk with
  `VOICE_WS` set to the app's `wss://…/v1/apps/appointment-voice/sessions` endpoint,
  `VOICE_UI_DIR` set to the extracted browser bundle, plus `SEMA_API_ORIGIN`, `SEMA_ORG`,
  `SEMA_APP`, and an app-scoped `SEMA_API_KEY` in its process environment. The desk mints one
  grant per call and sends it upstream as a header. Audio and text frames pass through unchanged.
  Record the image digest and the SHA-256 of each weight file for both arms.

The voice backend warms before the root health response becomes available. The desk sets an
appointment role prompt with the available times at call start. A time is rechecked when the
caller confirms, since another caller can book it during a conversation. Spoken replies never
create bookings. The caller sees the authoritative confirmation code on the desk.

## Qualification and competitor run

First verify one model call with a headset, then run the same scripted recordings against direct
hosting, Sema, and a Modal WebSocket arm. Use the same GPU class, model image, weights, client
location, voice preset, call inputs, and an equivalent warm-replica policy. Record the differences
in provider setup and any unmatched topology. No provider launch follows from this local package.

| Case | What to measure |
| --- | --- |
| Fresh deploy and warm call | Time to first useful audio, first booking, and manual steps |
| Conversation with overlap | Audible response onset, overlap behavior, interruption-to-silence, p95 playback gaps, and booking accuracy |
| Slot race | Exactly one confirmation for two callers selecting the same time. A rejected request may refresh and choose another time |
| Idle then burst | Successful calls, wait or refusal outcomes, and GPU time per useful call-minute |
| Worker loss | Affected calls, time to reconnect and hear useful audio, and surviving bookings |
| Completed call | Usage matched to the call and verified worker release. Include idle and provider costs when reporting cost |

Real PersonaPlex audio, hardware sizing and GPU deployment still need an authorized GPU trial.
The local integration check runs with `python -m unittest -v test_booking` and uses a simulated
provider for the Sema grant and audio-frame exchange.
