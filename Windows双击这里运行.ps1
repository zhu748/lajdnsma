$ErrorActionPreference = 'Stop'
$repository = $PSScriptRoot
$envFile = Join-Path $repository '.env'
$binary = Join-Path $repository 'hajimi.exe'
$source = Join-Path $repository 'lajdnsma-go'

try {
    if (Test-Path -LiteralPath $envFile) {
        Get-Content -LiteralPath $envFile -Encoding UTF8 | ForEach-Object {
            $line = $_.Trim()
            if ($line -match '^([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$') {
                $name = $Matches[1]
                $value = $Matches[2]
                if ($value.Length -ge 2 -and $value[0] -eq $value[-1] -and
                    ($value[0] -eq '"' -or $value[0] -eq "'")) {
                    $value = $value.Substring(1, $value.Length - 2)
                }
                [Environment]::SetEnvironmentVariable($name, $value, 'Process')
            }
        }
    }

    if (-not $env:PASSWORD -and -not $env:WEB_PASSWORD) {
        throw '请先复制 .env.example 为 .env，并设置 PASSWORD。'
    }
    if (-not $env:HOST) { $env:HOST = '127.0.0.1' }

    $go = Get-Command go.exe -CommandType Application -ErrorAction SilentlyContinue
    if ($go -and (Test-Path -LiteralPath (Join-Path $source 'go.mod'))) {
        $versionFile = Join-Path $repository 'version.txt'
        $version = (Get-Content -LiteralPath $versionFile | Where-Object { $_ -like 'version=*' }) -replace '^version=', ''
        Push-Location -LiteralPath $source
        try {
            & $go.Source build -trimpath -ldflags "-s -w -X main.buildVersion=$version" -o $binary ./cmd/hajimi
            if ($LASTEXITCODE -ne 0) { throw '编译 Hajimi 失败。' }
        } finally {
            Pop-Location
        }
    }
    if (-not (Test-Path -LiteralPath $binary)) {
        throw '请安装 Go 1.24 或更新版本，或将编译好的 hajimi.exe 放到脚本所在目录。'
    }
    Push-Location -LiteralPath $repository
    try {
        & $binary
        if ($LASTEXITCODE -ne 0) { throw "Hajimi 退出，状态码为 $LASTEXITCODE。" }
    } finally {
        Pop-Location
    }
} catch {
    Write-Host $_ -ForegroundColor Red
    Read-Host '按 Enter 退出'
    exit 1
}
