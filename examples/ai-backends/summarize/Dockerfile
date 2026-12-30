FROM python:3.12-slim

RUN useradd --system --uid 10001 --create-home appuser

WORKDIR /app
COPY summarize_backend.py /app/summarize_backend.py
USER appuser

ENTRYPOINT ["python3", "/app/summarize_backend.py"]
