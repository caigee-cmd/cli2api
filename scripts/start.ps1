[CmdletBinding()]
param()

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$RootDir = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot ".."))
$EnvFile = Join-Path $RootDir "deploy\.env"
$EnvExample = Join-Path $RootDir "deploy\.env.example"
$ComposeFile = Join-Path $RootDir "deploy\docker-compose.yml"

function Invoke-Compose {
    & docker compose --env-file $EnvFile -f $ComposeFile @args | Out-Host
    return ($LASTEXITCODE -eq 0)
}

function Read-EnvValue {
    param([string]$Key)
    if (-not (Test-Path $EnvFile)) { return "" }
    $Match = Get-Content $EnvFile | Where-Object { $_ -match "^$([Regex]::Escape($Key))=" } | Select-Object -First 1
    if (-not $Match) { return "" }
    return ($Match -replace "^$([Regex]::Escape($Key))=", "").Trim()
}

function Ensure-MasterKey {
    $KeyPath = $env:CLI2API_MASTER_KEY_HOST_PATH
    if ([string]::IsNullOrWhiteSpace($KeyPath)) { $KeyPath = Read-EnvValue "CLI2API_MASTER_KEY_HOST_PATH" }
    if ([string]::IsNullOrWhiteSpace($KeyPath)) {
        $KeyPath = Join-Path $env:USERPROFILE ".cli2api\master.key"
    }
    $KeyId = $env:CLI2API_MASTER_KEY_ID
    if ([string]::IsNullOrWhiteSpace($KeyId)) { $KeyId = Read-EnvValue "CLI2API_MASTER_KEY_ID" }
    if ([string]::IsNullOrWhiteSpace($KeyId)) { $KeyId = "active" }
    $KeyFile = $env:CLI2API_MASTER_KEY_FILE
    if ([string]::IsNullOrWhiteSpace($KeyFile)) { $KeyFile = Read-EnvValue "CLI2API_MASTER_KEY_FILE" }
    if ([string]::IsNullOrWhiteSpace($KeyFile)) {
        $KeyFile = "/run/secrets/cli2api_master_key"
        Set-EnvValue $EnvFile "CLI2API_MASTER_KEY_FILE" $KeyFile
    }
    if (-not (Test-Path $KeyPath)) {
        $KeyDir = Split-Path -Parent $KeyPath
        New-Item -ItemType Directory -Force -Path $KeyDir | Out-Null
        $Bytes = New-Object byte[] 32
        $Rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
        try { $Rng.GetBytes($Bytes) } finally { $Rng.Dispose() }
        [System.IO.File]::WriteAllText($KeyPath, [Convert]::ToHexString($Bytes), (New-Object System.Text.UTF8Encoding($false)))
        Write-Host "Created a new 32-byte master key at $KeyPath. Back it up securely; losing it makes stored credentials unrecoverable."
    }
    $env:CLI2API_MASTER_KEY_HOST_PATH = $KeyPath
    $env:CLI2API_MASTER_KEY_ID = $KeyId
    $env:CLI2API_MASTER_KEY_FILE = $KeyFile
    $Rotation = $env:CLI2API_MASTER_KEY_ROTATION_FILES
    if ([string]::IsNullOrWhiteSpace($Rotation)) { $Rotation = Read-EnvValue "CLI2API_MASTER_KEY_ROTATION_FILES" }
    if (-not [string]::IsNullOrWhiteSpace($Rotation)) { $env:CLI2API_MASTER_KEY_ROTATION_FILES = $Rotation }
}

function Set-EnvValue {
    param([string]$Key, [string]$Value)

    $Lines = @()
    if (Test-Path $EnvFile) { $Lines = @(Get-Content $EnvFile) }
    $Prefix = "$Key="
    $Found = $false
    for ($Index = 0; $Index -lt $Lines.Count; $Index++) {
        if ($Lines[$Index].StartsWith($Prefix, [StringComparison]::Ordinal)) {
            if (-not $Found) { $Lines[$Index] = "$Prefix$Value"; $Found = $true } else { $Lines[$Index] = $null }
        }
    }
    $Lines = @($Lines | Where-Object { $null -ne $_ })
    if (-not $Found) { $Lines += "$Prefix$Value" }
    [System.IO.File]::WriteAllText($EnvFile, (($Lines -join [Environment]::NewLine) + [Environment]::NewLine), (New-Object System.Text.UTF8Encoding($false)))
}

function Apply-InitialImageSource {
    if (-not [string]::IsNullOrWhiteSpace($env:CLI2API_IMAGE)) { return }
    $Image = Read-EnvValue "CLI2API_IMAGE"
    if (-not [string]::IsNullOrWhiteSpace($Image)) {
        $env:CLI2API_IMAGE = $Image
        return
    }
    $Source = $env:CLI2API_UPDATE_SOURCE
    if ([string]::IsNullOrWhiteSpace($Source)) { $Source = Read-EnvValue "CLI2API_UPDATE_SOURCE" }
    if ([string]::IsNullOrWhiteSpace($Source)) { $Source = "upstream" }
    switch ($Source.ToLowerInvariant()) {
        "upstream" { $env:CLI2API_IMAGE = "ghcr.io/caigee-cmd/cli2api:latest" }
        "fork" { $env:CLI2API_IMAGE = "ghcr.io/guyu233/cli2api:latest" }
        "guyu" { $env:CLI2API_IMAGE = "ghcr.io/guyu233/cli2api:latest" }
        default { throw "CLI2API_UPDATE_SOURCE must be upstream or fork, got '$Source'." }
    }
}

if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
    throw "Docker is required. Install and start Docker Desktop first."
}
if (-not (Test-Path $EnvFile)) {
    Copy-Item $EnvExample $EnvFile
    Write-Host "Created $EnvFile; the launcher will provision an external master key on first startup."
}
Apply-InitialImageSource
Ensure-MasterKey
& docker info *> $null
if ($LASTEXITCODE -ne 0) {
    throw "Docker Desktop is not running."
}

$StartedAt = [DateTime]::UtcNow.ToString("yyyy-MM-ddTHH:mm:ssZ")
if (-not (Invoke-Compose pull)) {
    Write-Host "Published image unavailable; building the image locally."
    if (-not (Invoke-Compose up -d --build)) {
        throw "Failed to build and start CLI2API."
    }
} elseif (-not (Invoke-Compose up -d)) {
    throw "Failed to start CLI2API."
}

$Healthy = $false
for ($Attempt = 0; $Attempt -lt 60; $Attempt++) {
    try {
        $Health = Invoke-RestMethod -Uri "http://127.0.0.1:3010/health" -TimeoutSec 2
        if ($Health.ok) {
            $Healthy = $true
            break
        }
    } catch {
    }
    Start-Sleep -Seconds 1
}

if (-not $Healthy) {
    [void](Invoke-Compose ps)
    [void](Invoke-Compose logs --no-color --tail=100 qoder-api-proxy)
    throw "CLI2API did not become healthy."
}

& (Join-Path $RootDir "deploy\install-updater.ps1")
if ($LASTEXITCODE -ne 0) {
    throw "Failed to install or verify the required managed updater."
}

Write-Host "CLI2API is running at http://127.0.0.1:3010"
$Logs = & docker compose --env-file $EnvFile -f $ComposeFile logs --no-color --since $StartedAt qoder-api-proxy 2>$null
$NewKey = $Logs | Select-String -SimpleMatch "initialized API key"
if ($NewKey) {
    $NewKey.Line | Write-Host
} else {
    Write-Host "The API key is already stored in the SQLite database."
}
