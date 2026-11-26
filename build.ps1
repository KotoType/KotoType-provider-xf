param(
    [string]$Version = 'dev',
    [string]$Out = 'dist/kototype-provider-xf.exe',
    [string]$SecretFile = (Join-Path $PSScriptRoot '.secret')
)

$ErrorActionPreference = 'Stop'

if (-not (Test-Path -LiteralPath $SecretFile -PathType Leaf)) {
    Write-Error "Missing secret file: $SecretFile (copy .secret.example to .secret and fill in credentials)"
    exit 1
}

$secrets = @{}
foreach ($rawLine in [System.IO.File]::ReadAllLines($SecretFile)) {
    $line = $rawLine.Trim()
    if ($line -eq '' -or $line.StartsWith('#')) {
        continue
    }
    $eq = $line.IndexOf('=')
    if ($eq -le 0) {
        Write-Error "Invalid line in secret file (expected KEY=VALUE)"
        exit 1
    }
    $key = $line.Substring(0, $eq).Trim()
    $val = $line.Substring($eq + 1).Trim()
    if (($val.StartsWith('"') -and $val.EndsWith('"')) -or ($val.StartsWith("'") -and $val.EndsWith("'"))) {
        if ($val.Length -ge 2) {
            $val = $val.Substring(1, $val.Length - 2)
        }
    }
    $secrets[$key] = $val
}

$required = @(
    'KOTOTYPE_XF_APP_ID',
    'KOTOTYPE_XF_APP_KEY',
    'KOTOTYPE_XF_APP_SECRET',
    'KOTOTYPE_XF_ENDPOINT'
)
foreach ($k in $required) {
    if (-not $secrets.ContainsKey($k) -or [string]::IsNullOrWhiteSpace($secrets[$k])) {
        Write-Error "Missing required key $k in $SecretFile"
        exit 1
    }
    if ($secrets[$k].Contains("'")) {
        Write-Error "Invalid character in $k"
        exit 1
    }
}

$ldflags = @(
    '-s', '-w',
    "-X 'main.version=$Version'",
    "-X 'main.defaultAppID=$($secrets['KOTOTYPE_XF_APP_ID'])'",
    "-X 'main.defaultAppKey=$($secrets['KOTOTYPE_XF_APP_KEY'])'",
    "-X 'main.defaultAppSecret=$($secrets['KOTOTYPE_XF_APP_SECRET'])'",
    "-X 'main.defaultEndpoint=$($secrets['KOTOTYPE_XF_ENDPOINT'])'"
) -join ' '

Push-Location $PSScriptRoot
try {
    $env:CGO_ENABLED = '0'
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    & go build -trimpath -ldflags $ldflags -o $Out .
    if ($LASTEXITCODE -ne 0) {
        exit $LASTEXITCODE
    }
} finally {
    Pop-Location
}

Write-Host "Built $Out ($Version)"
