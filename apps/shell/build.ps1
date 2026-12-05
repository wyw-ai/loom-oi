param(
    [ValidateSet("windows", "linux")][string]$TargetOS = "windows",
    [string]$Arch = "amd64",
    [string]$OutputDirectory = "dist/shell-$TargetOS"
)
$ErrorActionPreference = "Stop"
$previousWork = $env:GOWORK
Push-Location $PSScriptRoot
try {
    $env:GOWORK = "off"
    & go run ./cmd/package -os $TargetOS -arch $Arch -out $OutputDirectory
    if ($LASTEXITCODE -ne 0) { throw "Shell App build failed" }
} finally {
    $env:GOWORK = $previousWork
    Pop-Location
}
