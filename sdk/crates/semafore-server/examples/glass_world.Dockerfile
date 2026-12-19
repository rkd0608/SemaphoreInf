# The glass-to-glass probe world (examples/glass_world.rs) as a container for the local
# gateway acceptance (pkg/directory/appdir/browser_glass_test.go). Build context: sdk/.
#   docker build -f crates/semafore-server/examples/glass_world.Dockerfile -t sema-glass-world .
# libvpx is BSD-3-Clause; nothing GPL is installed in the runtime image.
FROM rust:1-bookworm AS build
RUN apt-get update && apt-get install -y --no-install-recommends libvpx-dev cmake \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY . .
RUN cargo build --release -p semafore-server --features webrtc,video --example glass_world

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends libvpx7 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /src/target/release/examples/glass_world /glass_world
ENV SEMAFORE_HOST=0.0.0.0
ENTRYPOINT ["/glass_world"]
