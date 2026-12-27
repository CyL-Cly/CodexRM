param(
    [string]$WebDir,
    [Parameter(Mandatory=$true)]$RM,
    [switch]$ValidateOnly
)
$ErrorActionPreference = 'Stop'
$rmTarget = & (Join-Path $PSScriptRoot 'get-rm-target.ps1') -RM $RM
$server = $rmTarget.Server
$sshTarget = $rmTarget.SshTarget
$installDir = $rmTarget.InstallDir
foreach ($command in @('ssh', 'scp', 'tar')) {
    if (-not (Get-Command $command -ErrorAction SilentlyContinue)) { throw "Required frontend deployment command missing: $command" }
}
$projectRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
if (-not $WebDir) { $WebDir = Join-Path $projectRoot 'web' }
$WebDir = [IO.Path]::GetFullPath($WebDir)
$files = @(& (Join-Path $projectRoot 'build/scripts/get-server-web-files.ps1') -WebDir $WebDir)
if ($ValidateOnly) { return }

$id = [Guid]::NewGuid().ToString('N')
$tempRoot = [IO.Path]::GetFullPath([IO.Path]::GetTempPath())
$workDir = Join-Path $tempRoot ('CodexRM-web-deploy-' + $id)
[void][IO.Directory]::CreateDirectory($workDir)
$archive = Join-Path $workDir ('.codexrm-web-' + $id + '.tar.gz')
$script = Join-Path $workDir ('.codexrm-web-' + $id + '.sh')
$backup = "$installDir/web.previous-$id"
$sshOptions = @('-o', 'BatchMode=yes', '-o', 'ConnectTimeout=10')
try {
    $hashes = @{}
    foreach ($file in $files) { $hashes[$file] = (Get-FileHash -LiteralPath (Join-Path $WebDir $file) -Algorithm SHA256).Hash }
    & tar -czf $archive -C $WebDir @files
    if ($LASTEXITCODE) { throw 'Could not package frontend assets.' }
    $archiveHash = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant()
    $activation = @'
#!/usr/bin/env bash
set -euo pipefail
root='__ROOT__'
id='__ID__'
archive="$root/.codexrm-web-$id.tar.gz"
stage="$root/.web-$id.next"
target="$root/web"
backup="$root/web.previous-$id"
printf '%s  %s\n' '__HASH__' "$archive" | sha256sum --check --status
test ! -e "$stage"
test ! -e "$backup"
install -d -m 0755 "$stage"
tar --extract --gzip --file "$archive" --directory "$stage" --no-same-owner
test -f "$stage/index.html"
test -f "$stage/app.js"
test -f "$stage/sw.js"
exec 9>"$root/.install.lock"
flock -x -w 20 9
if test -L "$target/release-history.json"; then
    cp -P -- "$target/release-history.json" "$stage/release-history.json"
fi
find "$stage" -type d -exec chmod 0755 {} +
find "$stage" -type f -exec chmod 0644 {} +
if test -e "$target"; then mv "$target" "$backup"; fi
if ! mv "$stage" "$target"; then
    if test -e "$backup"; then mv "$backup" "$target"; fi
    exit 1
fi
printf 'Frontend backup: %s\n' "$backup"
rm -f -- "$archive" "$0"
'@
    $activation = $activation.Replace('__ROOT__', $installDir).Replace('__ID__', $id).Replace('__HASH__', $archiveHash).Replace("`r`n", "`n")
    [IO.File]::WriteAllText($script, $activation + "`n", (New-Object Text.UTF8Encoding $false))
    & ssh @sshOptions $sshTarget "test -d '$installDir'"
    if ($LASTEXITCODE) { throw 'The RM installation directory is unavailable.' }
    & scp @sshOptions -q $archive $script "${sshTarget}:$installDir/"
    if ($LASTEXITCODE) { throw 'Could not upload frontend assets. The current frontend was not changed.' }
    & ssh @sshOptions $sshTarget ("bash '$installDir/" + [IO.Path]::GetFileName($script) + "'")
    if ($LASTEXITCODE) { throw "Could not activate the frontend. Previous files are retained at $backup if replacement started." }

    foreach ($file in $files) {
        $path = if ($file -eq 'index.html') { '/' } else { '/' + $file }
        $url = $server + $path + '?deploy=' + $id
        $download = Join-Path $workDir 'verify-download'
        Invoke-WebRequest -UseBasicParsing -Uri $url -Headers @{'Cache-Control'='no-cache'} -OutFile $download -TimeoutSec 30
        if ((Get-FileHash -LiteralPath $download -Algorithm SHA256).Hash -cne $hashes[$file]) {
            throw "Public frontend hash mismatch: $file. Previous files are retained at $backup."
        }
    }

    $prune = @'
set -euo pipefail
root='__ROOT__'
keep_backup='__BACKUP__'
test -d "$root"
if command -v flock >/dev/null 2>&1; then
    exec 9>"$root/.install.lock"
    flock -x -w 20 9
fi
find "$root" -mindepth 1 -maxdepth 1 -type d -regextype posix-extended -regex '.*/web\.previous-[0-9a-f]{32}' -printf '%T@ %p\n' |
    sort -k1,1nr -k2,2 |
    tail -n +4 |
    cut -d' ' -f2- |
    while IFS= read -r dir; do
        name="${dir##*/}"
        if [[ "$name" =~ ^web\.previous-[0-9a-f]{32}$ && "$dir" == "$root/$name" && "$dir" != "$keep_backup" && -d "$dir" && ! -L "$dir" ]]; then
            rm -rf --one-file-system -- "$dir"
        fi
    done
'@
    $prune = $prune.Replace('__ROOT__', $installDir).Replace('__BACKUP__', $backup).Replace("`r`n", "`n")
    $pruneCommand = "echo '" + [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($prune)) + "' | base64 -d | bash"
    & ssh @sshOptions $sshTarget $pruneCommand
    if ($LASTEXITCODE) { throw "Frontend deployed and verified at $server, but old web backup pruning failed (exit $LASTEXITCODE). Active frontend is unchanged." }
    Write-Host "RM frontend deployed and verified: $server ($($files.Count) assets)"
} finally {
    $resolvedWork = [IO.Path]::GetFullPath($workDir)
    if ($resolvedWork.StartsWith($tempRoot.TrimEnd('\') + '\', [StringComparison]::OrdinalIgnoreCase) -and
        [IO.Path]::GetFileName($resolvedWork) -ceq ('CodexRM-web-deploy-' + $id)) {
        Remove-Item -LiteralPath $resolvedWork -Recurse -Force
    }
}
