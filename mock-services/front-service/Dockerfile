FROM python:3.12-slim

ENV PYTHONUNBUFFERED=1 \
    OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector.lgtm.svc.cluster.local:4317 \
    OTEL_EXPORTER_OTLP_PROTOCOL=grpc \
    OTEL_SERVICE_NAME=front-service \
    OTEL_PROPAGATORS=tracecontext,baggage \
    BACKEND_URL=http://nginx-otel-gw.lgtm.svc.cluster.local/backend/hello \
    PORT=8080

WORKDIR /app
COPY requirements.txt ./
RUN pip install --no-cache-dir -r requirements.txt
COPY app.py ./

EXPOSE 8080
CMD ["gunicorn", "-b", "0.0.0.0:8080", "-w", "1", "--threads", "4", "app:app"]
