# syntax=docker/dockerfile:1

# Optional derivative of the stock LiveForge image with the ffmpeg CLI
# installed. JPEG analysis frames (analyze format: jpeg) and snapshot capture
# spawn ffmpeg; the stock runtime image ships only the FFmpeg shared libraries.
#
# Build the stock image first, then this one:
#   docker compose build liveforge
#   docker build -f liveforge.Dockerfile -t liveforge:ffmpeg-local .
# Then run the stack with:
#   LIVEFORGE_IMAGE=liveforge:ffmpeg-local docker compose up -d

ARG LIVEFORGE_IMAGE=liveforge:local
FROM ${LIVEFORGE_IMAGE}

USER root

RUN apt-get update \
    && apt-get install -y --no-install-recommends ffmpeg \
    && rm -rf /var/lib/apt/lists/*
