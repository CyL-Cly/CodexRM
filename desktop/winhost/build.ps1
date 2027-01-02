param(
    [string]$OutputDir,
    [string]$SdkDir,
    [string]$Version
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
if (!$OutputDir) { $OutputDir = Join-Path $root 'build\bin\desktop' }
if (!$SdkDir) { $SdkDir = Join-Path $root 'build\.work\webview2-sdk' }
$OutputDir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputDir)
$SdkDir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($SdkDir)
$include = Join-Path $SdkDir 'build\native\include'
$loader = Join-Path $SdkDir 'build\native\x64\WebView2Loader.dll'
if (!(Test-Path -LiteralPath (Join-Path $include 'WebView2.h') -PathType Leaf) -or
    !(Test-Path -LiteralPath $loader -PathType Leaf)) {
    throw 'WebView2 SDK missing. Run build\scripts\build-desktop.ps1 or set -SdkDir.'
}
if (!$Version) {
    . (Join-Path $root 'build\scripts\client-install.ps1')
    foreach ($dir in @($OutputDir, (Join-Path $root 'build\bin'))) {
        $agent = Join-Path $dir 'codexrm-agent.exe'
        if (Test-Path -LiteralPath $agent -PathType Leaf) {
            $Version = (Get-CodexRMBinaryVersion $agent).versionName
            break
        }
    }
    if (!$Version) { $Version = '0.0.0' }
}
if ($Version -cnotmatch '^\d{1,5}\.\d{1,5}\.\d{1,5}$') { throw 'Expected a numeric major.minor.patch version.' }
$parts = $Version.Split('.')
$compiler = (Get-Command x86_64-w64-mingw32-g++.exe -CommandType Application -ErrorAction Stop).Source
$windres = Join-Path (Split-Path -Parent $compiler) 'windres.exe'
[void][IO.Directory]::CreateDirectory($OutputDir)
$resource = Join-Path $OutputDir "app-$PID.o"
$hostExe = Join-Path $OutputDir 'CodexRM.exe'
$flags = @('-std=c++17', '-O2', '-mwindows', '-municode', '-static', '-s',
    '-ffunction-sections', '-fdata-sections', '-Wl,--gc-sections', '-Wl,-T,app.ld', '-Wall', '-Wextra', '-Werror',
    '-DUNICODE', '-D_UNICODE', '-D_WIN32_WINNT=0x0A00', '-DWINVER=0x0A00', "-DDESKTOP_VERSION=$Version")
Push-Location -LiteralPath $PSScriptRoot
try {
    & $windres "-DVERSION_MAJOR=$($parts[0])" "-DVERSION_MINOR=$($parts[1])" "-DVERSION_PATCH=$($parts[2])" `
        "-DDESKTOP_VERSION=$Version" -i app.rc -O coff -o $resource
    if ($LASTEXITCODE) { throw "windres failed ($LASTEXITCODE)." }
    & $compiler @flags -isystem $include main.cpp $resource -o $hostExe -ldwmapi -lcomctl32 -lshlwapi -lshell32 -lole32 -luuid -ladvapi32 -lgdi32 -luser32
    if ($LASTEXITCODE) { throw "Desktop host build failed ($LASTEXITCODE)." }
    Copy-Item -LiteralPath $loader -Destination $OutputDir -Force
    Write-Host "Built $hostExe ($Version, $((Get-Item -LiteralPath $hostExe).Length) bytes)"
} finally {
    if (Test-Path -LiteralPath $resource) { Remove-Item -LiteralPath $resource -Force }
    Pop-Location
}
