"""front-service mock: Flask + OpenTelemetry SDK, calls backend via nginx-otel-gw."""

import atexit
import logging
import os

import requests
from flask import Flask, Response, jsonify
from opentelemetry import metrics, propagate, trace
from opentelemetry.baggage.propagation import W3CBaggagePropagator
from opentelemetry.exporter.otlp.proto.grpc._log_exporter import OTLPLogExporter
from opentelemetry.exporter.otlp.proto.grpc.metric_exporter import OTLPMetricExporter
from opentelemetry.exporter.otlp.proto.grpc.trace_exporter import OTLPSpanExporter
from opentelemetry.instrumentation.flask import FlaskInstrumentor
from opentelemetry.instrumentation.requests import RequestsInstrumentor
from opentelemetry.propagators.composite import CompositePropagator
from opentelemetry.sdk._logs import LoggerProvider, LoggingHandler
from opentelemetry.sdk._logs.export import BatchLogRecordProcessor
from opentelemetry.sdk.metrics import MeterProvider
from opentelemetry.sdk.metrics.export import PeriodicExportingMetricReader
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import BatchSpanProcessor
from opentelemetry.trace.propagation.tracecontext import TraceContextTextMapPropagator
from prometheus_client import CONTENT_TYPE_LATEST, Counter, generate_latest

SERVICE_NAME = os.getenv("OTEL_SERVICE_NAME", "front-service")
OTLP_ENDPOINT = os.getenv(
    "OTEL_EXPORTER_OTLP_ENDPOINT", "http://otel-collector.lgtm.svc.cluster.local:4317"
)
BACKEND_URL = os.getenv(
    "BACKEND_URL", "http://nginx-otel-gw.lgtm.svc.cluster.local/backend/hello"
)
# grpc 通道只接受 host:port，去掉 http(s):// 前缀
OTLP_HOST = OTLP_ENDPOINT.removeprefix("https://").removeprefix("http://").rstrip("/")
PORT = int(os.getenv("PORT", "8080"))

resource = Resource.create(
    {
        "service.name": SERVICE_NAME,
        "deployment.environment": os.getenv("DEPLOYMENT_ENVIRONMENT", "local"),
        "k8s.namespace.name": os.getenv("POD_NAMESPACE", "lgtm"),
    }
)

# traces -> collector:4317 (OTLP/gRPC)
trace_provider = TracerProvider(resource=resource)
trace_provider.add_span_processor(
    BatchSpanProcessor(OTLPSpanExporter(endpoint=OTLP_HOST, insecure=True))
)
trace.set_tracer_provider(trace_provider)

# metrics -> collector:4317 -> collector prometheus exporter :8889
metric_reader = PeriodicExportingMetricReader(
    OTLPMetricExporter(endpoint=OTLP_HOST, insecure=True),
    export_interval_millis=15000,
)
meter_provider = MeterProvider(resource=resource, metric_readers=[metric_reader])
metrics.set_meter_provider(meter_provider)

# logs -> collector:4317 -> Loki
log_provider = LoggerProvider(resource=resource)
log_provider.add_log_record_processor(
    BatchLogRecordProcessor(OTLPLogExporter(endpoint=OTLP_HOST, insecure=True))
)
logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(message)s")
logging.getLogger().addHandler(LoggingHandler(logger_provider=log_provider))

# W3C tracecontext + baggage, matches nginx ngx_otel_module propagate
propagate.set_global_textmap(
    CompositePropagator([TraceContextTextMapPropagator(), W3CBaggagePropagator()])
)

atexit.register(lambda: (log_provider.shutdown(), meter_provider.shutdown(), trace_provider.shutdown()))

tracer = trace.get_tracer(SERVICE_NAME)
meter = metrics.get_meter(SERVICE_NAME)
invocations = meter.create_counter(
    "front_service_invocations", description="Front-service incoming requests"
)
prom_requests = Counter(
    "front_service_http_requests_total", "HTTP requests", ["path", "status"]
)

app = Flask(__name__)
FlaskInstrumentor().instrument_app(app)
RequestsInstrumentor().instrument()

logger = logging.getLogger(SERVICE_NAME)


@app.get("/healthz")
def healthz():
    return "ok\n", 200, {"Content-Type": "text/plain"}


@app.get("/metrics")
def prom_metrics():
    return Response(generate_latest(), mimetype=CONTENT_TYPE_LATEST)


@app.get("/")
@app.get("/chain")
def chain():
    invocations.add(1, {"route": "/chain"})
    with tracer.start_as_current_span("front.call_backend") as span:
        span.set_attribute("backend.url", BACKEND_URL)
        logger.info("front-service calling backend through nginx-otel-gw")
        try:
            resp = requests.get(BACKEND_URL, timeout=10)
            resp.raise_for_status()
            backend_body = resp.json()
        except Exception as exc:  # noqa: BLE001 - mock service returns error details
            logger.exception("backend call failed")
            span.record_exception(exc)
            prom_requests.labels(path="/chain", status="502").inc()
            return jsonify({"service": SERVICE_NAME, "error": str(exc)}), 502

    current = trace.get_current_span().get_span_context()
    prom_requests.labels(path="/chain", status="200").inc()
    logger.info("front-service finished chain")
    return jsonify(
        {
            "service": SERVICE_NAME,
            "trace_id": format(current.trace_id, "032x"),
            "span_id": format(current.span_id, "016x"),
            "backend": backend_body,
        }
    )


if __name__ == "__main__":
    app.run(host="0.0.0.0", port=PORT)
