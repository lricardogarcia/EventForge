# Creates .env with freshly generated secrets. Refuses to overwrite an existing
# file, because losing the master key makes stored signing secrets unreadable.
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$target = Join-Path $root '.env'

if (Test-Path $target) {
    Write-Output '.env already exists; leaving it untouched.'
    exit 0
}

function New-RandomBytes([int]$Count) {
    $bytes = New-Object byte[] $Count
    $rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
    try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
    return , $bytes
}
function New-Hex([int]$Count) { return -join ((New-RandomBytes $Count) | ForEach-Object { $_.ToString('x2') }) }

# Passwords start with a letter so that nats.conf never parses one as a number.
$values = @{
    POSTGRES_PASSWORD      = 'p' + (New-Hex 24)
    NATS_PASSWORD          = 'n' + (New-Hex 24)
    EVENTFORGE_MASTER_KEYS = '1:' + [Convert]::ToBase64String((New-RandomBytes 32))
    GRAFANA_ADMIN_PASSWORD = 'g' + (New-Hex 16)
}
$lines = [System.IO.File]::ReadAllLines((Join-Path $root '.env.example')) | ForEach-Object {
    $name = ($_ -split '=', 2)[0]
    if ($values.ContainsKey($name)) { "$name=$($values[$name])" } else { $_ }
}
# UTF-8 without BOM and LF endings: Docker Compose reads the file verbatim.
[System.IO.File]::WriteAllText($target, (($lines -join "`n") + "`n"), (New-Object System.Text.UTF8Encoding($false)))
Write-Output 'Created .env with random secrets. Back it up somewhere safe and never commit it.'
