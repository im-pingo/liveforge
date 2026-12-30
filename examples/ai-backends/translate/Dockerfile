FROM python:3.12-slim

RUN useradd --system --uid 10001 --create-home appuser

WORKDIR /app
COPY translate_subtitles.py /app/translate_subtitles.py
USER appuser

ENTRYPOINT ["python3", "/app/translate_subtitles.py"]
