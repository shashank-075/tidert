<#
.SYNOPSIS
  TideRT Installer for Windows
  Usage: iex "& { $(irm https://get.tidert.dev/install.ps1) }"
#>
param(
    [string]$Version = $(if ($env:TIDE_VERSION) { $env:TIDE_VERSION } else { "latest" })
)

$ErrorActionPreference = "Stop"
$Repo = "tidert/tidert"

# ── Detection ──
function Detect-Platform {
    $os = "windows"
    $arch = switch ([System.Runtime.InteropServices.RuntimeInformation]::ProcessArchitecture) {
        "X64"   { "amd64" }
        "Arm64" { Write-Host "  Windows on Arm runs the x64 build through its built-in emulation."; "amd64" }
        default { throw "Unsupported architecture: $([System.Runtime.InteropServices.RuntimeInformation]::ProcessArchitecture)" }
    }
    return "${os}_${arch}"
}

function Get-LatestVersion {
    $url = "https://api.github.com/repos/$Repo/releases/latest"
    $release = Invoke-RestMethod -Uri $url -UseBasicParsing
    return $release.tag_name
}

# ── Paths ──
$Platform = Detect-Platform
$os, $arch = $Platform.Split("_")
$InstallRoot = Join-Path $env:LOCALAPPDATA "tide"
$BinDir = Join-Path $env:LOCALAPPDATA "tide\bin"
$ConfigDir = Join-Path $env:APPDATA "tide"

Write-Host "► TideRT Installer" -ForegroundColor Cyan
Write-Host "  Platform: $os/$arch"

$VersionTag = if ($Version -eq "latest") { Get-LatestVersion } else { $Version }
Write-Host "  Version:  $VersionTag" -ForegroundColor Cyan

$VerDir = $VersionTag.TrimStart("v")
$InstallPath = Join-Path $InstallRoot $VerDir

# ── Download ──
if (Test-Path (Join-Path $InstallPath "tide.exe")) {
    Write-Host "✓ TideRT $VersionTag already installed at $InstallPath" -ForegroundColor Green
} else {
    $Asset = "tide-${VerDir}-${os}-${arch}.tar.gz"
    $Sums = "checksums-${VerDir}.txt"
    $tmp = Join-Path $env:TEMP "tide-install"
    New-Item -ItemType Directory -Force -Path $tmp | Out-Null
    $Archive = Join-Path $tmp "tide.tar.gz"
    $SumsFile = Join-Path $tmp $Sums

    if ($env:TIDE_ASSETS_DIR) {
        Write-Host "► Using $Asset from $env:TIDE_ASSETS_DIR" -ForegroundColor Cyan
        Copy-Item (Join-Path $env:TIDE_ASSETS_DIR $Asset) $Archive
        Copy-Item (Join-Path $env:TIDE_ASSETS_DIR $Sums) $SumsFile
    } else {
        $Base = "https://github.com/$Repo/releases/download/$VersionTag"
        Write-Host "► Downloading $Asset..." -ForegroundColor Cyan
        try {
            Invoke-WebRequest -Uri "$Base/$Asset" -OutFile $Archive -UseBasicParsing
            Invoke-WebRequest -Uri "$Base/$Sums" -OutFile $SumsFile -UseBasicParsing
        } catch {
            throw "Failed to download $Base/$Asset`nCheck https://github.com/$Repo/releases for available releases."
        }
    }

    $line = Get-Content $SumsFile | Where-Object { ($_ -split "\s+")[1] -in @($Asset, "*$Asset") } | Select-Object -First 1
    if (-not $line) { throw "$Asset is not listed in $Sums" }
    $expected = ($line -split "\s+")[0].ToLower()
    $actual = (Get-FileHash -Algorithm SHA256 $Archive).Hash.ToLower()
    if ($expected -ne $actual) { throw "Checksum mismatch for ${Asset}: expected $expected, got $actual" }
    Write-Host "✓ Checksum verified" -ForegroundColor Green

    New-Item -ItemType Directory -Force -Path $InstallPath | Out-Null
    tar xzf $Archive -C $InstallPath --strip-components=1
    Remove-Item -Recurse -Force $tmp

    Write-Host "✓ TideRT $VersionTag installed at $InstallPath" -ForegroundColor Green
}

# ── Current symlink (directory junction) ──
$CurrentLink = Join-Path $InstallRoot "current"
if (Test-Path $CurrentLink) { [System.IO.Directory]::Delete($CurrentLink) }
New-Item -ItemType Junction -Path $CurrentLink -Target $InstallPath | Out-Null

# ── Copy user-facing binaries to BinDir ──
New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
$binaries = @("tide.exe", "tided.exe", "tide-gateway.exe")
foreach ($b in $binaries) {
    $src = Join-Path $CurrentLink $b
    $dst = Join-Path $BinDir $b
    if (Test-Path $src) {
        Copy-Item -Force $src $dst
    }
}
Write-Host "✓ Binaries copied to $BinDir" -ForegroundColor Green

# ── Add BinDir to User PATH if needed ──
$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
$binInPath = ($userPath -split ";") | Where-Object { $_ -eq $BinDir }
if (-not $binInPath) {
    $newPath = if ($userPath) { "$userPath;$BinDir" } else { $BinDir }
    [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
    Write-Host "✓ Added $BinDir to PATH (restart your terminal)" -ForegroundColor Green
}

# ── Config ──
$ConfigFile = Join-Path $ConfigDir "config.yaml"
if (-not (Test-Path $ConfigFile)) {
    New-Item -ItemType Directory -Force -Path $ConfigDir | Out-Null
    $example = Join-Path $CurrentLink "config.example.yaml"
    if (Test-Path $example) {
        Copy-Item $example $ConfigFile
        Write-Host "✓ Config created at $ConfigFile" -ForegroundColor Green
    }
} else {
    Write-Host "✓ Config already exists at $ConfigFile" -ForegroundColor Green
}

# ── Service ──
$tidedBin = Join-Path $BinDir "tided.exe"
if ($env:TIDE_SKIP_SERVICE -eq "1") {
    Write-Host "► Service registration skipped (TIDE_SKIP_SERVICE=1)" -ForegroundColor Cyan
} elseif (Test-Path $tidedBin) {
    Write-Host "► Installing Windows service..." -ForegroundColor Cyan
    & $tidedBin -config $ConfigFile install 2>$null
    if ($LASTEXITCODE -eq 0) {
        Write-Host "✓ Service registered" -ForegroundColor Green
    } else {
        Write-Host "⚠ Service registration skipped (run as Administrator: tided -config $ConfigFile install)" -ForegroundColor Yellow
    }
}

# ── Done ──
Write-Host ""
Write-Host "✓ TideRT $VersionTag is ready!" -ForegroundColor Green
Write-Host ""
Write-Host "  Commands:"
Write-Host "    tide chat          Launch the TUI"
Write-Host "    tide list          List installed apps"
Write-Host "    tide upgrade       Check for updates"
Write-Host "    tided status       Daemon status"
Write-Host ""
Write-Host "  Next steps:"
Write-Host "    1. Edit config: $ConfigFile"
Write-Host "    2. Start daemon: tided -config $ConfigFile run"
Write-Host "    3. Open TUI:     tide chat"
Write-Host ""
