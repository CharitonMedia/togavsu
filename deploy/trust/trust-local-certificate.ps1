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
# No arguments at all means the computer that runs Togavsu. A fingerprint with no
# address must never fall into that mode, where the fingerprint would go unchecked.
if ($Address.Trim() -eq '' -and ($PSBoundParameters.Count -gt 0 -or $args.Count -gt 0)) {
    Stop-WithMessage 'Give the address staff type with -Address, along with -Fingerprint. On the computer that runs Togavsu, run this with no arguments. Nothing was trusted.'
}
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
        # data volume; never trust that one. The same command stages the root in that
        # container's own /tmp only when it answers internal, and the copy takes it
        # from there: a Caddy replaced in between has no staged file, so the copy fails
        # rather than reading a container that was never asked.
        $ask = 'rm -f /tmp/togavsu-local-root.crt && . /etc/caddy/tls-mode.sh && printf %s $TOGAVSU_TLS && test $TOGAVSU_TLS = internal && cp /data/caddy/pki/authorities/local/root.crt /tmp/togavsu-local-root.crt'
        $mode = (docker compose exec -T caddy sh -c $ask 2>$null) -join ''
        $asked = $LASTEXITCODE
        $ErrorActionPreference = 'Stop'
        if ($mode -eq 'public') {
            Stop-WithMessage 'Togavsu uses a public certificate, which browsers already trust. Nothing was trusted.'
        }
        if ($mode -eq '') {
            Stop-WithMessage 'Could not ask Togavsu which certificate it uses. Check that it is running (docker compose ps).'
        }
        if ($mode -ne 'internal') {
            Stop-WithMessage ('Could not tell which certificate Togavsu uses (got: ' + $mode + '). Nothing was trusted.')
        }
        if ($asked -ne 0) {
            Stop-WithMessage 'Could not copy the certificate out of Togavsu. Nothing was trusted.'
        }
        $ErrorActionPreference = 'Continue'
        docker compose cp caddy:/tmp/togavsu-local-root.crt $file 2>&1 | Out-Null
        $copied = $LASTEXITCODE
        $ErrorActionPreference = 'Stop'
        if ($copied -ne 0 -or -not (Test-Path -LiteralPath $file)) {
            Stop-WithMessage 'Could not copy the certificate out of Togavsu. Check that it is running (docker compose ps), then run this again. Nothing was trusted.'
        }
    } else {
        $host_ = $Address -replace '^https?://', '' -replace '/.*$', ''
        # Plain HTTP: this computer doesn't trust the HTTPS certificate yet. The
        # fingerprint check below is what proves it's the right one. A root is about
        # 1 KB: stop after 30 seconds in all, and read at most 64 KB plus one byte, so
        # an oversized or endless answer is refused.
        $url = "http://$host_/togavsu-local-root.crt"
        $limit = 65536
        $buffer = New-Object byte[] ($limit + 1)
        $total = 0
        # One deadline for the whole download: every wait gets only the time left.
        $deadline = [DateTime]::UtcNow.AddSeconds(30)
        $late = 'it took more than 30 seconds'
        try {
            $request = [Net.HttpWebRequest]::Create($url)
            $pending = $request.GetResponseAsync()
            $left = [int][Math]::Max(0, ($deadline - [DateTime]::UtcNow).TotalMilliseconds)
            if (-not $pending.Wait($left)) { $request.Abort(); throw $late }
            $response = $pending.Result
            try {
                $stream = $response.GetResponseStream()
                while ($total -le $limit) {
                    $reading = $stream.ReadAsync($buffer, $total, $buffer.Length - $total)
                    $left = [int][Math]::Max(0, ($deadline - [DateTime]::UtcNow).TotalMilliseconds)
                    if (-not $reading.Wait($left)) { $request.Abort(); throw $late }
                    if ($reading.Result -le 0) { break }
                    $total += $reading.Result
                }
            } finally {
                $response.Close()
            }
            if ([DateTime]::UtcNow -gt $deadline) { throw $late }
        } catch {
            $reason = $_.Exception
            while ($reason.InnerException) { $reason = $reason.InnerException }
            Stop-WithMessage ("Could not download the certificate from $url : " + $reason.Message)
        }
        if ($total -gt $limit) {
            Stop-WithMessage ("What came back from $url is far too big for a certificate. Nothing was trusted.")
        }
        $bytes = New-Object byte[] $total
        [Array]::Copy($buffer, $bytes, $total)
        [IO.File]::WriteAllBytes($file, $bytes)
    }
    # Exactly one PEM certificate, and only that certificate object goes into the
    # store below, never the file as it came.
    $notOne = 'What came back is not exactly one certificate. Togavsu may be using a public certificate, which needs no trust step. Nothing was trusted.'
    $text = [IO.File]::ReadAllText($file)
    $pem = [regex]::Matches($text, '-----BEGIN CERTIFICATE-----([A-Za-z0-9+/=\s]+)-----END CERTIFICATE-----')
    if (([regex]::Matches($text, '-----BEGIN')).Count -ne 1 -or $pem.Count -ne 1) {
        Stop-WithMessage $notOne
    }
    $notCert = 'What came back is not a certificate. Togavsu may be using a public certificate, which needs no trust step. Nothing was trusted.'
    try {
        $der = [Convert]::FromBase64String(($pem[0].Groups[1].Value -replace '\s', ''))
    } catch {
        Stop-WithMessage $notCert
    }
    # Before Windows loads anything: the bytes must have the outline of one certificate,
    # a sequence that fills the whole block and starts with another sequence. A PKCS#12
    # file starts with a number and a PKCS#7 collection with an identifier, and loading
    # those could import keys or pick a certificate out of a bundle.
    $outline = $false
    if ($der.Length -ge 4 -and $der[0] -eq 0x30) {
        $at = 2
        $len = [int]$der[1]
        if ($len -ge 0x80) {
            $count = $len - 0x80
            $len = 0
            if ($count -ge 1 -and $count -le 3 -and $der.Length -gt (2 + $count)) {
                for ($i = 0; $i -lt $count; $i++) { $len = $len * 256 + $der[2 + $i] }
                $at = 2 + $count
            } else {
                $at = -1
            }
        }
        $outline = ($at -gt 0 -and ($at + $len) -eq $der.Length -and $der[$at] -eq 0x30)
    }
    if (-not $outline) {
        Stop-WithMessage $notOne
    }
    $sha = [BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash($der)) -replace '-', ':'
    # On a staff computer the download is checked against the fingerprint before
    # Windows parses it at all.
    if ($Address -ne '' -and $Fingerprint -ne '' -and ($Fingerprint -replace '[:\s]', '').ToUpperInvariant() -ne ($sha -replace ':', '')) {
        Stop-WithMessage ('The certificate from ' + $host_ + ' has fingerprint ' + $sha + ', not the one you gave. Nothing was trusted. Check the address and the fingerprint.')
    }
    try {
        $cert = New-Object Security.Cryptography.X509Certificates.X509Certificate2(,$der)
    } catch {
        Stop-WithMessage $notCert
    }
    # The constructor also reads collections such as PKCS#7 and picks one certificate
    # out of them. Only a lone certificate comes back as exactly the bytes it was given.
    if ([Convert]::ToBase64String($cert.RawData) -cne [Convert]::ToBase64String($der)) {
        Stop-WithMessage $notOne
    }
    if ($cert.Subject -notlike 'CN=Caddy Local Authority*' -or $cert.Subject -ne $cert.Issuer) {
        Stop-WithMessage ('That is not a Togavsu local root certificate: ' + $cert.Subject)
    }
    # The name alone proves nothing: it must be marked as a certificate authority and
    # carry a signature made with its own key. Windows builds a one-certificate chain
    # only for a certificate that signed itself.
    $authority = $cert.Extensions | Where-Object { $_ -is [Security.Cryptography.X509Certificates.X509BasicConstraintsExtension] }
    if (-not $authority -or -not $authority.CertificateAuthority) {
        Stop-WithMessage ("That certificate is not a certificate authority, so it can't be Togavsu's root: " + $cert.Subject + '. Nothing was trusted.')
    }
    $chain = New-Object Security.Cryptography.X509Certificates.X509Chain
    $chain.ChainPolicy.RevocationMode = 'NoCheck'
    $chain.ChainPolicy.VerificationFlags = 'AllowUnknownCertificateAuthority'
    [void]$chain.Build($cert)
    $problems = @($chain.ChainStatus | Where-Object { $_.Status -ne 'NoError' -and $_.Status -ne 'UntrustedRoot' })
    if ($chain.ChainElements.Count -ne 1 -or $problems.Count -gt 0) {
        Stop-WithMessage ("That certificate's own signature doesn't check out, so it can't be Togavsu's root: " + $cert.Subject + '. Nothing was trusted.')
    }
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
