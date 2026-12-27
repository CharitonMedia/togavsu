# Validate bind address and host ports before docker compose up.
$ErrorActionPreference = "Stop"
$dir = Split-Path -Parent $MyInvocation.MyCommand.Path
$script = Join-Path $dir "preflight.py"
$candidates = @("py", "python3", "python")
foreach ($name in $candidates) {
    $cmd = Get-Command $name -ErrorAction SilentlyContinue
    if (-not $cmd) { continue }
    if ($name -eq "py") {
        & py -3 $script @args
    } else {
        & $name $script @args
    }
    exit $LASTEXITCODE
}
Write-Error "preflight needs Python 3 to check TOGAVSU_BIND_ADDRESS, TOGAVSU_HTTP_PORT and TOGAVSU_HTTPS_PORT"
exit 2
