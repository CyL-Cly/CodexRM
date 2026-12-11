# Build from this checkout independently of any developer go.work.
$script:CodexRMProjectRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
function Invoke-CodexRMGo {
    $previousWork = $env:GOWORK
    try {
        $env:GOWORK = 'off'
        & go -C $script:CodexRMProjectRoot @args
    } finally { $env:GOWORK = $previousWork }
}
