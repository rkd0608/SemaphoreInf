"""Build-time proof that vLLM-Omni 0.32.0 and its Qwen3-TTS path import on the cu129 base."""

import importlib.metadata
import os
import sys

EXPECTED = {"vllm-omni": "0.32.0", "vllm": "0.32.0+cu129", "torch": "2.13.0+cu129"}


def fail(message: str) -> None:
    """Fail the build step."""
    sys.exit(f"check_tts: FAIL: {message}")


def main() -> None:
    """Versions, imports, the deploy config and the speech request fields the game sends."""
    for package, want in EXPECTED.items():
        got = importlib.metadata.version(package)
        if got != want:
            fail(f"{package} is {got}, expected {want}")
    import vllm_omni
    from vllm_omni.entrypoints.openai.protocol.audio import OpenAICreateSpeechRequest

    deploy = os.path.join(os.path.dirname(vllm_omni.__file__), "deploy", "qwen3_tts.yaml")
    if not os.path.isfile(deploy):
        fail(f"missing {deploy}")
    request = OpenAICreateSpeechRequest(
        model="Qwen/Qwen3-TTS-12Hz-1.7B-CustomVoice", input="hello", voice="aiden",
        language="English", instructions="Speak warmly.", response_format="pcm",
        stream=True, stream_format="audio", non_streaming_mode=False, max_new_tokens=160,
    )
    if not request.is_raw_audio_stream():
        fail("stream_format=audio is not a raw audio stream")
    import vllm_omni.entrypoints.cli.main  # the vllm-omni serve entry point

    print(f"check_tts: OK (deploy config {deploy})")


if __name__ == "__main__":
    main()
