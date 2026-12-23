param(
    [string]$BaseUrl = "http://127.0.0.1:8080"
)

$ErrorActionPreference = "Stop"

function Step($title) {
    Write-Host "`n=== $title ===" -ForegroundColor Cyan
}

# 1. Health Check
Step "1. Health Check"
$health = Invoke-RestMethod "$BaseUrl/api/v1/health"
Write-Host ($health | ConvertTo-Json -Compress) -ForegroundColor Green

# 2. Knowledge Base (RAG) CRUD + Search
Step "2. Knowledge Base (RAG) Create & Search"
$docBody = @{
    title    = "测试团队微服务规范"
    category = "manifest"
    tags     = "platform,labels,security"
    content  = "所有微服务 Deployment 必须带有 metadata.labels.team=platform，且禁止使用 NodePort。"
} | ConvertTo-Json
$doc = Invoke-RestMethod -Method Post -Uri "$BaseUrl/api/v1/knowledge" -ContentType "application/json; charset=utf-8" -Body ([System.Text.Encoding]::UTF8.GetBytes($docBody))
Write-Host "Created Knowledge Doc: $($doc.id)" -ForegroundColor Green

$searchBody = @{ query = "微服务 team platform NodePort 规范"; top_k = 2 } | ConvertTo-Json
$hits = Invoke-RestMethod -Method Post -Uri "$BaseUrl/api/v1/knowledge/search" -ContentType "application/json; charset=utf-8" -Body ([System.Text.Encoding]::UTF8.GetBytes($searchBody))
Write-Host "RAG Hits: $($hits.hits.Count) (top: $($hits.hits[0].title), score=$($hits.hits[0].score))" -ForegroundColor Green

# 3. Custom Policy Engine + Static Manifest Validation
Step "3. Custom Policy Engine & Manifest Guardrail Validation"
$policyBody = @{
    name         = "smoke-require-team-label"
    rule_type    = "require_label"
    severity     = "ERROR"
    config_value = "team"
    description  = "Smoke test policy requiring team label"
} | ConvertTo-Json
$policy = Invoke-RestMethod -Method Post -Uri "$BaseUrl/api/v1/policies" -ContentType "application/json; charset=utf-8" -Body ([System.Text.Encoding]::UTF8.GetBytes($policyBody))
Write-Host "Created Policy: $($policy.name) ($($policy.id))" -ForegroundColor Green

$unsafeYaml = @"
apiVersion: apps/v1
kind: Deployment
metadata:
  name: unsafe-demo
spec:
  replicas: 1
  template:
    spec:
      containers:
        - name: app
          image: nginx:latest
          securityContext:
            privileged: true
---
apiVersion: v1
kind: Service
metadata:
  name: unsafe-svc
spec:
  type: NodePort
  ports:
    - port: 80
"@
$valBody = @{ manifest_yaml = $unsafeYaml } | ConvertTo-Json
$valRes = Invoke-RestMethod -Method Post -Uri "$BaseUrl/api/v1/manifests/validate" -ContentType "application/json; charset=utf-8" -Body ([System.Text.Encoding]::UTF8.GetBytes($valBody))
Write-Host "Unsafe YAML valid=$($valRes.valid), findings=$($valRes.findings.Count)" -ForegroundColor Yellow
foreach ($f in $valRes.findings) {
    Write-Host "  [$($f.severity)] $($f.rule) ($($f.resource)): $($f.message)"
}

# 4. Session Create + Live Mode Switch (PATCH)
Step "4. Session Create & Live PATCH Mode Switch"
$sess = Invoke-RestMethod -Method Post -Uri "$BaseUrl/api/v1/sessions" -ContentType "application/json" -Body '{"title":"Smoke Test Session","mode":"auto"}'
Write-Host "Created Session: $($sess.id) mode=$($sess.mode)" -ForegroundColor Green
$updatedSess = Invoke-RestMethod -Method Patch -Uri "$BaseUrl/api/v1/sessions/$($sess.id)" -ContentType "application/json" -Body '{"mode":"operator"}'
Write-Host "Switched Mode via PATCH: mode=$($updatedSess.mode)" -ForegroundColor Green

# 5. Agent Eval Benchmark Suite (5 Cases)
Step "5. Run Full 5-Case Agent Eval Suite"
$evalRes = Invoke-RestMethod -Method Post -Uri "$BaseUrl/api/v1/evals/run"
Write-Host "Eval PassRate=$($evalRes.pass_rate)% ($($evalRes.passed_cases)/$($evalRes.total_cases)) in $($evalRes.total_ms)ms" -ForegroundColor Green
foreach ($c in $evalRes.cases) {
    Write-Host "  [pass=$($c.passed)] $($c.id) ($($c.duration_ms)ms): $($c.detail)"
}

# 6. MCP HTTP JSON-RPC 2.0 Test
Step "6. MCP HTTP Endpoint (POST /mcp)"
$mcpInit = Invoke-RestMethod -Method Post -Uri "$BaseUrl/mcp" -ContentType "application/json" -Body '{"jsonrpc":"2.0","id":1,"method":"initialize"}'
Write-Host "MCP Server: $($mcpInit.result.serverInfo.name) v$($mcpInit.result.serverInfo.version) (proto=$($mcpInit.result.protocolVersion))" -ForegroundColor Green
$mcpTools = Invoke-RestMethod -Method Post -Uri "$BaseUrl/mcp" -ContentType "application/json" -Body '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'
Write-Host "MCP Exposed Tools Count: $($mcpTools.result.tools.Count)" -ForegroundColor Green

# 7. MCP Stdio Binary Test
Step "7. MCP Stdio Binary (bin\kubeforge-mcp.exe)"
if (Test-Path ".\bin\kubeforge-mcp.exe") {
    $stdioOut = '{"jsonrpc":"2.0","id":1,"method":"initialize"}' | .\bin\kubeforge-mcp.exe
    Write-Host "MCP Stdio Response: $stdioOut" -ForegroundColor Green
} else {
    Write-Host "Skipped: bin\kubeforge-mcp.exe not built yet" -ForegroundColor Yellow
}

# Cleanup temporary smoke data
Step "8. Cleanup Smoke Test Data"
Invoke-RestMethod -Method Delete -Uri "$BaseUrl/api/v1/knowledge/$($doc.id)" | Out-Null
Invoke-RestMethod -Method Delete -Uri "$BaseUrl/api/v1/policies/$($policy.id)" | Out-Null
Invoke-RestMethod -Method Delete -Uri "$BaseUrl/api/v1/sessions/$($sess.id)" | Out-Null
Write-Host "Cleanup complete! All E2E smoke checks finished." -ForegroundColor Green
