# Запуск сервиса распознавания (только localhost). Окно держать открытым.
#   powershell -ExecutionPolicy Bypass -File ocrsvc\start.ps1          — паспорт, PDF, Tesseract на :8010
#   powershell -ExecutionPolicy Bypass -File ocrsvc\start.ps1 -Paddle  — PaddleOCR на :8011
param([switch]$Paddle)
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
$env:PYTHONIOENCODING = 'utf-8'
if ($Paddle) {
    & "$root\.venv-paddle\Scripts\python.exe" -I "$root\server.py" --port 8011 --engines paddle --warmup
} else {
    & "$root\.venv\Scripts\python.exe" -I "$root\server.py" --port 8010 --engines passport,tesseract,pdf `
        --tesseract "C:\Program Files\Tesseract-OCR\tesseract.exe" --tessdata "$root\tessdata" --warmup
}
