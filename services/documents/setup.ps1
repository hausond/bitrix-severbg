# Установка сервиса documents на Windows (без прав администратора).
# Нужны: Python 3.12 (winget install -e --id Python.Python.3.12 --scope user)
#        uv         (py -3.12 -m pip install --user uv)
#        Tesseract 5 (winget install -e --id UB-Mannheim.TesseractOCR)
# Запуск:  powershell -ExecutionPolicy Bypass -File services\documents\setup.ps1 [-Paddle]
# Наборы зависимостей конфликтуют (numpy, opencv) — два окружения из одного uv.lock:
#   .venv        — паспорт (RussianDocsOCR), Tesseract, PDF  (uv sync --extra main)
#   .venv-paddle — PaddleOCR                                 (uv sync --extra paddle)
param([switch]$Paddle)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
$uv = (Get-Command uv -ErrorAction SilentlyContinue).Source
if (-not $uv) { $uv = "$env:APPDATA\Python\Python312\Scripts\uv.exe" }
if (-not (Test-Path $uv)) { throw "uv не найден: py -3.12 -m pip install --user uv" }

Push-Location $root
try {
    # 1. Основной набор и веса RussianDocsOCR (rdocs-fetch-models сверяет sha256 по models.lock.json).
    Remove-Item Env:UV_PROJECT_ENVIRONMENT -ErrorAction SilentlyContinue
    & $uv sync --frozen --extra main --python 3.12
    if ($LASTEXITCODE -ne 0) { throw "uv sync --extra main: код $LASTEXITCODE" }
    & "$root\.venv\Scripts\rdocs-fetch-models.exe"
    if ($LASTEXITCODE -ne 0) { throw "rdocs-fetch-models: код $LASTEXITCODE" }

    # onnxruntime 1.21 требует VC++ runtime >= 14.38; если системный старее —
    # кладём свежую msvcp140.dll (из колеса scikit-learn) рядом с onnxruntime.
    $site = "$root\.venv\Lib\site-packages"
    Copy-Item "$site\sklearn\.libs\msvcp140.dll" "$site\onnxruntime\capi\" -Force
    & "$root\.venv\Scripts\python.exe" -I -c "import onnxruntime; from document_processing import Pipeline; print('RussianDocsOCR: ok')"

    # 2. Языковые данные Tesseract: rus — tessdata_best (тег 4.1.0, sha256 сверяется), eng и osd — из установки Tesseract.
    $td = "$root\tessdata"
    New-Item -ItemType Directory -Force $td | Out-Null
    $tess = "C:\Program Files\Tesseract-OCR"
    Copy-Item "$tess\tessdata\osd.traineddata", "$tess\tessdata\eng.traineddata" $td -Force
    $rus = "$td\rus.traineddata"
    $rusSHA = 'B617EB6830FFABAAA795DD87EA7FD251ADFE9CF0EFE05EB9A2E8128B7728D6B6'
    if (-not (Test-Path $rus) -or (Get-FileHash $rus -Algorithm SHA256).Hash -ne $rusSHA) {
        Invoke-WebRequest -UseBasicParsing -OutFile $rus `
            https://raw.githubusercontent.com/tesseract-ocr/tessdata_best/e2aad9b983032bb1beff9133104a67cdbb87ca4d/rus.traineddata
        if ((Get-FileHash $rus -Algorithm SHA256).Hash -ne $rusSHA) {
            Remove-Item $rus
            throw "rus.traineddata: sha256 не совпал"
        }
    }

    # 3. PaddleOCR — по желанию, отдельное окружение из того же uv.lock.
    if ($Paddle) {
        $env:UV_PROJECT_ENVIRONMENT = "$root\.venv-paddle"
        & $uv sync --frozen --extra paddle --python 3.12
        if ($LASTEXITCODE -ne 0) { throw "uv sync --extra paddle: код $LASTEXITCODE" }
        Remove-Item Env:UV_PROJECT_ENVIRONMENT
        # mkldnn.dll требует vcomp140.dll (OpenMP), которой нет в System32.
        Copy-Item "$site\sklearn\.libs\vcomp140.dll", "$site\sklearn\.libs\msvcp140.dll" `
            "$root\.venv-paddle\Lib\site-packages\paddle\libs\" -Force
        & "$root\.venv-paddle\Scripts\python.exe" -I -c "import paddle, paddleocr; print('PaddleOCR: ok')"
    }
} finally {
    Pop-Location
}
if (-not (Test-Path "$root\.env")) {
    Write-Host "Создайте services\documents\.env по образцу .env.example (токены вызывающих)."
}
Write-Host "Готово. Запуск: powershell -File services\documents\start.ps1 [-Paddle] [-Port N]"
