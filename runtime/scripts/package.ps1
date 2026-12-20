<#
.SYNOPSIS
    Builds the daemon, CLI and every worker into one deployable bundle.

.DESCRIPTION
    tided resolves its worker binaries alongside its own executable, so the
    whole bundle must be deployed as a single folder. This script produces that
    folder (and a .zip) under dist/.

.EXAMPLE
    pwsh scripts/package.ps1
    pwsh scripts/package.ps1 -Version 1.0.0
#>
param(
    [string]$Version = "dev",
    [string]$OutDir = "dist"
)

$ErrorActionPreference = "Stop"
$repo = Split-Path -Parent $PSScriptRoot
Set-Location $repo

$goos = (& go env GOOS).Trim()
$goarch = (& go env GOARCH).Trim()
$ext = if ($goos -eq "windows") { ".exe" } else { "" }
$ldflags = "-s -w"

$bundle = Join-Path $OutDir "tide-$Version-$goos-$goarch"
if (Test-Path $bundle) { Remove-Item -Recurse -Force $bundle }
New-Item -ItemType Directory -Force -Path $bundle | Out-Null

$cmds = [ordered]@{
    "tided"                  = "./cmd/tided"
    "tide"                   = "./cmd/tide"
    "tide-worker"            = "./cmd/tide-worker"
    "tide-worker-llm"        = "./cmd/tide-worker-llm"
    "tide-worker-embeddings" = "./cmd/tide-worker-embeddings"
}

foreach ($name in $cmds.Keys) {
    $out = Join-Path $bundle "$name$ext"
    Write-Host "building $name ..."
    if (Test-Path (Join-Path $cmds[$name] 'go.mod')) {
        & go build -C $cmds[$name] -trimpath -ldflags $ldflags -o ([IO.Path]::GetFullPath($out)) .
    } else {
        & go build -trimpath -ldflags $ldflags -o $out $cmds[$name]
    }
    if ($LASTEXITCODE -ne 0) { throw "build failed: $name" }
}

Copy-Item config.example.yaml (Join-Path $bundle "config.example.yaml")
foreach ($doc in "README.md", "LICENSE", "LICENSE_EE.md", "LICENSING.md", "NOTICE") {
    Copy-Item (Join-Path ".." $doc) (Join-Path $bundle $doc)
}

$zip = "$bundle.zip"
if (Test-Path $zip) { Remove-Item -Force $zip }
Compress-Archive -Path (Join-Path $bundle "*") -DestinationPath $zip

Write-Host ""
Write-Host "Bundle:  $bundle"
Write-Host "Archive: $zip"
Write-Host ""
Write-Host "Deploy the whole folder, then from an elevated shell:"
Write-Host "  .\tided$ext -config <path-to>\config.yaml install"
Write-Host "  .\tided$ext start"
