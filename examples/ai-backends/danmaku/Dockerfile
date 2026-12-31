FROM python:3.12-slim

RUN useradd --system --uid 10001 --create-home appuser

WORKDIR /app
COPY danmaku_bridge.py /app/danmaku_bridge.py
USER appuser

ENTRYPOINT ["python3", "/app/danmaku_bridge.py"]
