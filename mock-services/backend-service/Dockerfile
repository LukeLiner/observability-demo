FROM node:20-alpine

ENV NODE_ENV=production \
    OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector.lgtm.svc.cluster.local:4317 \
    OTEL_EXPORTER_OTLP_PROTOCOL=grpc \
    OTEL_SERVICE_NAME=backend-service \
    OTEL_PROPAGATORS=tracecontext,baggage \
    PORT=3000

WORKDIR /app
COPY package.json ./
RUN npm install --omit=dev --no-audit --no-fund
COPY server.js ./

EXPOSE 3000
CMD ["node", "server.js"]
