# Haru-4B full-duplex voice fixture (Plan 31 M0 voice workload).
# vLLM-Omni runs the model; Haru's own demo server speaks the Moshi-style WebSocket protocol
# to it; session.py registers each conversation and is the only port the platform sees.
# Haru tested vLLM 0.32.0 with vLLM-Omni 0.32.0 (haru_vllm/README.md at the pinned commit).
FROM docker.io/vllm/vllm-openai@sha256:befccf0e7e4089aa23926bb6f887a85c0d46c2a99e6de5c5ffdf5cb7957c5b34
ARG HARU_COMMIT=69442f20726c72d72c43e8ed09328dfe2aec1772
RUN apt-get update && apt-get install -y --no-install-recommends git && rm -rf /var/lib/apt/lists/*
RUN python3 -m pip install --no-cache-dir vllm-omni==0.32.0 && \
    git clone https://github.com/higurashi-ai/Haru.git /src/haru && \
    git -C /src/haru checkout --detach "$HARU_COMMIT" && \
    python3 -m pip install --no-cache-dir /src/haru/haru /src/haru/haru_vllm
WORKDIR /app
COPY serve-haru.sh session.py /app/
EXPOSE 8080
ENTRYPOINT []
CMD ["/bin/sh", "/app/serve-haru.sh"]
