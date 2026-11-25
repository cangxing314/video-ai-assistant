param([ValidateSet('validate','up','status','smoke','down')][string]$Action = 'status')
$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path -Parent $PSScriptRoot
. (Join-Path $PSScriptRoot 'activate.ps1')
$configPath = Join-Path $projectRoot '.local/docker'
New-Item -ItemType Directory -Force -Path $configPath | Out-Null
$dockerArgs = @('--config', $configPath)
if ($IsWindows -and (Test-Path -LiteralPath '\\.\pipe\dockerDesktopLinuxEngine')) {
    $dockerArgs += @('--host', 'npipe:////./pipe/dockerDesktopLinuxEngine')
}
$composeArgs = $dockerArgs + @('compose','--progress','quiet','--env-file',(Join-Path $projectRoot '.env'),'-f',(Join-Path $projectRoot 'deploy/compose.yaml'))
switch ($Action) {
    'validate' { & docker @composeArgs config --quiet }
    'up' { & docker @composeArgs up -d --wait --wait-timeout 240 }
    'status' { & docker @composeArgs ps }
    'down' { & docker @composeArgs down }
    'smoke' {
        & docker @dockerArgs info --format '{{.ServerVersion}}'
        if ($LASTEXITCODE -ne 0) { throw 'Docker engine unavailable.' }
        $coreTableQuery = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name IN ('users','videos','video_versions','processing_tasks','outbox_events')"
        $tableCount = & docker @composeArgs exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_PASSWORD" mysql -u"$MYSQL_USER" "$MYSQL_DATABASE" --batch --skip-column-names -e "$1"' sh $coreTableQuery
        if ($LASTEXITCODE -ne 0) { throw 'MySQL schema probe failed.' }
        if ("$tableCount".Trim() -ne '5') { throw 'Expected core MySQL tables are missing.' }
        Write-Host 'PASS: MySQL core tables available'
        & docker @composeArgs exec -T redis sh -c 'REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli -e ping'
        if ($LASTEXITCODE -ne 0) { throw 'Redis probe failed.' }
        & docker @composeArgs exec -T redis sh -c 'REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli -e JSON.SET preparation:smoke . true'
        if ($LASTEXITCODE -ne 0) { throw 'RedisJSON unavailable.' }
        & docker @composeArgs exec -T redis sh -c 'REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli -e FT._LIST'
        if ($LASTEXITCODE -ne 0) { throw 'RediSearch unavailable.' }
        & docker @composeArgs exec -T redis sh -c 'REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli -e DEL preparation:smoke'
        & docker @composeArgs exec -T milvus curl -fsS http://localhost:9091/healthz
        if ($LASTEXITCODE -ne 0) { throw 'Milvus probe failed.' }
        & docker @composeArgs exec -T minio sh -c 'mc mb --ignore-existing "local/$S3_BUCKET"'
        if ($LASTEXITCODE -ne 0) { throw 'Application bucket preparation failed.' }
        Write-Host 'Infrastructure probes passed. Agent/model integration remains a separate check.'
    }
}
if ($LASTEXITCODE -ne 0) { throw "Docker action failed: $Action" }

