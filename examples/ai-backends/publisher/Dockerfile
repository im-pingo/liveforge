# syntax=docker/dockerfile:1

# Sample publisher for the local AI demo stack: a small Debian image with the
# ffmpeg CLI only. The compose service overrides the entrypoint and pushes a
# synthetic H.264/AAC test signal to the liveforge RTMP listener so the
# analysis, transcript, moderation and console AI workspace have live input.
FROM debian:bookworm-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ffmpeg \
    && rm -rf /var/lib/apt/lists/*

ENTRYPOINT ["ffmpeg"]
