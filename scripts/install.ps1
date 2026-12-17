# Install the latest (or a specific) coon release on Windows.
#
# Usage:
#   irm https://raw.githubusercontent.com/ABA-aadarsh/coon/main/scripts/install.ps1 | iex
#   .\install.ps1 1.1.0
#
# Environment:
#   COON_INSTALL_DIR  installation directory (default: %USERPROFILE%\.local\bin)
#   COON_VERSION      version to install when no positional version is given
#   COON_SKIP_GPG=1   skip GPG signature verification (checksum-only, not recommended)
[CmdletBinding()]
param(
    [Parameter(Position = 0)]
    [string]$Version = ""
)

$ErrorActionPreference = "Stop"

$Repo = "ABA-aadarsh/coon"
$InstallDir = if ($env:COON_INSTALL_DIR) { $env:COON_INSTALL_DIR } else { Join-Path $HOME ".local\bin" }
if (-not $Version) {
    $Version = if ($env:COON_VERSION) { $env:COON_VERSION } else { "latest" }
}
$PublicKeyUrl = "https://raw.githubusercontent.com/$Repo/main/cli/internal/update/release-key.asc"
$SkipGpg = $env:COON_SKIP_GPG -in @("1", "true", "yes")

function Fail([string]$Message) {
    [Console]::Error.WriteLine("error: $Message")
    exit 1
}

function Get-Sha256([string]$Path) {
    $sha = [System.Security.Cryptography.SHA256]::Create()
    $stream = [System.IO.File]::OpenRead($Path)
    try {
        $bytes = $sha.ComputeHash($stream)
        return ([System.BitConverter]::ToString($bytes) -replace "-", "").ToLowerInvariant()
    } finally {
        $stream.Dispose()
        $sha.Dispose()
    }
}

function Invoke-Gpg([string[]]$Arguments) {
    $previous = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    try {
        & gpg @Arguments *> $null
        return $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $previous
    }
}

$existing = Get-Command coon -ErrorAction SilentlyContinue
if ($existing) {
    $where = if ($existing.Source) { $existing.Source } else { $existing.Name }
    Write-Host "coon is already installed at $where"
    Write-Host "Run 'coon update' to upgrade it."
    return
}
$target = Join-Path $InstallDir "coon.exe"
if (Test-Path $target) {
    Write-Host "coon is already installed at $target"
    Write-Host "Run 'coon update' to upgrade it."
    return
}

$osArch = ""
try {
    $osArch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
} catch {
    $osArch = $env:PROCESSOR_ARCHITECTURE
}
$arch = switch ($osArch.ToUpperInvariant()) {
    "AMD64" { "amd64" }
    "X64" { "amd64" }
    "ARM64" { Fail "windows/arm64 is not published; only windows/amd64 is supported" }
    default { Fail "unsupported Windows architecture: $osArch" }
}
$asset = "coon-windows-$arch.exe"

if (-not $SkipGpg -and -not (Get-Command gpg -ErrorAction SilentlyContinue)) {
    Fail "gpg is required to verify the release signature; install GnuPG (https://gnupg.org/download/) or set COON_SKIP_GPG=1 to skip signature verification (not recommended; checksum only)"
}

if ($Version -eq "latest") {
    $headers = @{
        "User-Agent" = "coon-install"
        "Accept"     = "application/vnd.github+json"
    }
    try {
        $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers $headers
        $tag = $release.tag_name
    } catch {
        Fail "could not determine the latest release tag from GitHub: $($_.Exception.Message)"
    }
    if (-not $tag) {
        Fail "latest release response has no tag_name"
    }
} else {
    $tag = if ($Version.StartsWith("v")) { $Version } else { "v$Version" }
}

$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("coon-install-" + [Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $tmp | Out-Null
$staging = ""
try {
    $baseUrl = "https://github.com/$Repo/releases/download/$tag"
    $binaryPath = Join-Path $tmp $asset
    $checksumsPath = Join-Path $tmp "checksums.txt"
    $sigPath = Join-Path $tmp "$asset.asc"
    $keyPath = Join-Path $tmp "release-key.asc"

    Write-Host "downloading coon $tag ($asset)..."
    try {
        Invoke-WebRequest -Uri "$baseUrl/$asset" -OutFile $binaryPath -UseBasicParsing
        Invoke-WebRequest -Uri "$baseUrl/checksums.txt" -OutFile $checksumsPath -UseBasicParsing
        if (-not $SkipGpg) {
            Invoke-WebRequest -Uri "$baseUrl/$asset.asc" -OutFile $sigPath -UseBasicParsing
            Invoke-WebRequest -Uri $PublicKeyUrl -OutFile $keyPath -UseBasicParsing
        }
    } catch {
        Fail "download failed for release ${tag}: $($_.Exception.Message)"
    }

    $expected = $null
    foreach ($line in Get-Content -Path $checksumsPath) {
        $parts = $line.Trim() -split "\s+"
        if ($parts.Count -ge 2) {
            $name = $parts[1].TrimStart("*")
            if ($name -eq $asset) {
                $expected = $parts[0].ToLowerInvariant()
                break
            }
        }
    }
    if (-not $expected) {
        Fail "checksums.txt has no entry for $asset"
    }
    $actual = Get-Sha256 $binaryPath
    if ($actual -ne $expected) {
        Fail "checksum mismatch for ${asset}: got $actual, want $expected"
    }

    if ($SkipGpg) {
        [Console]::Error.WriteLine("warning: COON_SKIP_GPG=1 - skipping GPG signature verification; checksum only")
    } else {
        $gnupgHome = Join-Path $tmp "gnupg"
        New-Item -ItemType Directory -Path $gnupgHome -Force | Out-Null
        if ((Invoke-Gpg @("--batch", "--quiet", "--homedir", $gnupgHome, "--import", $keyPath)) -ne 0) {
            Fail "failed to import the release public key (is the pinned key configured?)"
        }
        if ((Invoke-Gpg @("--batch", "--quiet", "--homedir", $gnupgHome, "--verify", $sigPath, $binaryPath)) -ne 0) {
            Fail "GPG signature verification failed for $asset"
        }
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $target = Join-Path $InstallDir "coon.exe"
    $staging = Join-Path $InstallDir (".coon-install-" + [Guid]::NewGuid().ToString("N"))
    Copy-Item -Path $binaryPath -Destination $staging -Force
    Move-Item -Path $staging -Destination $target -Force
    $staging = ""
} finally {
    if ($staging) {
        Remove-Item -Path $staging -Force -ErrorAction SilentlyContinue
    }
    Remove-Item -Path $tmp -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Host "installed coon $tag to $target"

$installNorm = $InstallDir.TrimEnd("\")
$pathEntries = @($env:PATH -split ";" | ForEach-Object { $_.Trim().TrimEnd("\") })
if ($pathEntries -contains $installNorm) {
    Write-Host "run: coon version"
} else {
    Write-Host ""
    Write-Host "$InstallDir is not on your PATH. Add it for your user, for example:"
    Write-Host "  [Environment]::SetEnvironmentVariable('Path', '$InstallDir;' + [Environment]::GetEnvironmentVariable('Path', 'User'), 'User')"
    Write-Host "Then open a new terminal and run: coon version"
}
