# Build image for the reference LiveForgeInstance operator:
#   docker build -t registry.example.com/liveforge-operator:v0.1.0 examples/kubernetes/operator
# The container runs as uid 10001, reads the in-cluster service account token,
# and needs no writable filesystem beyond /tmp.
FROM python:3.12-slim

RUN useradd --system --uid 10001 --create-home appuser

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1

WORKDIR /app
COPY liveforge_operator.py /app/liveforge_operator.py
USER appuser

ENTRYPOINT ["python3", "/app/liveforge_operator.py"]
