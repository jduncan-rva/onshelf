# OnShelf installer for Windows (PowerShell).
# Usage: irm https://onshelf.cc/install.ps1 | iex
# Optional env vars:
#   $env:ONSHELF_VERSION      Install a specific release tag (default: latest)
#   $env:ONSHELF_INSTALL_DIR  Destination directory (default: $env:LOCALAPPDATA\Programs\OnShelf)
$ErrorActionPreference = 'Stop'

$Repo = 'jduncan-rva/onshelf'

function Get-TargetArch {
  try {
    $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
  } catch {
    $arch = $env:PROCESSOR_ARCHITECTURE
  }
  switch ($arch.ToUpperInvariant()) {
    'X64'   { return 'amd64' }
    'AMD64' { return 'amd64' }
    default { throw "Unsupported Windows architecture: $arch (supported: x64/amd64)" }
  }
}

$Arch = Get-TargetArch

if ($env:ONSHELF_VERSION) {
  $Version = $env:ONSHELF_VERSION.Trim()
} else {
  $Release = Invoke-RestMethod `
    -Uri "https://api.github.com/repos/$Repo/releases/latest" `
    -Headers @{ 'User-Agent' = 'OnShelf-Installer' }
  $Version = [string]$Release.tag_name
}

if ([string]::IsNullOrWhiteSpace($Version)) {
  throw "Could not determine the latest OnShelf release version."
}

if ($env:ONSHELF_INSTALL_DIR) {
  $InstallDir = $env:ONSHELF_INSTALL_DIR
} else {
  if ([string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) {
    throw "LOCALAPPDATA is not set; set `$env:ONSHELF_INSTALL_DIR explicitly."
  }
  $InstallDir = Join-Path $env:LOCALAPPDATA 'Programs\OnShelf'
}

$File = "onshelf-$Version-windows-$Arch.tar.gz"
$Base = "https://github.com/$Repo/releases/download/$Version"
$TempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("onshelf-install-" + [guid]::NewGuid().ToString('N'))

New-Item -ItemType Directory -Path $TempDir | Out-Null
try {
  $ArchivePath = Join-Path $TempDir $File
  $SumsPath = Join-Path $TempDir 'SHA256SUMS'

  Write-Host "Downloading OnShelf $Version (windows/$Arch)..."
  Invoke-WebRequest -UseBasicParsing -Uri "$Base/$File" -OutFile $ArchivePath
  Invoke-WebRequest -UseBasicParsing -Uri "$Base/SHA256SUMS" -OutFile $SumsPath

  $Expected = $null
  foreach ($line in Get-Content -Path $SumsPath) {
    $trimmed = $line.Trim()
    if (-not $trimmed) { continue }
    $parts = $trimmed -split '\s+', 2
    if ($parts.Length -eq 2) {
      $name = $parts[1].TrimStart('*')
      if ($name -eq $File) {
        $Expected = $parts[0].ToUpperInvariant()
        break
      }
    }
  }
  if (-not $Expected) {
    throw "Checksum entry for $File not found in SHA256SUMS."
  }

  $Actual = (Get-FileHash -Path $ArchivePath -Algorithm SHA256).Hash.ToUpperInvariant()
  if ($Actual -ne $Expected) {
    throw "SHA-256 mismatch for $File (expected $Expected, got $Actual)."
  }

  if (-not (Get-Command tar -ErrorAction SilentlyContinue)) {
    throw "Missing required command: tar (included in Windows 10/11)."
  }
  & tar -xzf $ArchivePath -C $TempDir
  if ($LASTEXITCODE -ne 0) {
    throw "Failed to extract $File (tar exit code $LASTEXITCODE)."
  }

  $ExtractedBin = Join-Path $TempDir 'onshelf.exe'
  if (-not (Test-Path -Path $ExtractedBin -PathType Leaf)) {
    throw "Archive $File did not contain onshelf.exe."
  }

  New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
  $DestBin = Join-Path $InstallDir 'onshelf.exe'
  Move-Item -Path $ExtractedBin -Destination $DestBin -Force

  $UserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
  $PathEntries = @()
  if ($UserPath) {
    $PathEntries = $UserPath -split ';' | Where-Object { $_ }
  }
  if (-not ($PathEntries | Where-Object { $_.TrimEnd('\') -ieq $InstallDir.TrimEnd('\') })) {
    $NewUserPath = if ($UserPath) { "$UserPath;$InstallDir" } else { $InstallDir }
    [Environment]::SetEnvironmentVariable('Path', $NewUserPath, 'User')
  }
  if (-not (($env:Path -split ';') | Where-Object { $_.TrimEnd('\') -ieq $InstallDir.TrimEnd('\') })) {
    $env:Path = "$env:Path;$InstallDir"
  }

  $InstalledVersion = & $DestBin version
  Write-Host "Installed: $InstalledVersion"
  Write-Host "Location:  $DestBin"
  Write-Host ""
  Write-Host "Start OnShelf with:"
  Write-Host '  $env:ONSHELF_DATA_DIR = "$env:LOCALAPPDATA\OnShelf"; onshelf'
  Write-Host "Then open http://localhost:8085 in your browser."
} finally {
  Remove-Item -Path $TempDir -Recurse -Force -ErrorAction SilentlyContinue
}
