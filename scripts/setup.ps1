$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path -Parent $PSScriptRoot
$envPath = Join-Path $projectRoot '.env'
if (-not (Test-Path -LiteralPath $envPath)) {
    $content = Get-Content -LiteralPath (Join-Path $projectRoot '.env.example') -Raw
    $secretNames = 'MYSQL_PASSWORD','MYSQL_ROOT_PASSWORD','REDIS_PASSWORD','MINIO_ROOT_PASSWORD','JWT_SECRET','INTERNAL_SERVICE_TOKEN'
    foreach ($secretName in $secretNames) {
        $randomBytes = [byte[]]::new(32)
        [System.Security.Cryptography.RandomNumberGenerator]::Fill($randomBytes)
        $secretValue = [Convert]::ToHexString($randomBytes).ToLowerInvariant()
        $content = $content.Replace("${secretName}=CHANGE_ME", "${secretName}=$secretValue")
    }
    [System.IO.File]::WriteAllText($envPath, $content, [System.Text.UTF8Encoding]::new($false))
    Write-Host 'Created .env with random local development passwords. Existing .env is never overwritten.'
} else {
    Write-Host 'Keeping existing .env.'
}
. (Join-Path $PSScriptRoot 'activate.ps1')
Write-Host 'Run: python scripts/check_preparation.py'

