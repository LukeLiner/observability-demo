'use strict';

// OTel SDK must be started before loading express so HTTP auto-instrumentation
// can patch the modules and propagate W3C traceparent end-to-end.
const { trace, metrics } = require('@opentelemetry/api');
const { logs } = require('@opentelemetry/api-logs');
const { NodeSDK } = require('@opentelemetry/sdk-node');
const { getNodeAutoInstrumentations } = require('@opentelemetry/auto-instrumentations-node');
const { OTLPTraceExporter } = require('@opentelemetry/exporter-trace-otlp-grpc');
const { OTLPMetricExporter } = require('@opentelemetry/exporter-metrics-otlp-grpc');
const { OTLPLogExporter } = require('@opentelemetry/exporter-logs-otlp-grpc');
const { PeriodicExportingMetricReader } = require('@opentelemetry/sdk-metrics');
const { BatchLogRecordProcessor } = require('@opentelemetry/sdk-logs');
const { Resource } = require('@opentelemetry/resources');
const { CompositePropagator, W3CTraceContextPropagator, W3CBaggagePropagator } = require('@opentelemetry/core');

const SERVICE_NAME = process.env.OTEL_SERVICE_NAME || 'backend-service';
const OTLP_ENDPOINT = process.env.OTEL_EXPORTER_OTLP_ENDPOINT || 'http://otel-collector.lgtm.svc.cluster.local:4317';
const PORT = Number(process.env.PORT || 3000);

const resource = new Resource({
  'service.name': SERVICE_NAME,
  'deployment.environment': process.env.DEPLOYMENT_ENVIRONMENT || 'local',
  'k8s.namespace.name': process.env.POD_NAMESPACE || 'lgtm',
});

const sdk = new NodeSDK({
  resource,
  textMapPropagator: new CompositePropagator({
    propagators: [new W3CTraceContextPropagator(), new W3CBaggagePropagator()],
  }),
  traceExporter: new OTLPTraceExporter({ url: OTLP_ENDPOINT }),
  metricReader: new PeriodicExportingMetricReader({
    exporter: new OTLPMetricExporter({ url: OTLP_ENDPOINT }),
    exportIntervalMillis: 15000,
  }),
  logRecordProcessors: [
    new BatchLogRecordProcessor(new OTLPLogExporter({ url: OTLP_ENDPOINT })),
  ],
  instrumentations: [
    getNodeAutoInstrumentations({
      '@opentelemetry/instrumentation-fs': { enabled: false },
    }),
  ],
});
sdk.start();

const express = require('express');
const promClient = require('prom-client');

const otelLogger = logs.getLogger(SERVICE_NAME);
const meter = metrics.getMeter(SERVICE_NAME);
const invocations = meter.createCounter('backend_service_invocations', {
  description: 'Backend-service incoming requests',
});
const promRequests = new promClient.Counter({
  name: 'backend_service_http_requests_total',
  help: 'HTTP requests handled by backend-service',
  labelNames: ['path', 'status'],
});
promClient.collectDefaultMetrics();

const app = express();

app.get('/healthz', (_req, res) => {
  res.type('text/plain').send('ok\n');
});

app.get('/metrics', async (_req, res) => {
  res.set('Content-Type', promClient.register.contentType);
  res.end(await promClient.register.metrics());
});

app.get('/hello', (req, res) => {
  const span = trace.getActiveSpan();
  const ctx = span ? span.spanContext() : null;
  const traceId = ctx ? ctx.traceId : '00000000000000000000000000000000';
  const spanId = ctx ? ctx.spanId : '0000000000000000';

  invocations.add(1, { 'http.route': '/hello' });
  promRequests.inc({ path: '/hello', status: '200' });
  console.log(`${SERVICE_NAME} /hello trace_id=${traceId} span_id=${spanId}`);
  otelLogger.emit({
    severityNumber: 9,
    severityText: 'INFO',
    body: `${SERVICE_NAME} handled /hello`,
    attributes: { 'service.name': SERVICE_NAME, 'http.route': '/hello' },
    traceId,
    spanId,
    traceFlags: ctx ? ctx.traceFlags : 1,
  });

  res.json({
    service: SERVICE_NAME,
    trace_id: traceId,
    span_id: spanId,
    via: 'nginx-otel-gw',
    message: 'hello from backend-service',
    client_trace_parent: req.headers.traceparent || null,
  });
});

const server = app.listen(PORT, '0.0.0.0', () => {
  console.log(`${SERVICE_NAME} listening on :${PORT}, OTLP -> ${OTLP_ENDPOINT}`);
});

function shutdown() {
  server.close(() => {
    sdk.shutdown().finally(() => process.exit(0));
  });
}
process.on('SIGTERM', shutdown);
process.on('SIGINT', shutdown);
