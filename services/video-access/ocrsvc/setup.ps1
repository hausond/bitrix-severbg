# Установка сервиса распознавания ocrsvc на Windows (без прав администратора).
# Нужны: Python 3.12 (winget install -e --id Python.Python.3.12 --scope user)
#        Tesseract 5 (winget install -e --id UB-Mannheim.TesseractOCR)
# Запуск из корня проекта:  powershell -ExecutionPolicy Bypass -File ocrsvc\setup.ps1 [-Paddle]
param([switch]$Paddle)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
$py = (& py -3.12 -c "import sys; print(sys.executable)")

# 1. Основной venv: RussianDocsOCR + pypdfium2 + pillow-heif.
if (-not (Test-Path "$root\.venv")) { & $py -m venv "$root\.venv" }
$vpy = "$root\.venv\Scripts\python.exe"
& $vpy -m pip install -q --upgrade pip
& $vpy -m pip install -q -r "$root\requirements.txt"
& "$root\.venv\Scripts\rdocs-fetch-models.exe"

# onnxruntime 1.21 требует VC++ runtime >= 14.38; если системный старее —
# кладём свежую msvcp140.dll (из колеса scikit-learn) рядом с onnxruntime.
$site = "$root\.venv\Lib\site-packages"
$sys = (Get-Item "$env:WINDIR\System32\msvcp140.dll").VersionInfo.FileVersion
Write-Host "системный msvcp140.dll: $sys"
Copy-Item "$site\sklearn\.libs\msvcp140.dll" "$site\onnxruntime\capi\" -Force
& $vpy -I -c "import onnxruntime; from document_processing import Pipeline; print('RussianDocsOCR: ok')"

# 2. Языковые данные Tesseract (rus из tessdata_best) — в ocrsvc\tessdata.
$td = "$root\tessdata"
New-Item -ItemType Directory -Force $td | Out-Null
$tess = "C:\Program Files\Tesseract-OCR"
Copy-Item "$tess\tessdata\osd.traineddata", "$tess\tessdata\eng.traineddata" $td -Force
if (-not (Test-Path "$td\rus.traineddata")) {
    Invoke-WebRequest -UseBasicParsing -OutFile "$td\rus.traineddata" `
        https://github.com/tesseract-ocr/tessdata_best/raw/main/rus.traineddata
}

# 3. PaddleOCR — по желанию, отдельный venv.
if ($Paddle) {
    if (-not (Test-Path "$root\.venv-paddle")) { & $py -m venv "$root\.venv-paddle" }
    $ppy = "$root\.venv-paddle\Scripts\python.exe"
    & $ppy -m pip install -q --upgrade pip
    & $ppy -m pip install -q paddlepaddle==3.0.0 -i https://www.paddlepaddle.org.cn/packages/stable/cpu/
    & $ppy -m pip install -q -r "$root\requirements-paddle.txt"
    # mkldnn.dll требует vcomp140.dll (OpenMP), которой нет в System32.
    Copy-Item "$site\sklearn\.libs\vcomp140.dll", "$site\sklearn\.libs\msvcp140.dll" `
        "$root\.venv-paddle\Lib\site-packages\paddle\libs\" -Force
    & $ppy -I -c "import paddle, paddleocr; print('PaddleOCR: ok')"
}
Write-Host "Готово. Запуск: powershell -File ocrsvc\start.ps1"
