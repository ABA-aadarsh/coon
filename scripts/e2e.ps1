# scripts/e2e.ps1 - PowerShell twin of scripts/e2e.sh (plans/13-cli-testing.md).
#
# Boots a local wrangler dev server on a throwaway D1, seeds the owner session
# and the slot/session rows the bypass token needs, creates the project/apps/
# environments/scopes through the admin API, then runs the guarded Go
# integration tests against it. Always kills the server and restores the dev's
# own .dev.vars, on success and on failure.
#
# Test-only by design: the fixed COON_E2E_ALLOW_TOKEN is rejected outright when
# ENVIRONMENT=production (server/src/middleware/auth.ts).

# Native commands (wrangler, go) write progress to stderr; "Stop" would turn
# that noise into terminating errors on Windows PowerShell 5.1, so failures are
# detected through $LASTEXITCODE checks instead.
$ErrorActionPreference = "Continue"

$Root = Split-Path -Parent $PSScriptRoot
$ServerDir = Join-Path $Root "server"

$Port = if ($env:COON_E2E_PORT) { $env:COON_E2E_PORT } else { "8787" }
$Base = "http://127.0.0.1:$Port"
$Persist = ".wrangler/e2e-state"
$Log = ".wrangler/e2e-dev.log"
$MigrateLog = ".wrangler/e2e-migrate.log"
$SeedLog = ".wrangler/e2e-seed.log"

# Fixed tokens seeded below. The owner token is the bypass token; the user
# tokens only ever authenticate through the normal hash lookup.
$OwnerToken = "e2e-owner-token-0000000000000000000000"
$UserToken = "e2e-user-token-00000000000000000000001"
$WriteOnlyToken = "e2e-writeonly-token-000000000000000"
$NoScopeToken = "e2e-noscope-token-0000000000000000"

$UserId = "11111111-1111-4111-8111-111111111111"
$WriteOnlyId = "22222222-2222-4222-8222-222222222222"
$NoScopeId = "33333333-3333-4333-8333-333333333333"

$ProjectName = "e2e-proj"

$DevProcess = $null
$DevVarsBackup = $null
$HadDevVars = $false
$OriginalLocation = (Get-Location).Path

function Write-Log([string]$Message) { Write-Host $Message }

function Get-Sha256Hex([string]$Text) {
  $sha = [System.Security.Cryptography.SHA256]::Create()
  try {
    $bytes = [System.Text.Encoding]::UTF8.GetBytes($Text)
    ($sha.ComputeHash($bytes) | ForEach-Object { $_.ToString("x2") }) -join ""
  } finally {
    $sha.Dispose()
  }
}

