$projectRoot = Split-Path -Parent $PSScriptRoot
$toolchainPath = Join-Path $projectRoot '.local/toolchain.json'
if (Test-Path -LiteralPath $toolchainPath) {
    $toolchain = Get-Content -LiteralPath $toolchainPath -Raw | ConvertFrom-Json
    foreach ($entry in $toolchain.PSObject.Properties) {
        $toolBin = Join-Path $projectRoot $entry.Value.bin
        if (Test-Path -LiteralPath $toolBin) { $env:PATH = "$toolBin;$env:PATH" }
    }
}
$env:GOCACHE = Join-Path $projectRoot '.local/go-build'
$env:GOMODCACHE = Join-Path $projectRoot '.local/go-mod'
$env:PIP_CACHE_DIR = Join-Path $projectRoot '.local/pip-cache'
$env:npm_config_cache = Join-Path $projectRoot '.local/npm-cache'
$projectVenv = Join-Path $projectRoot '.venv'
if (Test-Path -LiteralPath (Join-Path $projectVenv 'Scripts/python.exe')) {
    $env:VIRTUAL_ENV = $projectVenv
    $env:PATH = "$(Join-Path $projectVenv 'Scripts');$env:PATH"
}

