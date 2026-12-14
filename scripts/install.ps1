<#
.SYNOPSIS
Installs DistCache on Windows from a GitHub release.

.DESCRIPTION
Downloads the release zip for this machine (amd64 or arm64) together with the
release's SHA256SUMS, refuses it unless the SHA-256 matches, copies the
executables to %LOCALAPPDATA%\Programs\distcache (or -InstallDir) and adds
that folder to the user's PATH. No administrator rights are needed. Without
-Version it installs the latest release.

The full install also copies the sample distcache.conf (only if there is none
yet). Windows binaries are a preview: to run the server as a service, use
Docker or Task Scheduler (docs/guides/03-deployment.md).

.PARAMETER Version
The release to install, for example 2.1.0 (a leading "v" is fine).

.PARAMETER CliOnly
Install only distcache-cli.exe, from the CLI-only zip.

.PARAMETER InstallDir
Where to put the files. Default: %LOCALAPPDATA%\Programs\distcache.

.PARAMETER BaseUrl
Where to download from instead of GitHub: the URL or local folder holding
SHA256SUMS and the zips (file:// URLs work). Defaults to the
DISTCACHE_BASE_URL environment variable. For testing against a local copy.

.PARAMETER NoPath
Do not change the user's PATH.

.EXAMPLE
irm https://raw.githubusercontent.com/rabbicse/distcache/master/scripts/install.ps1 | iex

.EXAMPLE
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/rabbicse/distcache/master/scripts/install.ps1))) -Version 2.1.0 -CliOnly

