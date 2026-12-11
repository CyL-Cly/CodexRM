# Build the standalone Antigravity downloads without touching any update manifests.
param([string]$OutputDirectory)
$ErrorActionPreference = 'Stop'
$buildRoot = Split-Path -Parent $PSScriptRoot
$root = Split-Path -Parent $buildRoot
$sha = git -C $root rev-parse --verify HEAD
if ($LASTEXITCODE -or $sha -cnotmatch '^[0-9a-f]{40}$') { throw 'Cannot identify the CodexRM source revision.' }
$dirty = git -C $root status --porcelain
if ($LASTEXITCODE -or $dirty) { throw 'Commit source changes before packaging Antigravity.' }
$shortSha = $sha.Substring(0, 12)
if (-not $OutputDirectory) { $OutputDirectory = Join-Path $buildRoot 'dist/antigravity' }
$OutputDirectory = [IO.Path]::GetFullPath($OutputDirectory)
[void][IO.Directory]::CreateDirectory($OutputDirectory)
Add-Type -AssemblyName System.IO.Compression
Add-Type -AssemblyName System.IO.Compression.FileSystem
$platforms = @(
    @{ OS='windows'; Binary='codexrm-agy-agent.exe'; Entry='codexrm-agy-agent.exe'; Name="CodexRM-AGY-windows-amd64-$shortSha.zip" },
    @{ OS='linux'; Binary='codexrm-agy-agent-linux-amd64'; Entry='codexrm-agy-agent'; Name="CodexRM-AGY-linux-amd64-$shortSha.zip" }
)
$pending = @{}
try {
    foreach ($platform in $platforms) {
        $archive = Join-Path $OutputDirectory $platform.Name
        if (Test-Path -LiteralPath $archive) { throw "Package already exists: $($platform.Name)" }
        $staged = "$archive.$([Guid]::NewGuid().ToString('N')).tmp"
        $pending[$archive] = $staged
        $targetLinux = $platform.OS -ceq 'linux'
        & (Join-Path $PSScriptRoot 'build.ps1') -Target Antigravity -Linux:$targetLinux
        $zip = [IO.Compression.ZipFile]::Open($staged, [IO.Compression.ZipArchiveMode]::Create)
        try {
            $files = @{
                $platform.Entry = Join-Path (Join-Path $buildRoot 'bin') $platform.Binary
                'README.md' = Join-Path $root 'docs/antigravity.md'
                'LICENSE' = Join-Path $root 'LICENSE'
            }
            if ($targetLinux) {
                foreach ($asset in (Get-ChildItem -LiteralPath (Join-Path $root 'deploy/antigravity') -File)) {
                    $files['deploy/antigravity/' + $asset.Name] = $asset.FullName
                }
            }
            foreach ($entry in @($files.Keys | Sort-Object)) {
                [void][IO.Compression.ZipFileExtensions]::CreateEntryFromFile($zip, $files[$entry], $entry)
            }
            $writer = New-Object IO.StreamWriter($zip.CreateEntry('SOURCES.txt').Open())
            try { $writer.WriteLine("github.com/CyL-Cly/CodexRM $sha") } finally { $writer.Dispose() }
        } finally { $zip.Dispose() }
    }
    $actual = git -C $root rev-parse --verify HEAD
    $dirty = git -C $root status --porcelain --untracked-files=no
    if ($actual -cne $sha -or $dirty -or $LASTEXITCODE) { throw 'Source changed while building the Antigravity packages.' }
    foreach ($archive in @($pending.Keys | Sort-Object)) {
        [IO.File]::Move($pending[$archive], $archive)
        Get-FileHash -LiteralPath $archive -Algorithm SHA256
    }
} finally {
    foreach ($staged in $pending.Values) {
        if (Test-Path -LiteralPath $staged -PathType Leaf) { Remove-Item -LiteralPath $staged -Force }
    }
}
