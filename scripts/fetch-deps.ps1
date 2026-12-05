# Downloads the pinned cloudflared and ffmpeg builds listed in
# installer/deps.json into bin/, and refuses any file whose SHA-256 differs.
#   pwsh scripts/fetch-deps.ps1
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$deps = Get-Content (Join-Path $root "installer/deps.json") -Raw | ConvertFrom-Json
$bin = Join-Path $root "bin"
$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("homecloud-deps-" + [guid]::NewGuid())
New-Item -ItemType Directory -Force -Path $bin, $tmp | Out-Null

function Get-Verified($url, $sha256, $dest) {
  Write-Host "Downloading $url"
  Invoke-WebRequest -Uri $url -OutFile $dest -UseBasicParsing
  $actual = (Get-FileHash -Algorithm SHA256 $dest).Hash.ToLowerInvariant()
  if ($actual -ne $sha256.ToLowerInvariant()) {
    throw "SHA-256 mismatch for $url`n expected $sha256`n actual   $actual"
  }
}

try {
  Get-Verified $deps.cloudflared.url $deps.cloudflared.sha256 (Join-Path $bin "cloudflared.exe")

  $zip = Join-Path $tmp "ffmpeg.zip"
  Get-Verified $deps.ffmpeg.url $deps.ffmpeg.sha256 $zip
  Expand-Archive -Path $zip -DestinationPath $tmp -Force
  Copy-Item (Join-Path $tmp $deps.ffmpeg.exeInZip) (Join-Path $bin "ffmpeg.exe") -Force
  Get-ChildItem (Join-Path $tmp (Split-Path (Split-Path $deps.ffmpeg.exeInZip -Parent) -Parent)) -Filter "LICENSE*" |
    Copy-Item -Destination (Join-Path $bin "FFMPEG-LICENSE.txt") -Force
} finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
Write-Host "bin/ is ready"
