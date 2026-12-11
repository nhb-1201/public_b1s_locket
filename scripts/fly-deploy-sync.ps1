# fly-deploy-sync.ps1 — wrapper PowerShell cho fly-deploy-sync.mjs
# Ví dụ:
#   .\scripts\fly-deploy-sync.ps1 -DryRun
#   .\scripts\fly-deploy-sync.ps1
#   .\scripts\fly-deploy-sync.ps1 --app b1steam-locketgold
param(
  [string[]]$Rest
)

$ErrorActionPreference = 'Stop'
$env:Path = [System.Environment]::GetEnvironmentVariable('Path','Machine') + ';' + [System.Environment]::GetEnvironmentVariable('Path','User')

$script = Join-Path $PSScriptRoot 'fly-deploy-sync.mjs'
node $script @Rest
exit $LASTEXITCODE
