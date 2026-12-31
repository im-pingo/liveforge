FROM python:3.12-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ffmpeg \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --create-home appuser

WORKDIR /app
COPY reframe_backend.py /app/reframe_backend.py
USER appuser

ENTRYPOINT ["python3", "/app/reframe_backend.py"]
