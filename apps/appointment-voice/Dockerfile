FROM pytorch/pytorch:2.4.1-cuda12.4-cudnn9-runtime
ARG PERSONAPLEX_COMMIT=3428dfd95309a7f3c84fd93259ded0f810d1ff91
RUN apt-get update && apt-get install -y --no-install-recommends git libopus-dev libportaudio2 && rm -rf /var/lib/apt/lists/*
RUN git clone https://github.com/NVIDIA/personaplex.git /src/personaplex && \
    git -C /src/personaplex checkout --detach "$PERSONAPLEX_COMMIT" && \
    python -m pip install --no-cache-dir /src/personaplex/moshi
WORKDIR /app
COPY serve-voice.sh /app/
COPY ready/ /app/ready/
EXPOSE 8998
CMD ["/bin/sh", "/app/serve-voice.sh"]
