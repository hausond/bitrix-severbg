// Package docs — проверка документов из заявок: распознавание паспорта и
// выписки из ЕГРН, разбор правообладателей и адреса, сверка с заявкой.
//
// Персональные данные: всё, что здесь распознаётся, живёт только в памяти.
// Для вывода — только маскированные значения (MaskName, MaskAddress, MaskText).
package docs

import "bytes"

// Format — формат файла по сигнатуре (а не по расширению: жильцы
// присылают .jpg, который на деле PNG или HEIC).
type Format string

const (
	FormatJPEG    Format = "jpeg"
	FormatPNG     Format = "png"
	FormatPDF     Format = "pdf"
	FormatHEIC    Format = "heic"
	FormatWEBP    Format = "webp"
	FormatTIFF    Format = "tiff"
	FormatBMP     Format = "bmp"
	FormatGIF     Format = "gif"
	FormatZIP     Format = "zip" // в т. ч. DOCX/XLSX
	FormatDOC     Format = "doc" // старый Office (OLE)
	FormatUnknown Format = "unknown"
)

// DetectFormat определяет формат по первым байтам.
func DetectFormat(data []byte) Format {
	switch {
	case len(data) < 12:
		return FormatUnknown
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return FormatJPEG
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return FormatPNG
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return FormatPDF
	case string(data[4:8]) == "ftyp":
		switch brand := string(data[8:12]); brand {
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1", "avif":
			return FormatHEIC
		}
		return FormatUnknown
	case string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return FormatWEBP
	case bytes.HasPrefix(data, []byte("II*\x00")) || bytes.HasPrefix(data, []byte("MM\x00*")):
		return FormatTIFF
	case bytes.HasPrefix(data, []byte("BM")):
		return FormatBMP
	case bytes.HasPrefix(data, []byte("GIF8")):
		return FormatGIF
	case bytes.HasPrefix(data, []byte("PK\x03\x04")):
		return FormatZIP
	case bytes.HasPrefix(data, []byte{0xD0, 0xCF, 0x11, 0xE0}):
		return FormatDOC
	}
	// PDF иногда начинается с BOM или мусора перед сигнатурой.
	if i := bytes.Index(data[:min(len(data), 1024)], []byte("%PDF-")); i >= 0 {
		return FormatPDF
	}
	return FormatUnknown
}

// IsImage — формат, который сервис распознавания читает как картинку.
// HEIC — только если в сервисе установлен pillow-heif (см. README сервиса documents).
func (f Format) IsImage() bool {
	switch f {
	case FormatJPEG, FormatPNG, FormatHEIC, FormatWEBP, FormatTIFF, FormatBMP:
		return true
	}
	return false
}

// Supported — формат можно отправить на распознавание.
func (f Format) Supported() bool { return f.IsImage() || f == FormatPDF }

// SourceKind — как получен текст документа (для разбивки метрик).
type SourceKind string

const (
	SourcePDFText SourceKind = "pdf-text" // PDF с текстовым слоем
	SourcePDFScan SourceKind = "pdf-scan" // PDF без текста (скан) — OCR
	SourcePhoto   SourceKind = "photo"    // фото/скан картинкой — OCR
	SourceNone    SourceKind = "none"     // не получен
)

// hasUsefulText — в текстовом слое PDF есть осмысленный текст, а не пусто
// или пара служебных символов (сканы часто содержат пустой слой).
func hasUsefulText(s string) bool {
	letters := 0
	for _, r := range s {
		if isCyrillic(r) {
			letters++
		}
	}
	return letters >= 80
}