.EXAMPLE
.\install.ps1 -CliOnly -InstallDir C:\tools\distcache
#>
param(
    [string]$Version = "",
    [switch]$CliOnly,
    [string]$InstallDir = "",
    [string]$BaseUrl = $env:DISTCACHE_BASE_URL,
    [switch]$NoPath
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"
# The progress bar slows Invoke-WebRequest down a lot on Windows PowerShell 5.1.
$ProgressPreference = "SilentlyContinue"

$RepoUrl = "https://github.com/rabbicse/distcache"

# Fail stops the script. It throws rather than calling exit, so a run through
# "irm | iex" does not close the user's PowerShell window.
function Fail([string]$Message) {
    throw "install.ps1: $Message"
}

# Get-File copies a URL, a file:// URL or a local path to $OutFile.
function Get-File([string]$Url, [string]$OutFile) {
    if ($Url -match '^file://') {
        Copy-Item -LiteralPath ([Uri]$Url).LocalPath -Destination $OutFile
    } elseif ($Url -notmatch '^[a-zA-Z][a-zA-Z0-9+.-]*://') {
        Copy-Item -LiteralPath $Url -Destination $OutFile
    } else {
        Invoke-WebRequest -Uri $Url -OutFile $OutFile -UseBasicParsing
    }
}

if ($PSVersionTable.PSVersion.Major -ge 6 -and -not $IsWindows) {
    Fail "this script is for Windows; on Linux and macOS use scripts/install.sh"
}
if ($PSVersionTable.PSVersion.Major -lt 6) {
    # Windows PowerShell 5.1 may default to TLS 1.0, which GitHub refuses.
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
}

$Version = $Version.TrimStart("v")
if ($Version -and $Version -notmatch '^\d+\.\d+\.\d+([-.+][0-9A-Za-z.-]+)?$') {
    Fail "version $Version is not x.y.z"
}
if (-not $InstallDir) {
    if (-not $env:LOCALAPPDATA) { Fail "LOCALAPPDATA is not set; pass -InstallDir" }
    $InstallDir = Join-Path $env:LOCALAPPDATA "Programs\distcache"
}

# A 32-bit PowerShell on 64-bit Windows reports the real one in PROCESSOR_ARCHITEW6432.
$cpu = $env:PROCESSOR_ARCHITEW6432
if (-not $cpu) { $cpu = $env:PROCESSOR_ARCHITECTURE }
switch ($cpu) {
    "AMD64" { $arch = "amd64" }
    "ARM64" { $arch = "arm64" }
    default { Fail "unsupported architecture $cpu; releases exist for amd64 and arm64" }
}

$prefix = if ($CliOnly) { "distcache-cli" } else { "distcache" }
if ($BaseUrl) {
    $base = $BaseUrl.TrimEnd("/", "\")
} elseif ($Version) {
    $base = "$RepoUrl/releases/download/v$Version"
} else {
    # GitHub redirects this to the assets of the latest release.
    $base = "$RepoUrl/releases/latest/download"
}

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("distcache-install-" + [Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    $sumsFile = Join-Path $tmp "SHA256SUMS"
    try {
        Get-File "$base/SHA256SUMS" $sumsFile
    } catch {
        Fail "cannot download $base/SHA256SUMS: $($_.Exception.Message)"
    }
    $sums = @{}
    foreach ($line in Get-Content -LiteralPath $sumsFile) {
        if ($line -match '^([0-9a-fA-F]{64}) [ *](\S+)\s*$') {
            $sums[$Matches[2]] = $Matches[1].ToUpperInvariant()
        }
    }

    # Without a version, the zip names in SHA256SUMS tell which one it is.
    if (-not $Version) {
        $pattern = '^' + [regex]::Escape($prefix) + '-(\d[^\s]*)-windows-' + $arch + '\.zip$'
        foreach ($name in $sums.Keys) {
            if ($name -match $pattern) { $Version = $Matches[1]; break }
        }
        if (-not $Version) { Fail "no $prefix zip for windows/$arch in $base/SHA256SUMS" }
    }

    $file = "$prefix-$Version-windows-$arch.zip"
    if (-not $sums.ContainsKey($file)) { Fail "$file is not listed in $base/SHA256SUMS" }
    $zip = Join-Path $tmp $file
    Write-Host "Downloading $file"
    try {
        Get-File "$base/$file" $zip
    } catch {
        Fail "cannot download $base/$file`: $($_.Exception.Message)"
    }
    $got = (Get-FileHash -Algorithm SHA256 -LiteralPath $zip).Hash.ToUpperInvariant()
    if ($got -ne $sums[$file]) {
        Fail "checksum mismatch for $file`: expected $($sums[$file]), got $got; nothing was installed"
    }

    $unpacked = Join-Path $tmp "x"
    Expand-Archive -LiteralPath $zip -DestinationPath $unpacked -Force
    $src = Join-Path $unpacked "$prefix-$Version-windows-$arch"
    $exes = if ($CliOnly) { @("distcache-cli.exe") } else { @("distcache-server.exe", "distcache-cli.exe", "distcache-bench.exe") }
    foreach ($exe in $exes) {
        if (-not (Test-Path -LiteralPath (Join-Path $src $exe))) { Fail "$file has no $exe" }
    }

    New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
    foreach ($exe in $exes) {
        try {
            Copy-Item -LiteralPath (Join-Path $src $exe) -Destination (Join-Path $InstallDir $exe) -Force
        } catch {
            Fail "cannot write $(Join-Path $InstallDir $exe) (is it running? stop it and try again): $($_.Exception.Message)"
        }
        Write-Host "Installed $(Join-Path $InstallDir $exe)"
    }
    foreach ($doc in @("LICENSE", "NOTICE", "README.md")) {
        $p = Join-Path $src $doc
        if (Test-Path -LiteralPath $p) { Copy-Item -LiteralPath $p -Destination $InstallDir -Force }
    }
    if (-not $CliOnly) {
        $conf = Join-Path $InstallDir "distcache.conf"
        if (Test-Path -LiteralPath $conf) {
            Write-Host "Kept the existing $conf"
        } else {
            Copy-Item -LiteralPath (Join-Path $src "distcache.conf") -Destination $conf
        }
    }
} finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
}

if (-not $NoPath) {
    $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
    $parts = @()
    if ($userPath) { $parts = $userPath.Split(";") | Where-Object { $_ } }
    $present = $parts | Where-Object { $_.TrimEnd("\") -ieq $InstallDir.TrimEnd("\") }
    if (-not $present) {
        [Environment]::SetEnvironmentVariable("Path", (@($parts) + $InstallDir) -join ";", "User")
        Write-Host "Added $InstallDir to your PATH; open a new terminal to use it."
    }
    if (-not (($env:Path.Split(";")) | Where-Object { $_.TrimEnd("\") -ieq $InstallDir.TrimEnd("\") })) {
        $env:Path = "$env:Path;$InstallDir"
    }
}

if ($CliOnly) {
    Write-Host "Done. Try: distcache-cli -h <host> -p 7390 PING"
} else {
    Write-Host "Done. Start a server with: distcache-server `"$InstallDir\distcache.conf`" --dir <data folder>"
}
