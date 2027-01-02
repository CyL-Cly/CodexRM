param(
    [string]$OutputDir,
    [string]$SdkDir,
    [string]$GoExe,
    [string]$UpdateOrigin,
    [switch]$SkipUpdateOrigin,
    [string]$CodexAsar,
    [string]$WebviewDir,
    [string]$NodeExe,
    [switch]$SkipWebviewExtract
)
$ErrorActionPreference = 'Stop'
$buildRoot = Split-Path -Parent $PSScriptRoot
$root = Split-Path -Parent $buildRoot
. (Join-Path $PSScriptRoot 'release-update-flags.ps1')
. (Join-Path $PSScriptRoot 'client-install.ps1')
if (!$OutputDir) { $OutputDir = Join-Path $buildRoot 'bin\desktop' }
if (!$SdkDir) { $SdkDir = Join-Path $buildRoot '.work\webview2-sdk' }
$OutputDir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputDir)
$SdkDir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($SdkDir)

function Initialize-DesktopSdk([string]$Directory) {
    $files = @('build/native/include/WebView2.h', 'build/native/x64/WebView2Loader.dll')
    if ((Test-Path -LiteralPath (Join-Path $Directory $files[0]) -PathType Leaf) -and
        (Test-Path -LiteralPath (Join-Path $Directory $files[1]) -PathType Leaf)) { return }
    $version = '1.0.4402.50'
    $url = "https://api.nuget.org/v3-flatcontainer/microsoft.web.webview2/$version/microsoft.web.webview2.$version.nupkg"
    [void][IO.Directory]::CreateDirectory($Directory)
    $package = Join-Path $Directory "webview2-$PID.nupkg"
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    try {
        Write-Host "Downloading Microsoft.Web.WebView2 $version from NuGet"
        Invoke-WebRequest -Uri $url -OutFile $package -UseBasicParsing
        $archive = [IO.Compression.ZipFile]::OpenRead($package)
        try {
            foreach ($name in $files) {
                $entry = $archive.GetEntry($name)
                if (!$entry) { throw "SDK package missing $name." }
                $path = Join-Path $Directory $name
                [void][IO.Directory]::CreateDirectory((Split-Path -Parent $path))
                [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, $path, $true)
            }
        } finally { $archive.Dispose() }
    } finally {
        if (Test-Path -LiteralPath $package) { Remove-Item -LiteralPath $package -Force }
    }
}

function Find-DesktopGo {
    $command = Get-Command 'go.exe' -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($command) { return $command.Source }
    $cache = $env:GOMODCACHE
    if (!$cache) {
        $goPath = if ($env:GOPATH) { $env:GOPATH.Split(';')[0] } else { Join-Path $HOME 'go' }
        $cache = Join-Path $goPath 'pkg\mod'
    }
    $modules = Join-Path $cache 'golang.org'
    $everything = Get-Command 'es.exe' -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    $dirs = @()
    if ($everything) { $dirs = @(& $everything.Source -parent $modules /ad 'toolchain@v0.0.1-go*.windows-amd64') }
    if (!$dirs.Count) {
        $dirs = @(Get-ChildItem -LiteralPath $modules -Directory -Filter 'toolchain@v0.0.1-go*.windows-amd64' -ErrorAction SilentlyContinue |
            Select-Object -ExpandProperty FullName)
    }
    $available = foreach ($dir in $dirs) {
        if ((Split-Path -Leaf $dir) -match '^toolchain@v0\.0\.1-go(\d+\.\d+(?:\.\d+)?)\.windows-amd64$') {
            $binary = Join-Path $dir 'bin\go.exe'
            if (Test-Path -LiteralPath $binary -PathType Leaf) {
                [PSCustomObject]@{ Version = [version]$Matches[1]; Binary = $binary }
            }
        }
    }
    $go = $available | Sort-Object Version -Descending | Select-Object -First 1
    if (!$go) { throw 'Go compiler unavailable. Add go.exe to PATH or pass -GoExe.' }
    return $go.Binary
}

