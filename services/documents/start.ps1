# Запуск сервиса documents (окно держать открытым). Настройки — services\documents\.env и окружение.
#   powershell -ExecutionPolicy Bypass -File services\documents\start.ps1           — паспорт, Tesseract, PDF на :8010
#   powershell -ExecutionPolicy Bypass -File services\documents\start.ps1 -Paddle   — PaddleOCR на :8011
#   ... -Port 9010                                                                 — другой порт
param([switch]$Paddle, [int]$Port = 0)
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
# .env читается из текущего каталога.
Set-Location $root
$env:PYTHONIOENCODING = 'utf-8'
$env:DOCUMENTS_WARMUP = 'true'
if ($Paddle) {
    $env:DOCUMENTS_ENGINES = 'paddle'
    $env:DOCUMENTS_PORT = if ($Port -gt 0) { "$Port" } else { '8011' }
    & "$root\.venv-paddle\Scripts\python.exe" -I -m documents.main
} else {
    $env:DOCUMENTS_ENGINES = 'passport,tesseract,pdf'
    $env:DOCUMENTS_PORT = if ($Port -gt 0) { "$Port" } else { '8010' }
    & "$root\.venv\Scripts\python.exe" -I -m documents.main
}
