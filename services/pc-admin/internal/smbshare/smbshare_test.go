package smbshare

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	smb2 "github.com/hirochachacha/go-smb2"
)

// В интерфейсе читателя обменки нет операций записи, переименования и удаления: сервис только читает.
func TestReader_HasOnlyReadMethods(t *testing.T) {
	rt := reflect.TypeOf((*Reader)(nil)).Elem()
	allowed := map[string]bool{"List": true, "Stat": true, "Open": true, "Close": true}
	forbidden := []string{"write", "create", "remove", "delete", "rename", "mkdir", "truncate", "chmod", "chtimes", "symlink",
		"copy", "move", "put", "save", "set"}
	for i := 0; i < rt.NumMethod(); i++ {
		name := rt.Method(i).Name
		if !allowed[name] {
			t.Errorf("метод %s не из списка читающих", name)
		}
		for _, f := range forbidden {
			if strings.Contains(strings.ToLower(name), f) {
				t.Errorf("метод %s похож на запись (%s)", name, f)
			}
		}
	}
	if rt.NumMethod() != len(allowed) {
		t.Errorf("методов %d, ожидалось %d", rt.NumMethod(), len(allowed))
	}
}

// Реализация на go-smb2 открывает файлы только на чтение: Open — единственный вызов открытия.
func TestOpenIsReadOnlyInSource(t *testing.T) {
	// Тип *smb2.Share имеет и записывающие методы; реальный читатель их не вызывает. Проверка по исходнику:
	// в пакете нет вызовов Create, OpenFile, Remove, Rename, Mkdir, WriteFile, Truncate, Chmod, Chtimes, Symlink.
	src := readSource(t)
	for _, bad := range []string{".Create(", ".OpenFile(", ".Remove(", ".RemoveAll(", ".Rename(", ".Mkdir(", ".MkdirAll(", ".WriteFile(",
		".Truncate(", ".Chmod(", ".Chtimes(", ".Symlink("} {
		if strings.Contains(src, bad) {
			t.Errorf("в smbshare.go найден вызов записи %s", bad)
		}
	}
}

func TestClassify(t *testing.T) {
	respErr := func(code uint32) error { return &smb2.ResponseError{Code: code} }
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"неверный пароль", respErr(0xC000006D), ErrAuth},
		{"учётка заблокирована", respErr(0xC0000234), ErrAuth},
		{"учётка отключена", respErr(0xC0000072), ErrAuth},
		{"нет доступа", respErr(0xC0000022), ErrAuth},
		{"нет пути", respErr(0xC000003A), ErrNotFound},
		{"нет имени", respErr(0xC0000034), ErrNotFound},
		{"нет общего ресурса", respErr(0xC00000CC), ErrNotFound},
		{"нет серверов входа", respErr(0xC000005E), ErrUnreachable},
		{"прочий код", respErr(0xC0000001), ErrUnreachable},
		{"обёрнутая ошибка", fmt.Errorf("x: %w", respErr(0xC000006D)), ErrAuth},
		{"обрыв", &smb2.TransportError{Err: errors.New("EOF")}, ErrUnreachable},
		{"срок", context.DeadlineExceeded, ErrUnreachable},
	}
	for _, c := range cases {
		if got := classify(c.err); !errors.Is(got, c.want) {
			t.Errorf("%s: %v, ожидалась %v", c.name, got, c.want)
		}
	}
	if classify(nil) != nil {
		t.Error("nil должен оставаться nil")
	}
}

// Неверный пароль и недоступный сервер отличаются; тексты ошибок не содержат ни пароля, ни имени пользователя.
func TestDial_UnreachableErrorHasNoSecrets(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("нет локального сокета")
	}
	addr := ln.Addr().String()
	_ = ln.Close() // порт закрыт: соединение будет отклонено
	const (
		user = "example-user-name"
		pw   = "example-secret-value-1"
	)
	_, err = Dial(context.Background(), Params{Host: addr, Share: "share", User: user, Password: pw, Timeout: 2 * time.Second})
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("ожидалась ErrUnreachable, получено %v", err)
	}
	if strings.Contains(err.Error(), pw) || strings.Contains(err.Error(), user) {
		t.Errorf("в ошибке есть учётные данные: %v", err)
	}
}

func TestDial_NeedsTimeout(t *testing.T) {
	if _, err := Dial(context.Background(), Params{Host: "h", Share: "s"}); err == nil {
		t.Error("без срока подключение не открывается")
	}
}

func TestSmbPath(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "Версии 1с": "Версии 1с", "/a/b/": `a\b`, `a\b`: `a\b`, "Версии 1с/8_3": `Версии 1с\8_3`,
	} {
		if got := smbPath(in); got != want {
			t.Errorf("%q → %q, ожидалось %q", in, got, want)
		}
	}
}
