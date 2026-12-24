# syntax=docker/dockerfile:1

FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1

WORKDIR /app

RUN useradd --system --uid 10001 --create-home appuser

COPY websocket_mini.py voice_backend.py /app/

USER appuser

EXPOSE 9100

HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
  CMD ["python3", "-c", "import socket, sys; s = socket.create_connection(('127.0.0.1', 9100), 2); s.close()"]

ENTRYPOINT ["python3", "/app/voice_backend.py"]
