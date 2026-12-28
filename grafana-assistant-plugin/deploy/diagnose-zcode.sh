#!/bin/sh
# Diagnostic: run the ZCode agent-server directly with a generated provider
# config to see where the turn hangs (config parse error vs. model-not-found
# vs. LLM call). Run inside the grafana pod:
#   kubectl -n lgtm exec <pod> -c grafana -- env PROVIDER_API_KEY=... sh /path/diagnose-zcode.sh
set -u
ZCODE=/var/lib/grafana/zcode/zcode
DIR=/tmp/zcode-diag
WS=/tmp/zcode-ws
mkdir -p "$DIR" "$WS"

cat > "$DIR/builtin.json" <<'EOF'
{"schemaVersion":1,"revision":0,"config":{"providerConfigRules":{"templateRules":[],"providerRules":[]},"modelConfigRules":{"modelRules":[],"modelApiRules":[],"providerSiteRules":[],"templateModelRules":[],"builtinProviderModelRules":[]}}}
EOF

cat > "$DIR/personal.json" <<EOF
{"schemaVersion":1,"config":{"providerConfigRules":{"providerRules":[{"providerId":"deepseek","providerName":"deepseek","enabled":true,"config":{"group":"standard-personal","access":{"type":"api-key","apiKey":"${PROVIDER_API_KEY}"},"api":{"type":"openai-chat-completions","baseUrl":"https://api.deepseek.com/v1"},"personalModelIds":["deepseek-v4-pro"],"modelOrder":["deepseek-v4-pro"]}}]},"modelConfigRules":{"providerModelRules":[{"providerId":"deepseek","modelId":"deepseek-v4-pro","config":{"properties":{"requiresMfjsToolSchema":false,"contextWindow":128000,"inputFormat":{"supportsText":true,"supportsImage":false,"supportsVideo":false,"supportsAudio":false,"supportsPdf":false},"outputFormat":{"supportsText":true},"supportsToolCall":true,"supportsJsonSchemaOutput":true,"supportsNativeWebSearch":false,"supportsMidConversationSystem":false},"optionSpecs":{"maxOutputTokens":{"max":8192}}}}],"manualProviderModelRules":[]},"defaultModelSelection":{"providerId":"deepseek","modelId":"deepseek-v4-pro"}}}
EOF

echo "=== config files ==="
ls -l "$DIR"
echo "=== personal.json (head) ==="
head -c 600 "$DIR/personal.json"; echo

(
  printf '{"id":"1","method":"session/create","params":{"workspace":{"workspacePath":"%s","workspaceKey":"%s"},"mode":"auto","mcpServers":[]}}\n' "$WS" "$WS"
  sleep 12
) | ZCODE_BUILTIN_PROVIDER_CONFIG_FILE="$DIR/builtin.json" \
    ZCODE_PERSONAL_PROVIDER_CONFIG_FILE="$DIR/personal.json" \
    timeout 18 "$ZCODE" agent-server 2>"$DIR/stderr.log" >"$DIR/stdout.log"

echo "=== STDOUT (agent-server) ==="
cat "$DIR/stdout.log"
echo "=== STDERR (agent-server) ==="
cat "$DIR/stderr.log"
