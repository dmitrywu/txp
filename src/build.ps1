[CmdletBinding()]
param([string]$OutputPath, [switch]$Console)

$ErrorActionPreference = 'Stop'
if (!$OutputPath) {
    $name = if ($Console) { 'txp-console.exe' } else { 'txp.exe' }
    $OutputPath = Join-Path (Join-Path $PSScriptRoot 'dist') $name
}
$OutputPath = [IO.Path]::GetFullPath($OutputPath)
[IO.Directory]::CreateDirectory((Split-Path -Parent $OutputPath)) | Out-Null
$previousCgo = $env:CGO_ENABLED
Push-Location -LiteralPath $PSScriptRoot
try {
    $env:CGO_ENABLED = '0'
    windres -i resource.rc -o resource.syso -O coff
    if ($LASTEXITCODE -ne 0) { throw 'Не удалось подготовить иконку Win32.' }
    $flags = @()
    if (!$Console) { $flags = @('-ldflags', '-H windowsgui') }
    go build -buildvcs=false -trimpath @flags -o $OutputPath .
    if ($LASTEXITCODE -ne 0) { throw 'Не удалось собрать TXP.' }
    Get-Item -LiteralPath $OutputPath
} finally {
    $env:CGO_ENABLED = $previousCgo
    Pop-Location
}
