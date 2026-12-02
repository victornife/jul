# Windows first-run check for the documented zero-config and lint paths.
# From any directory: .\scripts\test-zero-config.ps1 -BinaryPath .\jul.exe
param([string]$BinaryPath)

$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
$root = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
if (-not $BinaryPath) { $BinaryPath = Join-Path $root 'jul.exe' }
$jul = (Resolve-Path $BinaryPath).Path
$scratch = Join-Path ([IO.Path]::GetTempPath()) ('jul-zero-config-' + [guid]::NewGuid().ToString('N'))
$site = Join-Path $scratch 'public'
$server = $null
$proxy = $null
$priorToken = $env:JUL_ADMIN_TOKEN
$priorVersionKey = $env:JUL_EFFECTIVE_VERSION_KEY_FILE
$priorAppData = $env:AppData

function Wait-ForBody($Process, [string]$Uri, [string]$Expected) {
    for ($i = 0; $i -lt 30; $i++) {
        if ($Process.HasExited) { throw "Jul exited early with $($Process.ExitCode)" }
        try {
            $response = Invoke-WebRequest -Uri $Uri -UseBasicParsing -TimeoutSec 2
            if ($response.StatusCode -eq 200 -and $response.Content -match [regex]::Escape($Expected)) {
                return
            }
        } catch { Start-Sleep -Milliseconds 250 }
    }
    throw "Jul did not serve the expected response from $Uri"
}

function Assert-ExitCode([int]$Expected, [string]$Action) {
    if ($LASTEXITCODE -ne $Expected) {
        throw "$Action exited $LASTEXITCODE; expected $Expected"
    }
}

try {
    New-Item -ItemType Directory -Force -Path $site | Out-Null
    Set-Content -Path (Join-Path $site 'index.html') -Value 'Jul Windows first run' -NoNewline
    # Own only the process we started. A port conflict is an error, never a
    # reason to force-stop an unrelated listener on the operator's machine.
    $env:JUL_EFFECTIVE_VERSION_KEY_FILE = ''
    $env:AppData = Join-Path $scratch 'isolated-appdata'

    $failureOut = Join-Path $scratch 'failure.stdout'
    $failureErr = Join-Path $scratch 'failure.stderr'
    $nonLoopback = Start-Process -FilePath $jul -ArgumentList @(
        'run', '--serve', "`"$site`"", '--listen', '0.0.0.0:18082'
    ) -PassThru -NoNewWindow -RedirectStandardOutput $failureOut -RedirectStandardError $failureErr
    if (-not $nonLoopback.WaitForExit(5000)) {
        Stop-Process -Id $nonLoopback.Id -Force
        throw 'keyless non-loopback jul run did not fail before startup'
    }
    if ($nonLoopback.ExitCode -ne 1 -or -not ((Get-Content $failureErr -Raw) -match 'provision, select, or restore a protected key')) {
        throw 'keyless non-loopback jul run did not report the protected-key requirement'
    }

    $server = Start-Process -FilePath $jul -ArgumentList @('run', '--serve', "`"$site`"", '--listen', '127.0.0.1:18080') -PassThru -NoNewWindow
    Wait-ForBody $server 'http://127.0.0.1:18080/' 'Jul Windows first run'

    $proxy = Start-Process -FilePath $jul -ArgumentList @(
        'run', '--proxy', 'http://127.0.0.1:18080', '--listen', '127.0.0.1:18081'
    ) -PassThru -NoNewWindow
    Wait-ForBody $proxy 'http://127.0.0.1:18081/' 'Jul Windows first run'
    $key = Join-Path $env:AppData 'jul\effective-version.key'
    if (Test-Path $key) { throw "keyless first run created a platform key: $key" }
    if (Test-Path $env:AppData) {
        $created = Get-ChildItem -Force -Recurse $env:AppData -File
        if ($created) { throw "keyless first run created state under AppData: $($created.FullName -join ', ')" }
    }

    $env:JUL_ADMIN_TOKEN = 'test-only-token'
    & $jul lint -config (Join-Path $root 'scripts\burn-in\burn-in-phase2a.toml')
    Assert-ExitCode 0 'lint with secret reference'

    $badPath = Join-Path $scratch 'bad-secret.toml'
    @'
[global]
log_level = "info"

[admin]
enabled = true
listen = "127.0.0.1:9090"
token = "literal-test-only-secret"

[[servers]]
listen = "127.0.0.1:18081"
[[servers.locations]]
match = { type = "prefix", path = "/" }
root = "."
'@ | Set-Content -Path $badPath
    & $jul check -config $badPath
    Assert-ExitCode 0 'literal-secret fixture preflight'
    $diagnostics = & $jul lint -json -config $badPath | ConvertFrom-Json
    Assert-ExitCode 0 'literal-secret advisory lint'
    if (-not ($diagnostics.warnings | Where-Object { $_.field -eq '[admin].token' -and $_.severity -eq 'warning' })) {
        throw 'literal admin token warning was not reported'
    }
    & $jul lint -strict -quiet -config $badPath
    Assert-ExitCode 2 'strict quiet lint with literal test secret'
    $global:LASTEXITCODE = 0 # expected nonzero native result must not fail this PowerShell step
    Write-Host 'Windows zero-config and lint journey passed'
} finally {
    if ($proxy -and -not $proxy.HasExited) { Stop-Process -Id $proxy.Id -Force }
    if ($server -and -not $server.HasExited) { Stop-Process -Id $server.Id -Force }
    Remove-Item -Path $scratch -Recurse -Force -ErrorAction SilentlyContinue
    if ($null -eq $priorVersionKey) { Remove-Item Env:JUL_EFFECTIVE_VERSION_KEY_FILE -ErrorAction SilentlyContinue } else { $env:JUL_EFFECTIVE_VERSION_KEY_FILE = $priorVersionKey }
    if ($null -eq $priorAppData) { Remove-Item Env:AppData -ErrorAction SilentlyContinue } else { $env:AppData = $priorAppData }
    if ($null -eq $priorToken) {
        Remove-Item Env:JUL_ADMIN_TOKEN -ErrorAction SilentlyContinue
    } else {
        $env:JUL_ADMIN_TOKEN = $priorToken
    }
}
