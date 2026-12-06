function ConvertTo-ReleaseUpdateOrigin([string]$Value) {
    $origin = $Value.Trim().TrimEnd('/')
    $uri = $null
    if ($origin -cnotmatch '\Ahttps://[A-Za-z0-9][A-Za-z0-9.-]*(?::[0-9]{1,5})?\z' -or
        -not [Uri]::TryCreate($origin, [UriKind]::Absolute, [ref]$uri) -or $uri.Port -lt 1) {
        throw 'The update source must be an HTTPS origin without credentials or a path.'
    }
    return $origin
}

function Resolve-DesktopUpdateOrigin([string]$UpdateOrigin) {
    if ([string]::IsNullOrWhiteSpace($UpdateOrigin)) { $UpdateOrigin = $env:CODEXRM_RELEASE_UPDATE_BASE }
    if ([string]::IsNullOrWhiteSpace($UpdateOrigin)) {
        $configPath = Join-Path (Split-Path -Parent $PSScriptRoot) 'publish.config.json'
        if (Test-Path -LiteralPath $configPath -PathType Leaf) {
            $config = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8 | ConvertFrom-Json
            $UpdateOrigin = [string]$config.rm.server
        }
    }
    if ([string]::IsNullOrWhiteSpace($UpdateOrigin)) {
        throw 'No Agent update origin configured. Set CODEXRM_RELEASE_UPDATE_BASE or rm.server in build/publish.config.json.'
    }
    return (ConvertTo-ReleaseUpdateOrigin $UpdateOrigin)
}

function Get-ReleaseUpdateLinkerFlags([string]$UpdateOrigin = $env:CODEXRM_RELEASE_UPDATE_BASE) {
    # The standalone Server updater can still be built without a default feed.
    if ([string]::IsNullOrWhiteSpace($UpdateOrigin)) { return '' }
    $origin = ConvertTo-ReleaseUpdateOrigin $UpdateOrigin
    return " -X github.com/CyL-Cly/CodexRM-Server/release.updateBaseURL=$origin/"
}

function Assert-ReleaseOriginEmbedded([string]$Binary, [string]$UpdateOrigin) {
    $origin = ConvertTo-ReleaseUpdateOrigin $UpdateOrigin
    # The trailing slash is part of the injected value, so a longer host or port cannot match.
    if (-not [Text.Encoding]::ASCII.GetString([IO.File]::ReadAllBytes($Binary)).Contains($origin + '/')) {
        throw "Release update origin is missing from $([IO.Path]::GetFileName($Binary))."
    }
}
