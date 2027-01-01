# Deployment checks replace network commands; no remote host is contacted.
$ErrorActionPreference = 'Stop'
$tempRoot = [IO.Path]::GetFullPath([IO.Path]::GetTempPath())
$testRoot = Join-Path $tempRoot ('CodexRM-web-tests-' + [Guid]::NewGuid().ToString('N'))
$webDir = Join-Path $testRoot 'web'
[void][IO.Directory]::CreateDirectory((Join-Path $webDir 'icons'))
$files = @('index.html','app.js','chat-markdown.js','chat-markdown-LICENSE.txt','styles.css','dsh-theme.css','dsh-LICENSE.txt','pwa.js','secure-relay.js','sw.js','theme.js','manifest.webmanifest','robots.txt','favicon.ico','apple-touch-icon.png','icons/icon.svg','icons/icon-192.png','icons/icon-512.png','icons/maskable-512.png')
foreach ($file in $files) { Set-Content -LiteralPath (Join-Path $webDir $file) -Value ('fixture:' + $file) -Encoding UTF8 }
Set-Content -LiteralPath (Join-Path $webDir 'app.test.mjs') -Value 'test only'
Set-Content -LiteralPath (Join-Path $webDir 'private.json') -Value 'not a web asset'
$bashCmd = Get-Command bash -ErrorAction SilentlyContinue
$bashExe = if ($bashCmd) { $bashCmd.Source } else { $null }
$rmConfig = [pscustomobject]@{server='https://rm.example/base';sshTarget='test-rm';installDir='/opt/codexrm'}
$state = @{calls=(New-Object Collections.Generic.List[string]);mode='success';remoteRoot=(Join-Path $testRoot 'remote');bashExe=$bashExe;simulateFs=($null -ne $bashExe)}

function Reset-FixtureRemote {
    $remote = $state.remoteRoot
    if (Test-Path -LiteralPath $remote) { Remove-Item -LiteralPath $remote -Recurse -Force }
    foreach ($d in @('web', 'bin', 'data', 'backups', 'web.previous', 'protected-target')) {
        New-Item -ItemType Directory -Path (Join-Path $remote $d) -Force | Out-Null
    }
    Set-Content -LiteralPath (Join-Path $remote 'protected-target/keep.txt') -Value 'must survive' -Encoding UTF8
    Set-Content -LiteralPath (Join-Path $remote 'web/index.html') -Value 'previous live' -Encoding UTF8
    (Get-Item -LiteralPath (Join-Path $remote 'web')).LastWriteTimeUtc = [datetime]'2026-01-06T00:00:00Z'
    $hexIds = @('11111111111111111111111111111111','22222222222222222222222222222222','33333333333333333333333333333333','44444444444444444444444444444444','55555555555555555555555555555555')
    for ($i = 0; $i -lt $hexIds.Count; $i++) {
        $p = Join-Path $remote ('web.previous-' + $hexIds[$i])
        New-Item -ItemType Directory -Path $p | Out-Null
        Set-Content -LiteralPath (Join-Path $p 'index.html') -Value ('old:' + $hexIds[$i]) -Encoding UTF8
        (Get-Item -LiteralPath $p).LastWriteTimeUtc = ([datetime]'2026-01-01T00:00:00Z').AddSeconds($i + 1)
    }
    $old = [datetime]'2020-01-01T00:00:00Z'
    foreach ($decoy in @('web.previous-v0.6.4-5-20261116','web.previous-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','web.previous-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA','web.previous-zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz','web.previous-short')) {
        $p = Join-Path $remote $decoy
        New-Item -ItemType Directory -Path $p | Out-Null
        (Get-Item -LiteralPath $p).LastWriteTimeUtc = $old
    }
    $state.hasSymlink = $false
    try {
        New-Item -ItemType SymbolicLink -Path (Join-Path $remote 'web.previous-66666666666666666666666666666666') -Target (Join-Path $remote 'protected-target') -ErrorAction Stop | Out-Null
        (Get-Item -LiteralPath (Join-Path $remote 'web.previous-66666666666666666666666666666666')).LastWriteTimeUtc = $old
        $state.hasSymlink = $true
    } catch {}
}

