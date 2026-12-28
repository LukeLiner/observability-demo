#!/bin/sh
# Interactive NDJSON diagnostic: respond to requestRuntimePreferences and run a
# full session/create -> subscribe -> send to see where the turn hangs.
set -u
ZCODE=/var/lib/grafana/zcode/zcode
DIR=/tmp/zcode-diag
WS=/tmp/zcode-ws
mkdir -p "$DIR" "$WS"

cat > "$DIR/builtin.json" <<'EOF'
{"schemaVersion":1,"revision":0,"config":{"providerConfigRules":{"templateRules":[],"providerRules":[]},"modelConfigRules":{"modelRules":[],"modelApiRules":[],"providerSiteRules":[],"templateModelRules":[],"builtinProviderModelRules":[]}}}
EOF

cat > "$DIR/personal.json" <<EOF
{"schemaVersion":1,"config":{"providerConfigRules":{"providerRules":[{"providerId":"deepseek","providerName":"deepseek","enabled":true,"config":{"group":"standard-personal","access":{"type":"api-key","apiKey":"${PROVIDER_API_KEY}"},"api":{"type":"openai-chat-completions","baseUrl":"https://api.deepseek.com/v1"},"personalModelIds":["deepseek-v4-pro"],"modelOrder":["deepseek-v4-pro"]}}]},"modelConfigRules":{"providerModelRules":[{"providerId":"deepseek","modelId":"deepseek-v4-pro","config":{"enabled":true,"properties":{"requiresMfjsToolSchema":false,"contextWindow":128000,"inputFormat":{"supportsText":true,"supportsImage":false,"supportsVideo":false,"supportsAudio":false,"supportsPdf":false},"outputFormat":{"supportsText":true},"supportsToolCall":true,"supportsJsonSchemaOutput":true,"supportsNativeWebSearch":false,"supportsMidConversationSystem":false},"optionSpecs":{"maxOutputTokens":{"max":8192,"map":"{'max_tokens': maxOutputTokens}"},"reasoningLevel":{"values":["disabled","enabled"],"map":"{}"}}}}],"manualProviderModelRules":[]},"defaultModelSelection":{"providerId":"deepseek","modelId":"deepseek-v4-pro"}}}
EOF

export ZCODE_BUILTIN_PROVIDER_CONFIG_FILE="$DIR/builtin.json"
export ZCODE_PERSONAL_PROVIDER_CONFIG_FILE="$DIR/personal.json"

cat > "$DIR/drive.mjs" <<'EOF'
import { spawn } from "node:child_process";
import readline from "node:readline";

const child = spawn("/var/lib/grafana/zcode/zcode", ["agent-server"], {
  env: process.env,
  stdio: ["pipe", "pipe", "pipe"],
});
let nextId = 1;
function send(obj) {
  const line = JSON.stringify(obj);
  child.stdin.write(line + "\n");
  console.log(">>> " + line);
}
const rl = readline.createInterface({ input: child.stdout });
rl.on("line", (line) => {
  let msg;
  try { msg = JSON.parse(line); } catch { console.log("<<< (raw) " + line); return; }
  console.log("<<< " + line);
  if (msg.method === "session/requestRuntimePreferences") {
    const res = {
      id: msg.id,
      result: {
        nativeSearchEnhancementsEnabled: false,
        memoryEnabled: false,
        askUserQuestionAutoResolutionEnabled: false,
        modelContextBudgetStrategy: "preflight-v1",
      },
    };
    child.stdin.write(JSON.stringify(res) + "\n");
    console.log(">>> " + JSON.stringify(res));
  } else if (msg.id === "create" && msg.result && msg.result.session && msg.result.session.sessionId) {
    const sid = msg.result.session.sessionId;
    const avail = msg.result.settings && msg.result.settings.model ? JSON.stringify(msg.result.settings.model.available) : "n/a";
    console.log("=== got sessionId " + sid + " model.available=" + avail + " ===");
    send({ id: "sub", method: "session/subscribe", params: { sessionId: sid, deliveryKind: "desktop-continuous" } });
    setTimeout(() => {
      send({ id: "send", method: "session/send", params: { sessionId: sid, content: "Reply with exactly the single word: pong" } });
    }, 1000);
  } else if (msg.method === "session/event") {
    // keep listening
  }
});
child.stderr.on("data", (d) => process.stderr.write("[stderr] " + d));
child.on("close", (code) => { console.log("=== child closed code=" + code + " ==="); process.exit(0); });

send({ id: "create", method: "session/create", params: { workspace: { workspacePath: "/tmp/zcode-ws", workspaceKey: "/tmp/zcode-ws" }, mode: "auto", mcpServers: [{ name: "grafana", type: "sse", url: "http://localhost:8000/sse", headers: [] }] } });

setTimeout(() => { console.log("=== timeout 90s, killing ==="); child.kill("SIGKILL"); process.exit(2); }, 90000);
EOF

export LD_LIBRARY_PATH="/var/lib/grafana/zcode:${LD_LIBRARY_PATH:-}"
/var/lib/grafana/zcode/node "$DIR/drive.mjs"
