package smbshare

import (
	"os"
	"strings"
	"testing"
)

func readSource(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("smbshare.go")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Open не должен отменять контекст файла при возврате: чтение после этого падало бы с «context canceled»
// (найдено при разведке обменки, шаг 10.16b). Настоящего SMB-сервера в тестах нет — проверяется исходник.
func TestOpenDoesNotCancelFileContext(t *testing.T) {
	src := readSource(t)
	i := strings.Index(src, "func (r *reader) Open(")
	if i < 0 {
		t.Fatal("нет Open")
	}
	body := src[i:]
	if j := strings.Index(body, "\nfunc "); j > 0 {
		body = body[:j+1]
	} else if j = strings.Index(body[5:], "\n}\n"); j > 0 {
		body = body[:j+8]
	}
	if strings.Contains(body, "cancel()") || strings.Contains(body, "opCtx(") {
		t.Fatalf("Open отменяет контекст файла до чтения:\n%s", body)
	}
}
