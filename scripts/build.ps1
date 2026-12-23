# Cross-compile Pi-Hub release binaries into dist\ with checksums.
# Requires Go 1.22+ on PATH. Usage:  .\scripts\build.ps1 [-Version v0.1.0]
param([string]$Version = "dev")
$ErrorActionPreference = "Stop"
Set-Location (Join-Path $PSScriptRoot "..")

$ldflags = "-s -w -X main.version=$Version"
New-Item -ItemType Directory -Force dist | Out-Null
$env:CGO_ENABLED = "0"

function Build($Goos, $Goarch, $Goarm, $Pkg, $Out) {
    Write-Host "building $Out ($Goos/$Goarch)"
    $env:GOOS = $Goos; $env:GOARCH = $Goarch
    if ($Goarm) { $env:GOARM = $Goarm } else { Remove-Item Env:GOARM -ErrorAction SilentlyContinue }
    go build -trimpath -ldflags $ldflags -o "dist/$Out" $Pkg
    if ($LASTEXITCODE -ne 0) { throw "build failed: $Out" }
}

# PC server
Build windows amd64 "" ./cmd/pc-server pc-server-windows-amd64.exe
Build windows arm64 "" ./cmd/pc-server pc-server-windows-arm64.exe
Build linux   amd64 "" ./cmd/pc-server pc-server-linux-amd64
Build linux   arm64 "" ./cmd/pc-server pc-server-linux-arm64

# Pi agent
Build linux arm64 "" ./cmd/pi-agent pi-agent-linux-arm64
Build linux arm   7  ./cmd/pi-agent pi-agent-linux-armv7
Build linux amd64 "" ./cmd/pi-agent pi-agent-linux-amd64

Copy-Item README.md dist\ -ErrorAction SilentlyContinue
Copy-Item scripts\install-agent.sh dist\ -ErrorAction SilentlyContinue

Push-Location dist
Get-ChildItem pc-server-*, pi-agent-* | ForEach-Object {
    $hash = (Get-FileHash $_.Name -Algorithm SHA256).Hash.ToLower()
    "$hash  $($_.Name)"
} | Set-Content SHA256SUMS.txt -Encoding ascii
Pop-Location

Write-Host "Done. Binaries in dist\ (version $Version):"
Get-ChildItem dist | Format-Table Name, Length
