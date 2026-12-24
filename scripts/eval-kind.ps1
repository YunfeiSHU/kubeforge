param([switch]$CheckOnly, [int]$Repeat=3, [string]$Output="bin/eval-report")
$ErrorActionPreference="Stop"
$root=(Resolve-Path (Join-Path $PSScriptRoot '..')).Path
Push-Location $root
$name="kf-"+[guid]::NewGuid().ToString("N").Substring(0,12)
$config=Join-Path $root "bin/$name.kubeconfig"
try {
    if ($Repeat -lt 1) { throw "Repeat must be positive" }
    New-Item -ItemType Directory -Force bin | Out-Null
    if (!$CheckOnly) {
        go build -buildvcs=true -o bin/kubeforge-eval.exe ./cmd/eval
        if ($LASTEXITCODE) { throw "eval build failed" }
    }
    kind create cluster --name $name --kubeconfig $config --wait 120s
    if ($LASTEXITCODE) { throw "Kind creation failed" }
    kubectl --kubeconfig $config --context "kind-$name" get node "$name-control-plane"
    if ($LASTEXITCODE) { throw "Kind identity check failed" }
    if (!$CheckOnly) {
        kind get kubeconfig --name $name | & ./bin/kubeforge-eval.exe --kind-export-stdin --context "kind-$name" --kubeconfig $config --repeat $Repeat --output-json "$Output.json" --output-md "$Output.md"
        if ($LASTEXITCODE) { throw "Evaluation failed. Review $Output.json" }
    }
} finally {
    try {
        if (Test-Path -LiteralPath $config) {
            kind delete cluster --name $name --kubeconfig $config
            if ($LASTEXITCODE) { throw "Cleanup failed for $name" }
            if (Test-Path -LiteralPath $config) { Remove-Item -LiteralPath $config }
        }
    } finally { Pop-Location }
}
