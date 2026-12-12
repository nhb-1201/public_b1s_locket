# start-local-doh.ps1 - Run LocketGold DoH on the shop owner's local PC.
# Local machine bears supplemental DNS load via Cloudflare Tunnel (free,
# no Worker requests). Cloudflare keeps only the small backend API.
#
# Tunnel: b1steam-doh-local -> https://locket-doh.b1s.id.vn
# Proxy : b1s-proxy.exe (built from proxy/) on STATIC_PORT 18080.
# Auto-start with Windows: run the schtasks line at the bottom once.
param(
  [string]$LocalDir = "C:\Users\Administrator\b1s-local-doh",
  [string]$RepoRoot = "D:\gcmo-project\public_b1s_locket",
  [switch]$Rebuild
)

$ErrorActionPreference = "Continue"
$exe = Join-Path $LocalDir "b1s-proxy.exe"
$proxyDir = Join-Path $RepoRoot "proxy"

if (-not (Test-Path $exe) -or $Rebuild) {
  Write-Host "[local-doh] Building b1s-proxy.exe ..."
  Push-Location $proxyDir
  go build -o $exe .
  Pop-Location
  if (-not (Test-Path $exe)) { throw "Build failed - check Go and proxy/ folder." }
}

function Test-PortListen([int]$Port) {
  return [bool](Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue)
}

# Local DoH proxy (only static server :18080 is needed; MITM :18443 unused).
# Path token: sinh 1 lan tu dong, luu o file local (khong commit repo).
# Ho so iOS moi se dung ServerURL https://locket-doh.b1s.id.vn/<token>/fly/dns-query
$tokenFile = Join-Path $LocalDir "doh-token.txt"
if (-not (Test-Path $tokenFile)) {
  $bytes = New-Object byte[] 24
  [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
  $token = ($bytes | ForEach-Object { $_.ToString("x2") }) -join ""
  Set-Content -Path $tokenFile -Value $token -Encoding ascii -NoNewline
  Write-Host "[local-doh] Da tao path token moi (luu tai doh-token.txt)"
}
$env:DOH_PATH_TOKEN = (Get-Content $tokenFile -Raw).Trim()
$env:GOMEMLIMIT = "768MiB"

if (-not (Test-PortListen 18080)) {
  $env:FLY_PROXY_IP = "50.31.246.73"
  $env:ROOT_CA_FILE = Join-Path $RepoRoot "ca\root-ca.crt"
  $env:ROOT_CA_KEY_FILE = "D:\gcmo-project\b1steam-dns-separate\certs\b1steam-root-ca.key"
  $env:STATIC_PORT = "18080"
  $env:PORT = "18443"
  Start-Process -FilePath $exe -WindowStyle Hidden `
    -RedirectStandardOutput (Join-Path $LocalDir "proxy-out.log") `
    -RedirectStandardError (Join-Path $LocalDir "proxy-err.log")
  Write-Host "[local-doh] Started local proxy on :18080"
} else {
  Write-Host "[local-doh] Local proxy already running (:18080)"
}

# Cloudflare Tunnel (dedicated config, does not touch the qlsv tunnel).
if (-not (Test-PortListen 20242)) {
  $cf = "C:\Program Files (x86)\cloudflared\cloudflared.exe"
  $cfg = Join-Path $LocalDir "tunnel-config.yml"
  Start-Process -FilePath $cf -ArgumentList @("tunnel", "--config", $cfg, "run") -WindowStyle Hidden `
    -RedirectStandardOutput (Join-Path $LocalDir "tunnel-out.log") `
    -RedirectStandardError (Join-Path $LocalDir "tunnel-err.log")
  Write-Host "[local-doh] Started tunnel b1steam-doh-local"
} else {
  Write-Host "[local-doh] Tunnel already running (metrics :20242)"
}

Start-Sleep -Seconds 3
try {
  $h = Invoke-RestMethod -Uri "http://127.0.0.1:18080/$env:DOH_PATH_TOKEN/health/fly" -TimeoutSec 10
  Write-Host "[local-doh] Local DoH OK - answerMatches=$($h.detail.answerMatches)"
} catch {
  Write-Warning "[local-doh] Local health failed: $($_.Exception.Message) - see proxy-err.log"
}
Write-Host "[local-doh] Public DoH URL (co token path): https://locket-doh.b1s.id.vn/$env:DOH_PATH_TOKEN/fly/dns-query"

# Auto-start with Windows (run once):
#   schtasks /create /tn B1sLocalDoH /tr "powershell -ExecutionPolicy Bypass -WindowStyle Hidden -File D:\gcmo-project\public_b1s_locket\scripts\start-local-doh.ps1" /sc ONLOGON /rl LIMITED /f
