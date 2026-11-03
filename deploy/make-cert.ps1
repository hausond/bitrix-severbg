<#
.SYNOPSIS
  Генерация самоподписанного TLS/SSL сертификата для локального nginx (шаг 10.8b).
.DESCRIPTION
  Создаёт cert.pem и key.pem в каталоге deploy/ (или по указанным путям).
  Сертификат выписывается на CN=localhost с SAN DNS:localhost, IP:127.0.0.1.
.EXAMPLE
  powershell -ExecutionPolicy Bypass -File deploy/make-cert.ps1
#>
param(
    [string] $CertPath,
    [string] $KeyPath,
    [int] $Days = 365,
    [switch] $Force
)

$ErrorActionPreference = 'Stop'

if (-not $CertPath) { $CertPath = Join-Path $PSScriptRoot 'cert.pem' }
if (-not $KeyPath) { $KeyPath = Join-Path $PSScriptRoot 'key.pem' }

if ((Test-Path -LiteralPath $CertPath) -and (Test-Path -LiteralPath $KeyPath) -and -not $Force) {
    Write-Host ("сертификат и ключ уже существуют:`n  {0}`n  {1}" -f $CertPath, $KeyPath)
    exit 0
}

# Поиск openssl.exe (в PATH или в стандартных каталогах Git)
$openssl = $null
$cmd = Get-Command openssl.exe -ErrorAction SilentlyContinue
if ($cmd) {
    $openssl = $cmd.Source
} else {
    $candidates = @(
        'C:\Program Files\Git\usr\bin\openssl.exe',
        'C:\Program Files\Git\ucrt64\bin\openssl.exe',
        'C:\Program Files (x86)\Git\usr\bin\openssl.exe'
    )
    foreach ($c in $candidates) {
        if (Test-Path -LiteralPath $c) {
            $openssl = $c
            break
        }
    }
}

if ($openssl) {
    Write-Host "генерация сертификата через openssl ($openssl)..."
    & $openssl req -x509 -newkey rsa:2048 -nodes -days $Days `
        -keyout $KeyPath -out $CertPath `
        -subj '/CN=localhost' `
        -addext 'subjectAltName=DNS:localhost,IP:127.0.0.1'
    if ($LASTEXITCODE -ne 0) { throw 'ошибка генерации сертификата openssl' }
} else {
    Write-Host "openssl не найден, генерация сертификата средствами .NET/PKI..."
    $cert = New-SelfSignedCertificate -DnsName 'localhost', '127.0.0.1' `
        -CertStoreLocation 'Cert:\CurrentUser\My' `
        -NotAfter (Get-Date).AddDays($Days) `
        -KeyExportPolicy Exportable `
        -KeyLength 2048 `
        -HashAlgorithm SHA256

    try {
        $certBytes = $cert.Export([System.Security.Cryptography.X509Certificates.X509ContentType]::Cert)
        $certPem = "-----BEGIN CERTIFICATE-----`r`n" + `
            [Convert]::ToBase64String($certBytes, [Base64FormattingOptions]::InsertLineBreaks) + `
            "`r`n-----END CERTIFICATE-----`r`n"
        [System.IO.File]::WriteAllText($CertPath, $certPem, [System.Text.Encoding]::ASCII)

        # Экспорт закрытого ключа через CNG/RSACryptoServiceProvider
        $rsa = [System.Security.Cryptography.X509Certificates.RSACertificateExtensions]::GetRSAPrivateKey($cert)
        $keyBytes = $rsa.ExportPkcs8PrivateKey()
        $keyPem = "-----BEGIN PRIVATE KEY-----`r`n" + `
            [Convert]::ToBase64String($keyBytes, [Base64FormattingOptions]::InsertLineBreaks) + `
            "`r`n-----END PRIVATE KEY-----`r`n"
        [System.IO.File]::WriteAllText($KeyPath, $keyPem, [System.Text.Encoding]::ASCII)
    } finally {
        Remove-Item ("Cert:\CurrentUser\My\" + $cert.Thumbprint) -ErrorAction SilentlyContinue
    }
}

Write-Host ("сертификат создан: {0} ({1} байт)" -f $CertPath, (Get-Item $CertPath).Length)
Write-Host ("закрытый ключ создан: {0} ({1} байт)" -f $KeyPath, (Get-Item $KeyPath).Length)
