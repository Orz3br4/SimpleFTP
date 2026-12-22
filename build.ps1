<#
.SYNOPSIS
  Cross-compiles SimpleFTP for x64 (amd64) and arm64.

.EXAMPLE
  .\build.ps1                      # Windows, Linux, macOS x amd64, arm64
  .\build.ps1 -OS windows          # Windows only
  .\build.ps1 -Version 0.1.0
#>
param(
    [string[]]$OS = @('windows', 'linux', 'darwin'),
    [string[]]$Arch = @('amd64', 'arm64'),
    [string]$Version = 'dev'
)
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    $env:Path += ';C:\Program Files\Go\bin'
}

$dist = Join-Path $PSScriptRoot 'dist'
New-Item -ItemType Directory -Force $dist | Out-Null

$saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
try {
    foreach ($o in $OS) {
        foreach ($a in $Arch) {
            $ext = if ($o -eq 'windows') { '.exe' } else { '' }
            $out = Join-Path $dist "simpleftp-$o-$a$ext"
            $env:GOOS = $o; $env:GOARCH = $a; $env:CGO_ENABLED = '0'
            Write-Host "Building $o/$a -> $out"
            go build -trimpath -ldflags "-s -w -X main.version=$Version" -o $out .
            if ($LASTEXITCODE -ne 0) { throw "Build failed for $o/$a" }
        }
    }
} finally {
    foreach ($k in $saved.Keys) { Set-Item "env:$k" $saved[$k] }
}

Get-ChildItem $dist | Format-Table Name, @{ n = 'Size (MB)'; e = { '{0:N1}' -f ($_.Length / 1MB) } } -AutoSize
