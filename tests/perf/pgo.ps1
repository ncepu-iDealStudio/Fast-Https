[CmdletBinding()]
param(
    [string]$OutputDir = ".perf",
    [int]$DurationSeconds = 10,
    [int]$Concurrency = 16
)

$ErrorActionPreference = "Stop"
$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "../..")).Path
$OutDir = Join-Path $RepoRoot $OutputDir
$null = New-Item -ItemType Directory -Force -Path $OutDir

$Extension = if ($env:OS -eq "Windows_NT") { ".exe" } else { "" }
$Baseline = Join-Path $OutDir "fast-https-baseline$Extension"
$Candidate = Join-Path $OutDir "fast-https-pgo$Extension"
$PgoProfile = Join-Path $OutDir "request-cpu.pprof"
$MemProfile = Join-Path $OutDir "request-mem.pprof"
$BenchLog = Join-Path $OutDir "request-bench.txt"
$BaselineReport = Join-Path $OutDir "baseline.json"
$CandidateReport = Join-Path $OutDir "pgo.json"
$ComparisonReport = Join-Path $OutDir "comparison.json"

Push-Location $RepoRoot
try {
    Write-Host "==> 构建普通二进制"
    & go build -o $Baseline .
    if ($LASTEXITCODE -ne 0) { throw "普通构建失败" }

    Write-Host "==> 生成解析器基准与 CPU profile"
    & go test ./runtime/request -run '^$' -bench . -benchmem -benchtime=2s -cpuprofile $PgoProfile -memprofile $MemProfile | Tee-Object -FilePath $BenchLog
    if ($LASTEXITCODE -ne 0) { throw "基准测试或 profile 采集失败" }

    Write-Host "==> 使用同一份 profile 构建 PGO 二进制"
    & go build "-pgo=$PgoProfile" -o $Candidate .
    if ($LASTEXITCODE -ne 0) { throw "PGO 构建失败" }

    $Duration = "${DurationSeconds}s"
    Write-Host "==> 测量普通二进制"
    & go run ./tests/perf -binary $Baseline -scenario all -duration $Duration -warmup 1s -concurrency $Concurrency -out $BaselineReport
    if ($LASTEXITCODE -ne 0) { throw "普通二进制压测失败" }

    Write-Host "==> 测量 PGO 二进制"
    & go run ./tests/perf -binary $Candidate -scenario all -duration $Duration -warmup 1s -concurrency $Concurrency -out $CandidateReport
    if ($LASTEXITCODE -ne 0) { throw "PGO 二进制压测失败" }

    Write-Host "==> 按 QPS 收益 >=3% 且二进制增幅 <=5% 判断是否建议采用"
    & go run ./tests/perf -compare -baseline-report $BaselineReport -candidate-report $CandidateReport -out $ComparisonReport
    if ($LASTEXITCODE -ne 0) { throw "报告比较失败" }

    Write-Host "完成。profile 保留在 $PgoProfile；是否提交 default.pgo 由实测结果决定。"
}
finally {
    Pop-Location
}
