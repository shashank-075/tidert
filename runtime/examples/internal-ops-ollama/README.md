# Internal Ops Assistant (Local Ollama + SQLite)

A 100% local TideRT example demonstrating human-in-the-loop approval gating for internal IT/finance operations using **Ollama** (`qwen2.5:3b`), **SQLite**, and a Go **MCP server** — with zero cloud API keys or external databases.

```text
runtime/examples/internal-ops-ollama/
├── runtime.yaml            SQLite + local public API + MCP worker pool
├── ops-assistant/app.yaml  Agent configured for Ollama (qwen2.5:3b) + approve gating
└── ops-mcp/main.go         Go MCP server exposing list_invoices & approve_expense
```

> **Note:** For a multi-user production product with OIDC/JWKS token exchange and `host_token` MCP forwarding, see [connect-your-product](../connect-your-product/README.md). This example keeps `auth.enabled: false` so you can run the entire lifecycle locally in under 3 minutes.

---

## Prerequisites

1. **Ollama** running locally with `qwen2.5:3b`:
   ```bash
   ollama pull qwen2.5:3b
   ollama serve
   ```
2. **TideRT binaries** built in `runtime/bin/` (from `runtime/`):
   - Linux / macOS: `make build`
   - Windows (PowerShell, Go 1.25+):
     ```powershell
     New-Item -ItemType Directory -Force bin | Out-Null
     go build -C cmd/tided -trimpath -o "$PWD\bin\tided.exe" .
     go build -C ..\clients\cli -trimpath -o "$PWD\bin\tide.exe" ./cmd/tide
     foreach ($w in @("tide-worker", "tide-worker-llm", "tide-worker-embeddings", "tide-worker-tokenizer", "tide-background")) {
         go build -trimpath -o "bin\$w.exe" "./cmd/$w"
     }
     ```

---

## Run it (< 3 minutes)

All commands below run from `runtime/`.

### Terminal 1 — Start the internal ops MCP server

```powershell
go run ./examples/internal-ops-ollama/ops-mcp
```

### Terminal 2 — Start `tided` with SQLite

```powershell
.\bin\tided.exe -config examples/internal-ops-ollama/runtime.yaml run
```

*(On Linux/macOS, use `./bin/tided` instead of `.\bin\tided.exe`.)*

### Terminal 3 — Walk through `request -> approval.requested -> human approval -> execution -> trace`

1. **Install the app and create a local API key** (once):

   ```powershell
   .\bin\tide.exe install examples/internal-ops-ollama/ops-assistant
   $KEY_OUT = .\bin\tided.exe -config examples/internal-ops-ollama/runtime.yaml key create --agent ops-assistant
   $API_KEY = ($KEY_OUT -split '\s+')[0]
   $API_KEY
   ```

2. **Request** (start the conversation and stream until `approval.requested`; read-only `list_invoices` runs automatically while sensitive `approve_expense` pauses for human sign-off):

   ```powershell
   $CONV = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8000/v1/conversations" `
     -Headers @{ Authorization = "Bearer $API_KEY"; "Runtime-User" = "ops-lead"; "X-Trace-Id" = "tr_ops_demo_001" } `
     -ContentType "application/json" `
     -Body '{"agent":"ops-assistant","message":"Check pending invoices and approve INV-1001.","wait":0}'
   $CID = $CONV.id
   curl.exe -sN "http://127.0.0.1:8000/v1/conversations/$CID/events?until=settled" `
     -H "Authorization: Bearer $API_KEY" -H "Runtime-User: ops-lead"
   ```

3. **Inspect `pending_approvals`** on the conversation:

   ```powershell
   $STATE = Invoke-RestMethod -Method Get -Uri "http://127.0.0.1:8000/v1/conversations/$CID" `
     -Headers @{ Authorization = "Bearer $API_KEY"; "Runtime-User" = "ops-lead" }
   $STATE | ConvertTo-Json -Depth 6
   $APPROVAL_ID = $STATE.pending_approvals[0].id
   ```

   `status` is `"waiting_approval"` and `pending_approvals[0]` holds the gated `mcp_ops.approve_expense` action.

4. **Human approval -> execution**:

   ```powershell
   Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8000/v1/conversations/$CID/approvals/$APPROVAL_ID" `
     -Headers @{ Authorization = "Bearer $API_KEY"; "Runtime-User" = "ops-lead"; "X-Trace-Id" = "tr_ops_demo_002" } `
     -ContentType "application/json" `
     -Body '{"decision":"approve","reason":"Verified receipt"}' | ConvertTo-Json -Depth 6

   curl.exe -sN "http://127.0.0.1:8000/v1/conversations/$CID/events?until=settled" `
     -H "Authorization: Bearer $API_KEY" -H "Runtime-User: ops-lead"
   ```

5. **Trace** (inspect the complete recorded event log & confirm `INV-1001` is now `approved`):

   ```powershell
   curl.exe -sN "http://127.0.0.1:8000/v1/conversations/$CID/events?until=now" `
     -H "Authorization: Bearer $API_KEY" -H "Runtime-User: ops-lead"
   ```

   You will see the full ordered trace:
   `turn.started -> tool.call (list_invoices) -> tool.result -> approval.requested (approve_expense) -> approval.resolved (approved) -> tool.result (approved: true) -> message -> turn.ended`.

---

### Bash (Linux / macOS) quick copy-paste

```bash
./bin/tide install examples/internal-ops-ollama/ops-assistant
API_KEY=$(./bin/tided -config examples/internal-ops-ollama/runtime.yaml key create --agent ops-assistant | head -n1)
CID=$(curl -sS http://127.0.0.1:8000/v1/conversations \
  -H "Authorization: Bearer $API_KEY" -H "Runtime-User: ops-lead" -H "X-Trace-Id: tr_ops_demo_001" \
  -H "Content-Type: application/json" \
  -d '{"agent":"ops-assistant","message":"Check pending invoices and approve INV-1001.","wait":0}' | jq -r .id)
curl -sN "http://127.0.0.1:8000/v1/conversations/$CID/events?until=settled" \
  -H "Authorization: Bearer $API_KEY" -H "Runtime-User: ops-lead"
AID=$(curl -sS "http://127.0.0.1:8000/v1/conversations/$CID" \
  -H "Authorization: Bearer $API_KEY" -H "Runtime-User: ops-lead" | jq -r '.pending_approvals[0].id')
curl -sS -X POST "http://127.0.0.1:8000/v1/conversations/$CID/approvals/$AID" \
  -H "Authorization: Bearer $API_KEY" -H "Runtime-User: ops-lead" -H "X-Trace-Id: tr_ops_demo_002" \
  -H "Content-Type: application/json" \
  -d '{"decision":"approve","reason":"Verified receipt"}'
curl -sN "http://127.0.0.1:8000/v1/conversations/$CID/events?until=settled" \
  -H "Authorization: Bearer $API_KEY" -H "Runtime-User: ops-lead"
```