if ($SkipUpdateOrigin -and $UpdateOrigin) { throw 'Use only one of -UpdateOrigin and -SkipUpdateOrigin.' }
$origin = ''
if (!$SkipUpdateOrigin) {
    try { $origin = Resolve-DesktopUpdateOrigin $UpdateOrigin }
    catch {
        if ($_.Exception.Message -notlike 'No Agent update origin configured.*') { throw }
        Write-Warning 'No release update origin configured. Building a local development binary.'
    }
}
if (!$GoExe) { $GoExe = Find-DesktopGo }
Initialize-DesktopSdk $SdkDir
[void][IO.Directory]::CreateDirectory($OutputDir)
$agent = Join-Path $OutputDir 'codexrm-agent.exe'
$flags = '-s -w -H=windowsgui'
if ($origin) { $flags += Get-ReleaseUpdateLinkerFlags $origin }
$oldWork, $oldOS, $oldArch, $oldCGO = $env:GOWORK, $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
try {
    $env:GOWORK = 'off'
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    & $GoExe -C $root build -mod=readonly -trimpath -buildvcs=false -ldflags $flags -o $agent ./cmd/codexrm-agent
    if ($LASTEXITCODE) { throw "Agent build failed ($LASTEXITCODE)." }
} finally {
    $env:GOWORK, $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $oldWork, $oldOS, $oldArch, $oldCGO
}
if ($origin) { Assert-ReleaseOriginEmbedded $agent $origin }
$version = (Get-CodexRMBinaryVersion $agent).versionName
& (Join-Path $root 'desktop\winhost\build.ps1') -OutputDir $OutputDir -SdkDir $SdkDir -Version $version

if (!$SkipWebviewExtract) {
    if (!$NodeExe) {
        $nodeCmd = Get-Command 'node.exe' -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($nodeCmd) { $NodeExe = $nodeCmd.Source }
        elseif (Test-Path -LiteralPath 'D:\Program Files\nodejs\node.exe' -PathType Leaf) { $NodeExe = 'D:\Program Files\nodejs\node.exe' }
        else { throw 'Node.js runtime unavailable. Pass -NodeExe to extract Codex webview assets.' }
    }
    if (!$WebviewDir) { $WebviewDir = Join-Path $OutputDir 'webview' }
    $WebviewDir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($WebviewDir)
    if (Test-Path -LiteralPath $WebviewDir) {
        $safeParent = [IO.Path]::GetFullPath((Join-Path $root 'build')) + [IO.Path]::DirectorySeparatorChar
        $fullTarget = [IO.Path]::GetFullPath($WebviewDir)
        if (!$fullTarget.StartsWith($safeParent, [StringComparison]::OrdinalIgnoreCase) -and
            $fullTarget -ne [IO.Path]::GetFullPath((Join-Path $OutputDir 'webview'))) {
            throw "Refusing to clean unexpected WebviewDir outside build tree: $WebviewDir"
        }
        Remove-Item -LiteralPath $fullTarget -Recurse -Force
    }
    $extractScript = Join-Path $root 'desktop\scripts\extract-codex-app.mjs'
    $extractArgs = @($extractScript, '--out', $WebviewDir)
    if ($CodexAsar) { $extractArgs += @('--asar', $CodexAsar) }
    & $NodeExe @extractArgs
    if ($LASTEXITCODE) { throw "Codex webview extraction failed ($LASTEXITCODE)." }
}
foreach ($required in @('index.html', 'codexrm\capnweb-iife.js', 'codexrm\project-catalog.js', 'codexrm\model-catalog.js', 'codexrm\preload-shim.js', 'codexrm\overlay.js', 'codexrm\overlay.css')) {
    $checkBase = if ($WebviewDir) { $WebviewDir } else { Join-Path $OutputDir 'webview' }
    if (!(Test-Path -LiteralPath (Join-Path $checkBase $required) -PathType Leaf)) {
        throw "Desktop webview staging is missing $required. Run build-desktop.ps1 without -SkipWebviewExtract."
    }
}
