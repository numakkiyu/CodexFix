#Requires -RunAsAdministrator
[CmdletBinding()]
param([switch]$Uninstall)
$ErrorActionPreference='Stop'
$serviceName = 'CodexFix'
$installDir = Join-Path $env:ProgramFiles 'CodexFix'
$installed = Join-Path $installDir 'CodexFix.exe'
$servicePath = '"{0}" service' -f $installed
$existing = Get-CimInstance -ClassName Win32_Service -Filter "Name='CodexFix'"
function Invoke-CodexFixSC {
    & "$env:SystemRoot\System32\sc.exe" @args
    if ($LASTEXITCODE -ne 0) { throw "Service command failed, code $LASTEXITCODE" }
}
if ($Uninstall) {
    if (!$existing) { Write-Host 'CodexFix is not installed.'; return }
    if ($existing.PathName -ne $servicePath) { throw 'Unexpected service path. No changes made.' }
    Stop-Service -Name $serviceName
    Invoke-CodexFixSC delete $serviceName
    Write-Host 'Service removed. Program files and settings are retained.'
    return
}
if ($existing) {throw 'Service already registered. Run -Uninstall before replacing the executable.'}
$binary = Join-Path $PSScriptRoot 'CodexFix.exe'
if (!(Test-Path -LiteralPath $binary -PathType Leaf)) {throw 'Missing CodexFix.exe'}
$busy=Get-NetTCPConnection -State Listen -ErrorAction SilentlyContinue | Where-Object { $_.LocalPort -in @(17861,17862) }
if ($busy) {throw 'Close the portable instance or free ports 17861 and 17862 first.'}
foreach ($path in @($installDir,'C:\ProgramData\CodexFix')) {
    if (Test-Path -LiteralPath $path) {
        $entry=Get-Item -LiteralPath $path
        if (!$entry.PSIsContainer -or ($entry.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'Invalid service directory' }
        $owner=(Get-Acl -LiteralPath $path).GetOwner([System.Security.Principal.SecurityIdentifier]).Value
        if ($owner -notin @('S-1-5-18','S-1-5-32-544')) {throw 'Existing directory owner must be SYSTEM or Administrators'}
    } else {
        New-Item -ItemType Directory -Path $path | Out-Null
    }
    $acl=New-Object System.Security.AccessControl.DirectorySecurity
    $acl.SetSecurityDescriptorSddlForm('O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)')
    Set-Acl -LiteralPath $path -AclObject $acl
}
if (Test-Path -LiteralPath $installed) {
    $entry=Get-Item -LiteralPath $installed
    if ($entry.Attributes -band [IO.FileAttributes]::ReparsePoint) {throw 'Unexpected executable link'}
    if ((Get-FileHash -LiteralPath $installed).Hash -ne (Get-FileHash -LiteralPath $binary).Hash) {throw 'Move old installed binary before upgrading.'}
} else {
    Copy-Item -LiteralPath $binary -Destination $installed
}
New-Service -Name $serviceName -BinaryPathName $servicePath -DisplayName 'CodexFix' -StartupType Automatic -DependsOn 'Tcpip' -Description 'Local Codex to YLS compatibility proxy' | Out-Null
try {
    Invoke-CodexFixSC failure $serviceName reset= 86400 actions= restart/1000/restart/2000/restart/3000
    Invoke-CodexFixSC failureflag $serviceName 1
    Start-Service -Name $serviceName
    Start-Sleep -Seconds 2
    if ((Get-Service -Name $serviceName).Status -ne 'Running') {throw 'Service did not remain running.'}
} catch {
    Stop-Service -Name $serviceName -ErrorAction SilentlyContinue
    Invoke-CodexFixSC delete $serviceName
    throw
}
Write-Host 'CodexFix installed. Codex configuration is unchanged.'

