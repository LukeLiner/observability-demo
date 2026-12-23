# nginx-otel:1.27.5 —— nginx 1.27.5 + ngx_otel_module 0.1.2（OTLP/gRPC 上报到 collector:4317）
# 用法：docker build --network=host -t nginx-otel:1.27.5 lgtm/30-nginx-otel-gw
FROM nginx:1.27.5

ARG OTEL_DEB="nginx-module-otel_1.27.5+0.1.2-1~bookworm_amd64.deb"
ARG OTEL_URL="https://nginx.org/packages/mainline/debian/pool/nginx/n/nginx-module-otel/${OTEL_DEB}"

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates libc-ares2 curl \
 && curl -fsSL "$OTEL_URL" -o /tmp/otel.deb \
 && dpkg-deb -x /tmp/otel.deb /tmp/otel \
 && cp /tmp/otel/usr/lib/nginx/modules/ngx_otel_module.so /etc/nginx/modules/ \
 && rm -rf /tmp/otel /tmp/otel.deb /var/lib/apt/lists/*