function Invoke-Api([string]$Method, [string]$Path, [string]$Body) {
  $headers = @{ Authorization = "Bearer $OwnerToken" }
  if ($Body) {
    return Invoke-RestMethod -Method $Method -Uri "$Base$Path" -Headers $headers `
      -ContentType "application/json" -Body $Body
  }
  return Invoke-RestMethod -Method $Method -Uri "$Base$Path" -Headers $headers
}

function Stop-Server {
  if ($DevProcess -and -not $DevProcess.HasExited) {
    Stop-Process -Id $DevProcess.Id -Force -ErrorAction SilentlyContinue
  }
  # The cmd.exe wrapper can leave its node child listening; free the port.
  try {
    Get-NetTCPConnection -LocalPort ([int]$Port) -State Listen -ErrorAction Stop |
      Select-Object -ExpandProperty OwningProcess -Unique |
      ForEach-Object { Stop-Process -Id $_ -Force -ErrorAction SilentlyContinue }
  } catch {
    netstat -ano | Select-String -Pattern "LISTENING" | Select-String -Pattern "[:.]$Port\s" |
      ForEach-Object {
        $pid = ($_.ToString().Trim() -split '\s+')[-1]
        if ($pid -match '^\d+$') { Stop-Process -Id ([int]$pid) -Force -ErrorAction SilentlyContinue }
      }
  }
}

function Restore-DevVars {
  $devVars = Join-Path $ServerDir ".dev.vars"
  if ($HadDevVars -and $DevVarsBackup -and (Test-Path $DevVarsBackup)) {
    Move-Item -Force $DevVarsBackup $devVars
  } elseif (Test-Path $devVars) {
    Remove-Item -Force $devVars
  }
}

function Wait-Health {
  $deadline = (Get-Date).AddSeconds(60)
  while ((Get-Date) -lt $deadline) {
    try {
      $response = Invoke-WebRequest -UseBasicParsing -Uri "$Base/health" -TimeoutSec 5
      if ($response.StatusCode -eq 200) { return $true }
    } catch {
      Start-Sleep -Seconds 1
    }
  }
  return $false
}

Set-Location $ServerDir
try {
  Write-Log "e2e: preparing local server (port $Port)"

  if (-not (Test-Path "node_modules")) {
    Write-Log "e2e: installing server dependencies"
    & npm install
    if ($LASTEXITCODE -ne 0) { throw "npm install failed" }
  }

  $devVars = Join-Path $ServerDir ".dev.vars"
  if (Test-Path $devVars) {
    $HadDevVars = $true
    $DevVarsBackup = Join-Path $ServerDir ".dev.vars.e2e-backup"
    Move-Item -Force $devVars $DevVarsBackup
  }
  @(
    "COON_SERVER_NAME=coon-e2e",
    "COON_OWNER_EMAIL=owner@test.dev",
    "COON_MASTER_KEY=MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
    "COON_GITHUB_CLIENT_ID=test-client-id",
    "COON_GITHUB_CLIENT_SECRET=test-secret",
    "COON_E2E_ALLOW_TOKEN=$OwnerToken"
  ) | Set-Content -Path $devVars -Encoding ASCII

  $Wrangler = Join-Path $ServerDir "node_modules/.bin/wrangler.cmd"

  Remove-Item -Recurse -Force $Persist -ErrorAction SilentlyContinue
  New-Item -ItemType Directory -Force -Path ".wrangler" | Out-Null

  Write-Log "e2e: applying migrations"
  & $Wrangler d1 migrations apply coon --local --persist-to $Persist *> $MigrateLog
  if ($LASTEXITCODE -ne 0) {
    Write-Log "e2e: migrations failed; tail of ${MigrateLog}:"
    Get-Content $MigrateLog -Tail 40 | Write-Host
    throw "migrations failed"
  }

  Write-Log "e2e: starting wrangler dev"
  Remove-Item -Force $Log -ErrorAction SilentlyContinue
  Remove-Item -Force "$Log.err" -ErrorAction SilentlyContinue
  $node = (Get-Command node).Source
  $wranglerJs = Join-Path $ServerDir "node_modules/wrangler/bin/wrangler.js"
  # Starting node directly (not the .cmd shim) keeps one process to track and
  # makes the stdout/stderr redirect reliable on Windows PowerShell.
  $DevProcess = Start-Process -FilePath $node `
    -ArgumentList @($wranglerJs, "dev", "--local", "--port", $Port, "--persist-to", $Persist) `
    -WorkingDirectory $ServerDir `
    -RedirectStandardOutput $Log -RedirectStandardError "$Log.err" `
    -PassThru -WindowStyle Hidden

  if (-not (Wait-Health)) {
    Write-Log "e2e: server did not answer /health within 60s; tail of $Log and $Log.err:"
    if (Test-Path $Log) { Get-Content $Log -Tail 60 | Write-Host }
    if (Test-Path "$Log.err") { Get-Content "$Log.err" -Tail 60 | Write-Host }
    throw "server did not start"
  }

  $now = [DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds()
  $expires = $now + 86400000

  # One line: the cmd wrapper around wrangler truncates a --command argument at
  # the first newline, which D1 would report as "incomplete input".
  $seedSql = "INSERT INTO users (id,email,github_login,github_id,name,role,created_at,updated_at) VALUES " +
    "('$UserId','e2e-user@test.dev',NULL,NULL,NULL,'user',$now,$now)," +
    "('$WriteOnlyId','e2e-writeonly@test.dev',NULL,NULL,NULL,'user',$now,$now)," +
    "('$NoScopeId','e2e-noscope@test.dev',NULL,NULL,NULL,'user',$now,$now); " +
    "INSERT INTO sessions (token_hash,user_id,created_at,expires_at) " +
    "SELECT '$(Get-Sha256Hex $OwnerToken)', id, $now, $expires FROM users WHERE email='owner@test.dev'; " +
    "INSERT INTO sessions (token_hash,user_id,created_at,expires_at) VALUES " +
    "('$(Get-Sha256Hex $UserToken)','$UserId',$now,$expires)," +
    "('$(Get-Sha256Hex $WriteOnlyToken)','$WriteOnlyId',$now,$expires)," +
    "('$(Get-Sha256Hex $NoScopeToken)','$NoScopeId',$now,$expires);"

  Write-Log "e2e: seeding slots and sessions"
  & $Wrangler d1 execute coon --local --persist-to $Persist --command $seedSql *> $SeedLog
  if ($LASTEXITCODE -ne 0) {
    Write-Log "e2e: seeding failed; tail of ${SeedLog}:"
    Get-Content $SeedLog -Tail 40 | Write-Host
    throw "seeding failed"
  }

  try {
    Invoke-RestMethod -Method Get -Uri "$Base/api/v1/me" `
      -Headers @{ Authorization = "Bearer $OwnerToken" } | Out-Null
  } catch {
    Write-Log "e2e: the seeded owner session does not authenticate; tail of $Log and $Log.err:"
    if (Test-Path $Log) { Get-Content $Log -Tail 40 | Write-Host }
    if (Test-Path "$Log.err") { Get-Content "$Log.err" -Tail 40 | Write-Host }
    throw "owner session rejected"
  }

  Write-Log "e2e: seeding project, apps, environments and scopes through the admin API"
  $project = Invoke-Api -Method Post -Path "/api/v1/admin/projects" -Body (@{ name = $ProjectName } | ConvertTo-Json)
  $projectId = $project.id
  Invoke-Api -Method Post -Path "/api/v1/admin/projects/$projectId/apps" -Body (@{ name = "api" } | ConvertTo-Json) | Out-Null
  Invoke-Api -Method Post -Path "/api/v1/admin/projects/$projectId/apps" -Body (@{ name = "web" } | ConvertTo-Json) | Out-Null
  Invoke-Api -Method Post -Path "/api/v1/admin/projects/$projectId/environments" `
    -Body (@{ name = "dev"; fileType = ".dev.vars" } | ConvertTo-Json) | Out-Null
  Invoke-Api -Method Post -Path "/api/v1/admin/projects/$projectId/environments" `
    -Body (@{ name = "prod"; fileType = ".env" } | ConvertTo-Json) | Out-Null

  function Set-Scope([string]$TargetUser, [bool]$CanRead, [bool]$CanWrite) {
    $body = @{
      userId    = $TargetUser
      projectId = $projectId
      canRead   = $CanRead
      canWrite  = $CanWrite
      appIds    = @()
    } | ConvertTo-Json
    Invoke-Api -Method Put -Path "/api/v1/admin/scopes" -Body $body | Out-Null
  }

  # e2e-user: full project access (sync/push/conflict scenarios).
  Set-Scope $UserId $true $true
  # write-only users: a visible project whose env read is forbidden (403 / exit 3
  # on sync, --force hint on push). A user with literally no scope has no visible
  # project at all, which the CLI reports as NOT_FOUND/exit 1 (plans/10 step 3).
  Set-Scope $WriteOnlyId $false $true
  Set-Scope $NoScopeId $false $true

  Write-Log "e2e: running integration tests"
  if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    foreach ($candidate in @("C:\Program Files\Go\bin", "/usr/local/go/bin")) {
      if (Test-Path (Join-Path $candidate "go.exe")) {
        $env:PATH = "$candidate;$env:PATH"
        break
      }
    }
  }
  if (-not (Get-Command go -ErrorAction SilentlyContinue)) { throw "go not found on PATH" }

  Set-Location (Join-Path $Root "cli")

  $env:COON_E2E_URL = $Base
  $env:COON_E2E_TOKEN = $OwnerToken
  $env:COON_E2E_USER_TOKEN = $UserToken
  $env:COON_E2E_WRITEONLY_TOKEN = $WriteOnlyToken
  $env:COON_E2E_NOSCOPE_TOKEN = $NoScopeToken
  $env:COON_E2E_PROJECT = $ProjectName

  & go test -tags=integration -count=1 ./internal/e2e
  $status = $LASTEXITCODE

  if ($status -eq 0) {
    Write-Log "e2e: PASS"
  } else {
    Write-Log "e2e: FAIL (exit $status); tail of ${Log}:"
    $logPath = Join-Path $ServerDir $Log
    if (Test-Path $logPath) { Get-Content $logPath -Tail 60 | Write-Host }
    $errPath = "$logPath.err"
    if (Test-Path $errPath) { Get-Content $errPath -Tail 60 | Write-Host }
  }
} catch {
  $status = 1
  Write-Log "e2e: FAIL - $($_.Exception.Message)"
} finally {
  Stop-Server
  Restore-DevVars
  Set-Location $OriginalLocation
}

exit $status
