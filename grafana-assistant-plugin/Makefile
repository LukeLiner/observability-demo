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

.PHONY: backend frontend build clean test zcode-runtime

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
	go test ./...

## Build everything (frontend first: webpack cleans dist, then backend binary is added)
build: frontend backend

clean:
	rm -rf dist

## 组装 zcode 运行时目录：node + zcode.cjs + provider + libstdc++.so.6 + wrapper
zcode-runtime:
	@test -f "$(ZCODE_DIST)/node" || { echo "!! 找不到 $(ZCODE_DIST)/node，请设置 ZCODE_DIST 指向 ZCode 构建产物目录"; exit 1; }
	rm -rf $(ZCODE_RUNTIME_DIR)
	mkdir -p $(ZCODE_RUNTIME_DIR)/provider
	cp "$(ZCODE_DIST)/node" "$(ZCODE_DIST)/zcode.cjs" $(ZCODE_RUNTIME_DIR)/
	cp -r "$(ZCODE_DIST)/provider/." $(ZCODE_RUNTIME_DIR)/provider/
	mkdir -p .cache
	cd .cache && curl -sSL -o $(LIBCXX_PKG) $(ALPINE_REPO)/$(LIBCXX_PKG) && \
		tar -xzf $(LIBCXX_PKG) usr/lib/libstdc++.so.6.0.32 && \
		cp usr/lib/libstdc++.so.6.0.32 ../$(ZCODE_RUNTIME_DIR)/libstdc++.so.6
	cp deploy/zcode-wrapper.sh $(ZCODE_RUNTIME_DIR)/zcode
	chmod +x $(ZCODE_RUNTIME_DIR)/zcode
	cp deploy/stock-mcp.cjs $(ZCODE_RUNTIME_DIR)/stock-mcp.cjs
	cp deploy/stock-mcp.sh $(ZCODE_RUNTIME_DIR)/stock-mcp
	chmod +x $(ZCODE_RUNTIME_DIR)/stock-mcp
	@echo "==> zcode runtime ready: $(ZCODE_RUNTIME_DIR)/"
