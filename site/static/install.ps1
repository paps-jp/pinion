# SPDX-License-Identifier: MIT OR Apache-2.0
#
# Installs or upgrades Pinion on Windows:
#
#   irm https://paps-jp.github.io/pinion/install.ps1 | iex
#
# It downloads a release from GitHub, checks it against the release's
# SHA256SUMS, puts pinion.exe with the bundled text search plugin into one
# folder and adds that folder to PATH. Run as administrator, it installs for
# every user (C:\Program Files\Pinion, the system PATH) and restarts the
# Pinion services that run from that folder; otherwise it installs for you
# alone (%LOCALAPPDATA%\Programs\pinion, your PATH).
#
# Options, when the script is saved and run as a file (or through
# environment variables with `irm ... | iex`):
#
#   -Version v1.0.0-rc.18   a release tag (PINION_VERSION); default: the newest release
#   -Dir D:\Tools\pinion    the folder (PINION_INSTALL_DIR)
#   -NoPath                 leave PATH alone

param(
    [string]$Version = $env:PINION_VERSION,
    [string]$Dir = $env:PINION_INSTALL_DIR,
    [switch]$NoPath
)

[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

function Install-Pinion {
    # Set here, these stay out of the session that ran `irm ... | iex`.
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # Invoke-WebRequest is much faster without the progress bar
    $repo = 'paps-jp/pinion'
    $admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
    if (-not $Dir) {
        if ($admin) { $Dir = Join-Path $env:ProgramFiles 'Pinion' } else { $Dir = Join-Path $env:LOCALAPPDATA 'Programs\pinion' }
    }
    $Dir = [IO.Path]::GetFullPath($Dir)

    $arch = 'amd64'
    try {
        if ([Runtime.InteropServices.RuntimeInformation]::OSArchitecture -eq [Runtime.InteropServices.Architecture]::Arm64) { $arch = 'arm64' }
    } catch {
        if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64' -or $env:PROCESSOR_ARCHITEW6432 -eq 'ARM64') { $arch = 'arm64' }
    }

    $headers = @{ 'User-Agent' = 'pinion-install' }
    if (-not $Version) {
        # /releases/latest skips pre-releases, and the 1.0 candidates are pre-releases.
        $releases = Invoke-RestMethod -Uri "https://api.github.com/repos/$repo/releases?per_page=20" -Headers $headers
        $release = $releases | Where-Object { -not $_.draft } | Select-Object -First 1
        if (-not $release) { throw "No release found at https://github.com/$repo/releases" }
        $Version = $release.tag_name
    }
    $name = "pinion_${Version}_windows_$arch"
    $base = "https://github.com/$repo/releases/download/$Version"

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ("pinion-install-" + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        Write-Host "Downloading Pinion $Version ($arch)..."
        $zip = Join-Path $tmp "$name.zip"
        Invoke-WebRequest -Uri "$base/$name.zip" -OutFile $zip -Headers $headers -UseBasicParsing
        $sums = (Invoke-WebRequest -Uri "$base/SHA256SUMS" -Headers $headers -UseBasicParsing).Content
        if ($sums -is [byte[]]) { $sums = [Text.Encoding]::ASCII.GetString($sums) }
        $want = $null
        foreach ($line in ($sums -split "`n")) {
            $f = $line.Trim() -split '\s+\*?'
            if ($f.Count -ge 2 -and $f[1] -eq "$name.zip") { $want = $f[0].ToLower() }
        }
        if (-not $want) { throw "SHA256SUMS of $Version has no line for $name.zip" }
        $got = (Get-FileHash -Algorithm SHA256 -Path $zip).Hash.ToLower()
        if ($got -ne $want) { throw "Checksum mismatch for $name.zip: expected $want, got $got. Nothing was installed." }
        Write-Host "Checksum OK."

        Expand-Archive -Path $zip -DestinationPath $tmp
        $src = Join-Path $tmp $name
        if (-not (Test-Path (Join-Path $src 'pinion.exe'))) { throw "$name.zip does not hold $name\pinion.exe" }

        # Services and processes that run from the folder hold its files open.
        $prefix = $Dir.TrimEnd('\') + '\'
        $services = @(Get-CimInstance Win32_Service | Where-Object {
                $_.State -ne 'Stopped' -and $_.PathName -and $_.PathName.Trim('"').StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase)
            })
        if ($services.Count -gt 0 -and -not $admin) {
            throw "The service(s) $($services.Name -join ', ') run Pinion from $Dir. Run this in PowerShell opened with 'Run as administrator' so that they can be stopped and started again."
        }
        foreach ($s in $services) { Write-Host "Stopping the service $($s.Name)..."; Stop-Service -Name $s.Name }
        for ($i = 0; $i -lt 20; $i++) {
            # A stopped server's plugin ends a moment later.
            $busy = @(Get-Process -Name 'pinion', 'pinion-search-text' -ErrorAction SilentlyContinue | Where-Object {
                    $_.Path -and $_.Path.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase)
                })
            if ($busy.Count -eq 0 -or $services.Count -eq 0) { break }
            Start-Sleep -Milliseconds 500
        }
        if ($busy.Count -gt 0) {
            foreach ($s in $services) { Start-Service -Name $s.Name }
            throw "Pinion is running from $Dir (process $($busy.Id -join ', ')). Stop it (Ctrl+C in its window) and run this again."
        }

        New-Item -ItemType Directory -Force -Path $Dir | Out-Null
        Copy-Item -Path (Join-Path $src '*') -Destination $Dir -Recurse -Force
        foreach ($s in $services) { Write-Host "Starting the service $($s.Name)..."; Start-Service -Name $s.Name }
    } finally {
        Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
    }

    if (-not $NoPath) {
        $scope = 'User'
        if ($admin -and $Dir.StartsWith($env:ProgramFiles, [StringComparison]::OrdinalIgnoreCase)) { $scope = 'Machine' }
        $path = [Environment]::GetEnvironmentVariable('Path', $scope)
        $parts = @($path -split ';' | Where-Object { $_ })
        if (-not ($parts | Where-Object { $_.TrimEnd('\') -ieq $Dir.TrimEnd('\') })) {
            [Environment]::SetEnvironmentVariable('Path', (($parts + $Dir) -join ';'), $scope)
            Write-Host "Added $Dir to the $($scope.ToLower()) PATH."
        }
        if (-not (($env:Path -split ';') | Where-Object { $_.TrimEnd('\') -ieq $Dir.TrimEnd('\') })) {
            $env:Path = $env:Path.TrimEnd(';') + ";$Dir"
        }
    }

    Write-Host ""
    & (Join-Path $Dir 'pinion.exe') version
    Write-Host ""
    Write-Host "Installed in $Dir. Next:"
    Write-Host "  pinion server D:\pinion-data            run a server in this window"
    if ((& (Join-Path $Dir 'pinion.exe') help 2>&1 | Out-String) -match 'pinion service') {
        Write-Host "  pinion service install D:\pinion-data   run it as a Windows service (administrator)"
    }
    if (-not $NoPath) { Write-Host "Other PowerShell windows see pinion once they are opened again." }
}

Install-Pinion
