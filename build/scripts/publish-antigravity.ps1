# Publish Antigravity downloads only. Existing files and update manifests are never overwritten.
param([string]$PackageDirectory, [string]$Config)
$ErrorActionPreference = 'Stop'
$buildRoot = Split-Path -Parent $PSScriptRoot
$root = Split-Path -Parent $buildRoot
if (-not $Config) { $Config = Join-Path $buildRoot 'publish.config.json' }
if (-not $PackageDirectory) { $PackageDirectory = Join-Path $buildRoot 'dist/antigravity' }
$sha = git -C $root rev-parse --verify HEAD
if ($LASTEXITCODE -or $sha -cnotmatch '^[0-9a-f]{40}$') { throw 'Unknown CodexRM source revision.' }
$main = git -C $root ls-remote --exit-code origin refs/heads/main
if ($LASTEXITCODE -or $main -cne "$sha`trefs/heads/main") { throw 'Only the current origin/main revision can be published.' }
$cfg = Get-Content -LiteralPath $Config -Raw -Encoding UTF8 | ConvertFrom-Json
$target = & (Join-Path $PSScriptRoot 'get-rm-target.ps1') -RM $cfg.rm
if (-not $target.Server.StartsWith('https://', [StringComparison]::OrdinalIgnoreCase)) { throw 'Antigravity downloads require HTTPS.' }
$dir = ([string]$cfg.rm.updateDir).TrimEnd('/')
$owner = if ($cfg.rm.owner) { [string]$cfg.rm.owner } else { 'codexrm' }
if ($dir -notmatch '^(/[A-Za-z0-9_.-]+)+$' -or @($dir.Split('/') | Where-Object { $_ -in @('.', '..') }).Count -or
    $owner -notmatch '^[A-Za-z_][A-Za-z0-9_-]*$') { throw 'Invalid download directory or service owner.' }
$options = @('-o', 'BatchMode=yes', '-o', 'ConnectTimeout=10')
Add-Type -AssemblyName System.IO.Compression
Add-Type -AssemblyName System.IO.Compression.FileSystem
$id = [Guid]::NewGuid().ToString('N')
$assets = foreach ($os in @('windows', 'linux')) {
    $name = "CodexRM-AGY-$os-amd64-$($sha.Substring(0, 12)).zip"
    $file = Get-Item -LiteralPath (Join-Path $PackageDirectory $name)
    $zip = [IO.Compression.ZipFile]::OpenRead($file.FullName)
    try {
        $source = $zip.GetEntry('SOURCES.txt')
        if (-not $source -or $source.Length -gt 200) { throw "Missing or invalid source provenance in $name." }
        $reader = New-Object IO.StreamReader($source.Open())
        try { $provenance = $reader.ReadToEnd().Trim() } finally { $reader.Dispose() }
        if ($provenance -cne "github.com/CyL-Cly/CodexRM $sha") { throw "Wrong source revision in $name." }
    } finally { $zip.Dispose() }
    [pscustomobject]@{
        Name = $name
        File = $file.FullName
        SHA256 = (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
        Stage = "$dir/.agy-stage-$id-$os"
        Public = "$dir/$name"
        Url = "$($target.Server)/updates/$name"
    }
}
$preflight = @("test -d '$dir'", "test ! -L '$dir'", "test -w '$dir'") + @($assets | ForEach-Object { "test ! -e '$($_.Public)' && test ! -L '$($_.Public)'" })
& ssh @options $target.SshTarget ($preflight -join ' && ')
if ($LASTEXITCODE) { throw 'RM download path is unavailable or a versioned AGY package already exists.' }
$verified = $false
try {
    foreach ($asset in $assets) {
        & scp @options -q $asset.File "$($target.SshTarget):$($asset.Stage)"
        if ($LASTEXITCODE) { throw "Upload failed: $($asset.Name)" }
    }
    $activate = foreach ($asset in $assets) {
        "printf '%s  %s\n' '$($asset.SHA256)' '$($asset.Stage)' | sha256sum --check --status && chown '$owner' '$($asset.Stage)' && chmod 0644 '$($asset.Stage)' && ln -T -- '$($asset.Stage)' '$($asset.Public)'"
    }
    & ssh @options $target.SshTarget ($activate -join ' && ')
    if ($LASTEXITCODE) { throw 'Staged AGY downloads did not pass verification or could not be activated.' }
    foreach ($asset in $assets) {
        $download = [IO.Path]::GetTempFileName()
        try {
            Invoke-WebRequest -UseBasicParsing -Uri $asset.Url -TimeoutSec 180 -OutFile $download
            if ((Get-FileHash -LiteralPath $download -Algorithm SHA256).Hash.ToLowerInvariant() -cne $asset.SHA256) {
                throw "Public download checksum mismatch: $($asset.Name)"
            }
        } finally { Remove-Item -LiteralPath $download -Force }
    }
    $verified = $true
    $assets | Select-Object Url, SHA256
} finally {
    $cleanup = foreach ($asset in $assets) {
        if (-not $verified) { "if test '$($asset.Public)' -ef '$($asset.Stage)'; then rm -f -- '$($asset.Public)' || exit; fi" }
        "rm -f -- '$($asset.Stage)' || exit"
    }
    & ssh @options $target.SshTarget ($cleanup -join '; ')
    if ($LASTEXITCODE) { Write-Warning 'Could not finish cleaning up the uniquely staged AGY files on RM.' }
}
