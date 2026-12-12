param([string]$OutputDirectory = (Join-Path $PSScriptRoot '..\dist'))
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot -Parent
$OutputDirectory = [System.IO.Path]::GetFullPath($OutputDirectory)
$go = (Get-Command go -ErrorAction Stop).Source
$oldOS = $env:GOOS
$oldArch = $env:GOARCH
$oldCGO = $env:CGO_ENABLED
$oldWorkspace = $env:GOWORK
Push-Location $root
try {
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    # OIS/OIC build with the selected Core workspace.
    foreach ($platform in @('windows', 'linux')) {
        $env:GOOS = $platform
        $out = Join-Path $OutputDirectory "$platform-amd64"
        New-Item -ItemType Directory -Force $out | Out-Null
        foreach ($name in @('ois', 'oic')) {
            $extension = if ($platform -eq 'windows') { '.exe' } else { '' }
            & $go build -trimpath -o (Join-Path $out "$name$extension") "./cmd/$name"
            if ($LASTEXITCODE -ne 0) { throw "Build failed: $platform/$name" }
        }
    }
    # The package command runs on the build host and selects the target worker.
    $env:GOWORK = 'off'
    $env:GOOS = $null
    $env:GOARCH = $null
    Push-Location (Join-Path $root 'apps/shell')
    try {
        foreach ($platform in 'linux','windows') {
            $out = Join-Path $OutputDirectory "apps/shell-$platform"
            & $go run ./cmd/package -os $platform -arch amd64 -out $out
            if ($LASTEXITCODE -ne 0) { throw "Build failed: $platform/shell" }
        }
    } finally { Pop-Location }
} finally {
    $env:GOOS = $oldOS
    $env:GOARCH = $oldArch
    $env:CGO_ENABLED = $oldCGO
    $env:GOWORK = $oldWorkspace
    Pop-Location
}
