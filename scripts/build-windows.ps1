param(
    [string]$Version = ""
)

$ErrorActionPreference = "Stop"
Set-Location (Join-Path $PSScriptRoot "..")

if ($Version -ne "") {
    Set-Content -Path "VERSION" -Value $Version -NoNewline
}

$ver = (Get-Content "VERSION" -Raw).Trim()
$buildDate = (Get-Date).ToUniversalTime().ToString("yyyy-MM-dd HH:mm UTC")
$commit = ""
try {
    $commit = (git rev-parse --short HEAD 2>$null).Trim()
} catch {}

$ldflags = "-s -w -H=windowsgui -X 'geosort/internal/version.Version=$ver' -X 'geosort/internal/version.BuildDate=$buildDate'"
if ($commit -ne "") {
    $ldflags = "$ldflags -X 'geosort/internal/version.Commit=$commit'"
}

New-Item -ItemType Directory -Force -Path "dist" | Out-Null

Write-Host "Running tests for GeoSort v$ver..."
go test ./...
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"
$amd64Out = "dist\geosort-v$ver-windows-amd64.exe"
Write-Host "Building $amd64Out..."
go build -ldflags="$ldflags" -o $amd64Out .
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
Copy-Item $amd64Out "dist\geosort.exe" -Force

$env:GOARCH = "arm64"
$arm64Out = "dist\geosort-v$ver-windows-arm64.exe"
Write-Host "Building $arm64Out..."
go build -ldflags="$ldflags" -o $arm64Out .
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
Copy-Item $arm64Out "dist\geosort-arm64.exe" -Force

Write-Host "Built GeoSort v$ver ($buildDate):"
Get-Item $amd64Out, $arm64Out, "dist\geosort.exe", "dist\geosort-arm64.exe" | Format-Table Name, Length, LastWriteTime
