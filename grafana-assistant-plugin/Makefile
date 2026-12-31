PLUGIN_ID := zicode-grafana-assistant-app
EXE := gpx_zicode_grafana_assistant_app

# 自动探测 go（本机可能不在 PATH，例如装在 /usr/local/go/bin/go）
GO ?= $(shell command -v go 2>/dev/null || echo /usr/local/go/bin/go)

# ---- zcode runtime ----
# node / zcode.cjs / provider 是 ZCode 上游构建产物，由 ZCODE_DIST 提供；
# libstdc++.so.6 与 wrapper 由 `zcode-runtime` target 生成，修复 node 在 grafana
# Alpine 容器中缺 libstdc++.so.6 导致启动失败的问题（见 ARCHITECTURE.md 阶段 3 坑 #4）。
ZCODE_DIST ?= /tmp/zcode-deploy/zcode
ZCODE_RUNTIME_DIR := zcode-runtime
ALPINE_REPO ?= https://dl-cdn.alpinelinux.org/alpine/v3.20/main/x86_64
LIBCXX_PKG ?= libstdc++-13.2.1_git20240309-r1.apk
# grafana/grafana 13.4.0（Alpine）镜像连 libgcc_s.so.1 也不带（11.4.0 自带），
# node 动态依赖它，必须与 libstdc++ 一起放进运行时目录（见 ARCHITECTURE.md 阶段 3 坑 #4）。
LIBGCC_PKG ?= libgcc-13.2.1_git20240309-r1.apk

# ---- gcx runtime ----
# gcx 是 Grafana 官方 CLI（静态二进制，可直接在 grafana Alpine 镜像里运行）。
# 固定版本与校验和来自 https://github.com/grafana/gcx/releases ；升级时两者一起改。
GCX_VERSION ?= 1.12.0
GCX_SHA256 ?= dd994919ddfb39d784ff24dcda21c003e94760a70576992e7574a47582eb340c
GCX_URL ?= https://github.com/grafana/gcx/releases/download/v$(GCX_VERSION)/gcx_$(GCX_VERSION)_linux_amd64.tar.gz
GCX_RUNTIME_DIR := zcode-runtime

.PHONY: backend frontend build clean test zcode-runtime gcx-runtime

## Build the Go backend plugin binary (Grafana gRPC plugin).
## CGO_ENABLED=0 produces a statically-linked ELF that runs on Alpine/musl
## (the official grafana/grafana image), avoiding glibc/libresolv dependencies.
## NOTE: Grafana appends the platform suffix "_linux_amd64" to the executable
## declared in plugin.json, so the output filename must carry that suffix.
backend:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -o dist/$(EXE)_linux_amd64 ./pkg

## Build the React frontend bundle
frontend:
	npm run build

## Run Go unit tests
test:
	$(GO) test ./pkg/...
	node --test deploy/gcx-mcp.test.cjs

## Build everything (frontend first: webpack cleans dist, then backend binary is added)
build: frontend backend

clean:
	rm -rf dist

## 组装 zcode 运行时目录：node + zcode.cjs + provider + libstdc++/libgcc + wrapper
zcode-runtime:
	@test -f "$(ZCODE_DIST)/node" || { echo "!! 找不到 $(ZCODE_DIST)/node，请设置 ZCODE_DIST 指向 ZCode 构建产物目录"; exit 1; }
	mkdir -p $(ZCODE_RUNTIME_DIR)/provider
	cp "$(ZCODE_DIST)/node" "$(ZCODE_DIST)/zcode.cjs" $(ZCODE_RUNTIME_DIR)/
	cp -r "$(ZCODE_DIST)/provider/." $(ZCODE_RUNTIME_DIR)/provider/
	mkdir -p .cache
	cd .cache && curl -sSL -o $(LIBCXX_PKG) $(ALPINE_REPO)/$(LIBCXX_PKG) && \
		tar -xzf $(LIBCXX_PKG) usr/lib/libstdc++.so.6.0.32 && \
		cp usr/lib/libstdc++.so.6.0.32 ../$(ZCODE_RUNTIME_DIR)/libstdc++.so.6
	cd .cache && curl -sSL -o $(LIBGCC_PKG) $(ALPINE_REPO)/$(LIBGCC_PKG) && \
		tar -xzf $(LIBGCC_PKG) usr/lib/libgcc_s.so.1 && \
		cp usr/lib/libgcc_s.so.1 ../$(ZCODE_RUNTIME_DIR)/libgcc_s.so.1
	cp deploy/zcode-wrapper.sh $(ZCODE_RUNTIME_DIR)/zcode
	chmod +x $(ZCODE_RUNTIME_DIR)/zcode
	@echo "==> zcode runtime ready: $(ZCODE_RUNTIME_DIR)/"

## 下载 gcx（校验 SHA-256）并把只读 MCP 包装脚本放进 zcode 运行时目录
gcx-runtime:
	mkdir -p .cache $(GCX_RUNTIME_DIR)
	cd .cache && \
		if [ ! -f gcx_$(GCX_VERSION)_linux_amd64.tar.gz ]; then curl -sSL -o gcx_$(GCX_VERSION)_linux_amd64.tar.gz $(GCX_URL); fi && \
		echo "$(GCX_SHA256)  gcx_$(GCX_VERSION)_linux_amd64.tar.gz" | sha256sum -c - && \
		tar -xzf gcx_$(GCX_VERSION)_linux_amd64.tar.gz gcx
	cp .cache/gcx $(GCX_RUNTIME_DIR)/gcx
	chmod +x $(GCX_RUNTIME_DIR)/gcx
	cp deploy/gcx-mcp.cjs $(GCX_RUNTIME_DIR)/gcx-mcp.cjs
	cp deploy/gcx-mcp.sh $(GCX_RUNTIME_DIR)/gcx-mcp
	chmod +x $(GCX_RUNTIME_DIR)/gcx-mcp
	@echo "==> gcx runtime ready: $(GCX_RUNTIME_DIR)/gcx ($(GCX_VERSION))"

# Build a portable bundle from the current dist/ and runtime. Allowlist contents
# explicitly so local credentials, logs and generated files never travel with it.
.PHONY: bundle
bundle:
	tar -czf zcode-grafana-assistant-linux-amd64.tar.gz INTEGRATION.md \
		deploy/deploy.sh deploy/01-plugin-provisioning.yaml deploy/02-grafana-deployment-patch.yaml \
		dist/plugin.json dist/module.js dist/module.js.LICENSE.txt dist/img/logo.svg dist/$(EXE)_linux_amd64 \
		zcode-runtime/node zcode-runtime/zcode zcode-runtime/zcode.cjs zcode-runtime/provider/zcode-builtin.json \
		zcode-runtime/libstdc++.so.6 zcode-runtime/libgcc_s.so.1 zcode-runtime/gcx zcode-runtime/gcx-mcp zcode-runtime/gcx-mcp.cjs