function Assert-PruneKeepsExpected {
    param([string]$NewId)
    $remote = $state.remoteRoot
    $survivingHex = @(Get-ChildItem -LiteralPath $remote -Directory | Where-Object { $_.Name -cmatch '^web\.previous-[0-9a-f]{32}$' -and -not ($_.Attributes -band [IO.FileAttributes]::ReparsePoint) } | ForEach-Object Name | Sort-Object)
    $expectedHex = @("web.previous-$NewId", 'web.previous-44444444444444444444444444444444', 'web.previous-55555555555555555555555555555555') | Sort-Object
    if (($survivingHex -join ',') -cne ($expectedHex -join ',')) {
        throw "Prune retained unexpected hex backups: $($survivingHex -join ',')"
    }
    foreach ($keep in @('web', 'bin', 'data', 'backups', 'web.previous', 'protected-target', 'web.previous-v0.6.4-5-20261116', 'web.previous-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'web.previous-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA', 'web.previous-zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz', 'web.previous-short')) {
        if (-not (Test-Path -LiteralPath (Join-Path $remote $keep) -PathType Container)) { throw "Prune removed protected path: $keep" }
    }
    if (-not (Test-Path -LiteralPath (Join-Path $remote 'protected-target/keep.txt') -PathType Leaf)) { throw 'Prune removed protected target contents.' }
    if ($state.hasSymlink -and -not (Test-Path -LiteralPath (Join-Path $remote 'web.previous-66666666666666666666666666666666'))) {
        throw 'Prune removed a symlinked web.previous directory.'
    }
}

function ssh {
    $cmd = [string]$args[-1]
    if ($cmd -match "^echo '([A-Za-z0-9+/=]+)' \| base64 -d \| bash$") {
        $state.calls.Add('prune')
        if ($state.mode -eq 'prune failure' -or -not $state.simulateFs) { $global:LASTEXITCODE = 1; return }
        $body = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($Matches[1])).Replace("`r`n", "`n")
        $posixRoot = $state.remoteRoot.Replace('\', '/')
        $body = [regex]::Replace($body, "(?m)^root='[^']*'\r?$", "root='$posixRoot'")
        $pruneSh = Join-Path $testRoot 'prune-exec.sh'
        [IO.File]::WriteAllText($pruneSh, $body + "`n", (New-Object Text.UTF8Encoding $false))
        & $state.bashExe ($pruneSh.Replace('\', '/')) 2>&1 | Out-Null
        $global:LASTEXITCODE = $LASTEXITCODE
        return
    }
    $activation = $cmd.StartsWith('bash ')
    $state.calls.Add($(if ($activation) { 'activate' } else { 'prepare' }))
    if ($activation -and $state.mode -eq 'activation failure') { $global:LASTEXITCODE = 1; return }
    if ($activation -and $state.simulateFs -and $state.mode -in @('success', 'prune failure', 'hash failure')) {
        if ($cmd -match '([0-9a-f]{32})\.sh') {
            $active = Join-Path $state.remoteRoot 'web'
            if (Test-Path -LiteralPath $active) { Move-Item -LiteralPath $active -Destination (Join-Path $state.remoteRoot ('web.previous-' + $Matches[1])) }
            New-Item -ItemType Directory -Path $active -Force | Out-Null
        }
    }
    $global:LASTEXITCODE = 0
}
function scp {
    $state.calls.Add('upload')
    $entries = @(& tar -tzf $args[-3])
    if ($LASTEXITCODE -or $entries.Count -ne $files.Count -or @($entries | Where-Object { $_ -like '*.test.*' -or $_ -like '*private*' -or $_ -match '^[A-Za-z]:' -or $_.StartsWith('/') }).Count) {
        throw 'Frontend archive contains missing or unintended files.'
    }
    foreach ($expected in $files) {
        if ($entries -cnotcontains $expected) { throw "Frontend archive entry mismatch: expected $expected, got $($entries -join ',')" }
    }
    $global:LASTEXITCODE = $(if ($state.mode -eq 'upload failure') { 1 } else { 0 })
}
function Invoke-WebRequest {
    param([switch]$UseBasicParsing,$Uri,$Headers,$OutFile,$TimeoutSec)
    $url = [Uri]$Uri
    if (-not $url.AbsolutePath.StartsWith('/base/') -or -not $url.Query.StartsWith('?deploy=')) { throw 'Wrong public asset verification URL.' }
    $file = $url.AbsolutePath.Substring('/base/'.Length)
    if (-not $file) { $file = 'index.html' }
    $state.calls.Add('verify:' + $file)
    Copy-Item -LiteralPath (Join-Path $webDir $file) -Destination $OutFile
    if ($state.mode -eq 'hash failure' -and $file -eq 'app.js') { Add-Content -LiteralPath $OutFile -Value 'stale content' }
}
$deploy = Join-Path $PSScriptRoot 'deploy-web.ps1'
try {
    Reset-FixtureRemote
    $state.mode = 'success'
    & $deploy -WebDir $webDir -RM $rmConfig
    $verifyCalls = @($state.calls | Where-Object { $_ -like 'verify:*' })
    if (($state.calls | Select-Object -First 3) -join ',' -cne 'prepare,upload,activate' -or
        $verifyCalls.Count -ne $files.Count -or
        ($state.simulateFs -and ($state.calls[-1] -cne 'prune' -or @($state.calls | Where-Object { $_ -eq 'prune' }).Count -ne 1))) {
        throw 'Frontend deployment did not stage, activate, verify all public assets, then prune backups.'
    }
    if ($state.simulateFs) {
        $hexNow = @(Get-ChildItem -LiteralPath $state.remoteRoot -Directory | Where-Object { $_.Name -cmatch '^web\.previous-[0-9a-f]{32}$' -and -not ($_.Attributes -band [IO.FileAttributes]::ReparsePoint) } | ForEach-Object Name)
        $newName = @($hexNow | Where-Object { $_ -notin @('web.previous-44444444444444444444444444444444','web.previous-55555555555555555555555555555555') })
        if ($newName.Count -ne 1) { throw 'Could not identify the newly retired backup directory.' }
        Assert-PruneKeepsExpected -NewId $newName[0].Substring('web.previous-'.Length)
        $retired = Get-Content -LiteralPath (Join-Path $state.remoteRoot ($newName[0] + '/index.html')) -Raw
        if ($retired.Trim() -cne 'previous live') { throw 'Pruning touched the active web directory instead of retired backups.' }
    }
    Write-Host 'PASS: Only runtime assets are packaged; activation precedes public byte verification and newest-3 pruning.'

    foreach ($failure in @('upload failure','activation failure','hash failure')) {
        Reset-FixtureRemote
        $state.calls.Clear()
        $state.mode = $failure
        $rejected = $false
        try { & $deploy -WebDir $webDir -RM $rmConfig } catch {
            $rejected = $true
            if ($failure -eq 'hash failure' -and $_.Exception.Message -notlike '*hash mismatch*') { throw }
        }
        if (-not $rejected) { throw "Frontend failure was accepted: $failure" }
        if ($state.calls -contains 'prune') { throw "A failed deployment reached backup pruning: $failure" }
        if ($failure -eq 'upload failure' -and ($state.calls -join ',') -cne 'prepare,upload') { throw 'A failed upload reached activation.' }
        if ($failure -eq 'activation failure' -and @($state.calls | Where-Object { $_ -like 'verify:*' }).Count) { throw 'A failed activation reached public verification.' }
        if ($state.simulateFs -and (Test-Path -LiteralPath (Join-Path $state.remoteRoot 'web.previous-11111111111111111111111111111111')) -eq $false) {
            throw 'Old backups were removed despite deployment failure.'
        }
    }
    Reset-FixtureRemote
    $state.calls.Clear()
    $state.mode = 'prune failure'
    $pruneRejected = $false
    try { & $deploy -WebDir $webDir -RM $rmConfig } catch {
        $pruneRejected = ($_.Exception.Message -like '*deployed and verified*pruning failed*')
    }
    if (-not $pruneRejected) { throw 'Prune failure was not reported distinctly after verified activation.' }
    if ($state.calls -notcontains 'prune' -or @($state.calls | Where-Object { $_ -like 'verify:*' }).Count -ne $files.Count -or $state.calls[-1] -cne 'prune') {
        throw 'Prune ran before public verification completed.'
    }
    Write-Host 'PASS: Upload, activation, stale asset and post-verification prune failures are reported; failed deploys never prune.'

    $state.mode = 'success'
    foreach ($badPath in @('/','/opt/codexrm/../data','/opt/codexrm;false')) {
        $state.calls.Clear()
        $rmConfig.installDir = $badPath
        $rejected = $false
        try { & $deploy -WebDir $webDir -RM $rmConfig } catch { $rejected = $true }
        if (-not $rejected -or $state.calls.Count) { throw 'Unsafe frontend path reached a remote command.' }
    }
    $rmConfig.installDir = '/opt/codexrm'
    foreach ($missing in @('sw.js', 'robots.txt', 'favicon.ico')) {
        Remove-Item -LiteralPath (Join-Path $webDir $missing)
        $state.calls.Clear()
        $rejected = $false
        try { & $deploy -WebDir $webDir -RM $rmConfig -ValidateOnly } catch { $rejected = $true }
        if (-not $rejected -or $state.calls.Count) { throw "Missing frontend asset $missing was accepted by preflight." }
        Set-Content -LiteralPath (Join-Path $webDir $missing) -Value ('fixture:' + $missing) -Encoding UTF8
    }
    Push-Location $testRoot
    try { $relativeFiles = @(& (Join-Path $PSScriptRoot 'get-server-web-files.ps1') -WebDir 'web') } finally { Pop-Location }
    if ($relativeFiles.Count -ne $files.Count -or @($files | Where-Object { $relativeFiles -cnotcontains $_ }).Count) {
        throw 'Relative -WebDir produced incorrect asset paths.'
    }
    Write-Host 'PASS: Invalid destinations and missing source assets fail before remote access.'
} finally {
    $resolvedRoot = [IO.Path]::GetFullPath($testRoot)
    if ($resolvedRoot.StartsWith($tempRoot.TrimEnd('\')+'\',[StringComparison]::OrdinalIgnoreCase) -and
        [IO.Path]::GetFileName($resolvedRoot).StartsWith('CodexRM-web-tests-')) {
        Remove-Item -LiteralPath $resolvedRoot -Recurse -Force
    }
}
