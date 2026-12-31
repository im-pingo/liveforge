# syntax=docker/dockerfile:1

FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1

WORKDIR /app

RUN useradd --system --uid 10001 --create-home appuser

COPY chat_bot.py /app/chat_bot.py

USER appuser

EXPOSE 9400

HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
  CMD ["python3", "-c", "import os, sys, urllib.request; port = os.environ.get('CHATBOT_PORT', '9400'); sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:' + port + '/healthz', timeout=2).status == 200 else 1)"]

ENTRYPOINT ["python3", "/app/chat_bot.py"]
