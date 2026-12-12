# check-local-doh.ps1 - Watchdog cho DoH local + tunnel.
# Tai khoan: kiem tra proxy local va tunnel con song khong; sap thi tu
# khoi dong lai. Dang ki theo lich 5 phut/lan (task B1sLocalDoHWatch).
$ErrorActionPreference = "Continue"
$LocalDir = "C:\Users\Administrator\b1s-local-doh"
$RepoRoot = "D:\gcmo-project\public_b1s_locket"
$tokenFile = Join-Path $LocalDir "doh-token.txt"
$tok = ""
if (Test-Path $tokenFile) { $tok = (Get-Content $tokenFile -Raw).Trim() }

function Url-Ok([string]$Url) {
  try {
    Invoke-RestMethod -Uri $Url -UserAgent 'CFNetwork/1410.0.3 Darwin/22.3.0' -TimeoutSec 10 | Out-Null
    return $true
  } catch { return $false }
}

function Test-Listen([int]$Port) {
  return [bool](Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue)
}

$localOk = $false
if ($tok) { $localOk = Url-Ok "http://127.0.0.1:18080/$tok/health/fly" }
$tunnelOk = Test-Listen 20242

if (-not $localOk -or -not $tunnelOk) {
  Write-Host "[watchdog] Phat hien dich vu sap (localOk=$localOk tunnelOk=$tunnelOk) - khoi dong lai..."
  & (Join-Path $RepoRoot "scripts\start-local-doh.ps1")
  exit 0
}

# Local + tunnel deu song nhung public chet -> khoi dong lai tunnel.
if ($tok) {
  $pubOk = Url-Ok "https://doh.b1s.id.vn/$tok/health/fly"
  if (-not $pubOk) {
    Write-Host "[watchdog] Public chet du local song - khoi dong lai tunnel..."
    Get-CimInstance Win32_Process -Filter "Name='cloudflared.exe'" |
      Where-Object { $_.CommandLine -like '*b1s-local-doh*' } |
      ForEach-Object { Stop-Process -Id $_.ProcessId -Force }
    Start-Sleep -Seconds 2
    & (Join-Path $RepoRoot "scripts\start-local-doh.ps1")
  }
}
