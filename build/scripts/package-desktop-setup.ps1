param(
    [string]$InputDir,
    [string]$OutputPath,
    [string]$InnoCompiler,
    [string]$UpdateOrigin,
    [switch]$SkipUpdateOrigin,
    [switch]$DevBuild,
    [string[]]$ExtraIsccArgs = @()
)
$ErrorActionPreference = 'Stop'
$buildRoot = Split-Path -Parent $PSScriptRoot
. (Join-Path $PSScriptRoot 'client-install.ps1')
. (Join-Path $PSScriptRoot 'release-update-flags.ps1')
if ($SkipUpdateOrigin -and !$DevBuild) { throw '-SkipUpdateOrigin requires -DevBuild.' }
if ($SkipUpdateOrigin -and $UpdateOrigin) { throw 'Use only one of -UpdateOrigin and -SkipUpdateOrigin.' }
$repoRoot = Split-Path -Parent $buildRoot
if (!$InputDir) { $InputDir = Join-Path $repoRoot 'output' }
if (!$OutputPath) { $OutputPath = Join-Path $repoRoot 'output\CodexRM-Desktop-Setup.exe' }
$InputDir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($InputDir)
$OutputPath = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputPath)
if ([IO.Path]::GetExtension($OutputPath) -ine '.exe') { throw 'Setup output must end in .exe.' }
$hostExe = Join-Path $InputDir 'CodexRM.exe'
$agent = Join-Path $InputDir 'codexrm-agent.exe'
foreach ($binary in @($hostExe, $agent, (Join-Path $InputDir 'WebView2Loader.dll'))) {
    if (!(Test-Path -LiteralPath $binary -PathType Leaf)) { throw "Missing $binary. Run build-desktop.ps1 first." }
    if ($binary -ieq $OutputPath) { throw 'Setup output must not overwrite an input file.' }
}
foreach ($asset in @('webview\index.html', 'webview\codexrm\capnweb-iife.js', 'webview\codexrm\preload-shim.js', 'webview\codexrm\overlay.js', 'webview\codexrm\overlay.css')) {
    if (!(Test-Path -LiteralPath (Join-Path $InputDir $asset) -PathType Leaf)) {
        throw "Missing staged asset $asset in $InputDir. Run build-desktop.ps1 first."
    }
}
if (!$SkipUpdateOrigin) {
    $origin = Resolve-DesktopUpdateOrigin $UpdateOrigin
    Assert-ReleaseOriginEmbedded $agent $origin
}
$hostInfo = Invoke-CodexRMAgentCommand -Binary $hostExe -Arguments @('--version') | ConvertFrom-Json
$version = [string]$hostInfo.versionName
if ($version -cnotmatch '^\d+\.\d+\.\d+$') { throw 'Invalid CodexRM Desktop version.' }
if ($version -cne (Get-CodexRMBinaryVersion $agent).versionName) { throw 'Desktop and Agent versions differ.' }
if (!$InnoCompiler) { $InnoCompiler = $env:INNO_ISCC }
if (!$InnoCompiler) {
    $command = Get-Command ISCC.exe -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($command) { $InnoCompiler = $command.Source }
}
if (!$InnoCompiler) {
    $locations = @($env:ProgramW6432, [Environment]::GetFolderPath('ProgramFilesX86'), (Join-Path $env:LOCALAPPDATA 'Programs'),
        (Join-Path $buildRoot '.work'), (Join-Path $buildRoot 'dist\local-lan\.tools'))
    foreach ($location in $locations) {
        if (!$location) { continue }
        $candidate = Join-Path $location 'Inno Setup 7\ISCC.exe'
        if (Test-Path -LiteralPath $candidate -PathType Leaf) { $InnoCompiler = $candidate; break }
    }
}
if (!$InnoCompiler -or !(Test-Path -LiteralPath $InnoCompiler -PathType Leaf)) {
    throw 'Inno Setup 7 not found. Pass -InnoCompiler or set INNO_ISCC.'
}
$outDir = Split-Path -Parent $OutputPath
[void][IO.Directory]::CreateDirectory($outDir)
$name = [IO.Path]::GetFileNameWithoutExtension($OutputPath)
$script = Join-Path $buildRoot 'installer\CodexRM-Desktop.iss'
& $InnoCompiler '/Q' "/DDesktopDir=$InputDir" "/DAppVersion=$version" "/O$outDir" "/F$name" @ExtraIsccArgs $script
if ($LASTEXITCODE -or !(Test-Path -LiteralPath $OutputPath -PathType Leaf)) {
    throw "Desktop setup build failed ($LASTEXITCODE)."
}
Write-Host "Built $OutputPath ($version)"
