param([Parameter(Mandatory=$true)][string]$WebDir)

$ErrorActionPreference = 'Stop'
$webRoot = [IO.Path]::GetFullPath($WebDir).TrimEnd('\', '/')
$files = @('index.html', 'app.js', 'chat-markdown.js', 'chat-markdown-LICENSE.txt', 'styles.css', 'dsh-theme.css', 'dsh-LICENSE.txt', 'pwa.js', 'secure-relay.js', 'sw.js', 'theme.js', 'manifest.webmanifest', 'robots.txt', 'favicon.ico', 'apple-touch-icon.png')
foreach ($file in @($files + @('icons/icon.svg', 'icons/icon-192.png', 'icons/icon-512.png', 'icons/maskable-512.png'))) {
    if (-not (Test-Path -LiteralPath (Join-Path $webRoot $file) -PathType Leaf)) { throw "Frontend asset missing: $file" }
}
$files += @(Get-ChildItem -LiteralPath (Join-Path $webRoot 'icons') -Recurse -File | ForEach-Object {
    $_.FullName.Substring($webRoot.Length + 1).Replace('\', '/')
})
$files
