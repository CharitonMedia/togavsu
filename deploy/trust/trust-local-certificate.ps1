# Trusts this Togavsu install's local certificate on a Windows computer, so Chrome and
# Edge stop showing "Not secure". Only needed when Togavsu runs on localhost, an IP
# address or a private name such as "desk" or "togavsu.lan", or when .env sets
# TOGAVSU_TLS=internal. A public domain otherwise gets a public certificate and needs
# none of this.
#
# Run it in PowerShell opened as administrator:
#   On the computer that runs Togavsu, in the Togavsu folder (the one with compose.yaml):
#     powershell -ExecutionPolicy Bypass -File deploy\trust\trust-local-certificate.ps1
#   On a staff computer, with the address staff type and the SHA-256 fingerprint the
#   first run printed:
#     powershell -ExecutionPolicy Bypass -File trust-local-certificate.ps1 -Address desk -Fingerprint AB:CD:...
#
# A staff computer downloads the certificate over plain HTTP, which anyone on the
# network could tamper with, so it trusts nothing until the fingerprint matches. Run
# without -Fingerprint, it only prints what it downloaded.
param(
    [string]$Address = '',
    [string]$Fingerprint = ''
)
$ErrorActionPreference = 'Stop'

function Stop-WithMessage([string]$Message) {
    Write-Host $Message -ForegroundColor Red
    exit 1
}

$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Stop-WithMessage 'Open PowerShell as administrator and run this again. Trusting a certificate for every user on this computer needs it.'
}

$work = Join-Path ([IO.Path]::GetTempPath()) ('togavsu-trust-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $work | Out-Null
$file = Join-Path $work 'togavsu-local-root.crt'
try {
    if ($Address -eq '') {
        if (-not (Test-Path -LiteralPath 'compose.yaml')) {
            Stop-WithMessage 'Run this in the Togavsu folder (the one with compose.yaml), or give the address staff type: -Address desk'
        }
        # docker writes its progress to stderr, which Windows PowerShell turns into an
        # error under 'Stop'; the exit code and the file are what count here.
        $ErrorActionPreference = 'Continue'
        # Ask the running Caddy which certificate it uses, with the same script its
        # entrypoint ran. An install switched to public mode keeps its old root in the
        # data volume; never trust that one.
        $mode = (docker compose exec -T caddy sh -c '. /etc/caddy/tls-mode.sh && printf %s $TOGAVSU_TLS' 2>$null) -join ''
        $asked = $LASTEXITCODE
        $ErrorActionPreference = 'Stop'
        if ($asked -ne 0) {
            Stop-WithMessage 'Could not ask Togavsu which certificate it uses. Check that it is running (docker compose ps).'
        }
        if ($mode -eq 'public') {
            Stop-WithMessage 'Togavsu uses a public certificate, which browsers already trust. Nothing was trusted.'
        }
        if ($mode -ne 'internal') {
            Stop-WithMessage ('Could not tell which certificate Togavsu uses (got: ' + $mode + '). Nothing was trusted.')
        }
        $ErrorActionPreference = 'Continue'
        docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt $file 2>&1 | Out-Null
        $copied = $LASTEXITCODE
        $ErrorActionPreference = 'Stop'
        if ($copied -ne 0 -or -not (Test-Path -LiteralPath $file)) {
            Stop-WithMessage 'Could not copy the certificate out of Togavsu. Check that it is running (docker compose ps) and that it uses a local certificate.'
        }
    } else {
        $host_ = $Address -replace '^https?://', '' -replace '/.*$', ''
        # Plain HTTP: this computer doesn't trust the HTTPS certificate yet. The
        # fingerprint check below is what proves it's the right one.
        try {
            Invoke-WebRequest -UseBasicParsing -Uri ("http://$host_/togavsu-local-root.crt") -OutFile $file
        } catch {
            Stop-WithMessage ("Could not download the certificate from http://$host_/togavsu-local-root.crt : " + $_.Exception.Message)
        }
    }
    # Exactly one PEM certificate, and only that certificate object goes into the
    # store below, never the file as it came.
    $notOne = 'What came back is not exactly one certificate. Togavsu may be using a public certificate, which needs no trust step. Nothing was trusted.'
    $text = [IO.File]::ReadAllText($file)
    $pem = [regex]::Matches($text, '-----BEGIN CERTIFICATE-----([A-Za-z0-9+/=\s]+)-----END CERTIFICATE-----')
    if (([regex]::Matches($text, '-----BEGIN')).Count -ne 1 -or $pem.Count -ne 1) {
        Stop-WithMessage $notOne
    }
    try {
        $der = [Convert]::FromBase64String(($pem[0].Groups[1].Value -replace '\s', ''))
        $cert = New-Object Security.Cryptography.X509Certificates.X509Certificate2(,$der)
    } catch {
        Stop-WithMessage 'What came back is not a certificate. Togavsu may be using a public certificate, which needs no trust step.'
    }
    # The constructor also reads collections such as PKCS#7 and picks one certificate
    # out of them. Only a lone certificate comes back as exactly the bytes it was given.
    if ([Convert]::ToBase64String($cert.RawData) -cne [Convert]::ToBase64String($der)) {
        Stop-WithMessage $notOne
    }
    if ($cert.Subject -notlike 'CN=Caddy Local Authority*' -or $cert.Subject -ne $cert.Issuer) {
        Stop-WithMessage ('That is not a Togavsu local root certificate: ' + $cert.Subject)
    }
    $sha = [BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash($cert.RawData)) -replace '-', ':'
    if ($Address -ne '') {
        if ($Fingerprint -eq '') {
            Write-Host ('Downloaded: ' + $cert.Subject + ', SHA-256 fingerprint ' + $sha)
            Stop-WithMessage 'Nothing trusted yet. Run this again with -Fingerprint and the fingerprint printed on the computer that runs Togavsu.'
        }
        if (($Fingerprint -replace '[:\s]', '').ToUpperInvariant() -ne ($sha -replace ':', '')) {
            Stop-WithMessage ('The certificate from ' + $host_ + ' has fingerprint ' + $sha + ', not the one you gave. Nothing was trusted. Check the address and the fingerprint.')
        }
    }
    $existing = Get-ChildItem Cert:\LocalMachine\Root | Where-Object Thumbprint -eq $cert.Thumbprint
    if ($existing) {
        Write-Host 'This computer already trusts the Togavsu certificate.'
    } else {
        $store = New-Object Security.Cryptography.X509Certificates.X509Store('Root', 'LocalMachine')
        $store.Open('ReadWrite')
        try { $store.Add($cert) } finally { $store.Close() }
        Write-Host 'This computer now trusts the Togavsu certificate. Close and reopen the browser.'
    }
    Write-Host ('Certificate: ' + $cert.Subject + ', good until ' + $cert.NotAfter.ToString('yyyy-MM-dd'))
    Write-Host ('SHA-256 fingerprint: ' + $sha)
    Write-Host ('SHA-1 thumbprint (shown by the Windows certificate window): ' + $cert.Thumbprint)
} finally {
    Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
}
