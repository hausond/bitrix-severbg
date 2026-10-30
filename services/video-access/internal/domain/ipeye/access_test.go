package ipeye_test

import (
	"testing"

	"bitrix-auto/services/video-access/internal/domain/ipeye"
)

// Все логины в тестах выдуманы.

func TestCheckAccess(t *testing.T) {
	watch := ipeye.Rights{OnlinePlay: true, ArchMap: true, ArchiveAlarms: true}
	user := map[string]ipeye.Rights{"c1": watch, "c2": watch}
	if a := ipeye.CheckAccess(user, []string{"c1", "c2"}); !a.Match() || a.Signature() != "" {
		t.Fatalf("совпадение: %+v", a)
	}
	a := ipeye.CheckAccess(map[string]ipeye.Rights{
		"c1": {OnlinePlay: true},                              // без архива
		"c3": watch,                                           // лишняя
		"c2": {OnlinePlay: true, ArchMap: true, DevDel: true}, // администратор
	}, []string{"c1", "c2", "c4"})
	if a.Match() || len(a.NoArchive) != 1 || len(a.Extra) != 1 || len(a.Admin) != 1 || len(a.Missing) != 1 ||
		a.Signature() != "missing=1,no_archive=1,extra=1,admin=1" {
		t.Fatalf("расхождения: %+v", a)
	}
	if ipeye.CheckAccess(nil, nil).Match() {
		t.Fatal("пустая группа не может совпасть")
	}
	// Камеры подъезда/этажа (allowed) сверх обязательных — не лишние; чужие — лишние.
	user = map[string]ipeye.Rights{"c1": watch, "c2": watch, "p1": watch}
	if a := ipeye.CheckAccessWith(user, []string{"c1", "c2"}, map[string]bool{"p1": true}); !a.Match() {
		t.Fatalf("с подъездом: %+v", a)
	}
	user["z9"] = watch
	if a := ipeye.CheckAccessWith(user, []string{"c1", "c2"}, map[string]bool{"p1": true}); a.Match() || len(a.Extra) != 1 {
		t.Fatalf("чужая камера: %+v", a)
	}
}

func TestMaskLogin(t *testing.T) {
	for in, want := range map[string]string{
		"ls12345":         "ls#####",
		"Ivanov_II":       "I********",
		"ivan1990":        "i***####",
		"anna@example.ru": "a**************",
		"":                "—",
	} {
		if got := ipeye.MaskLogin(in); got != want {
			t.Errorf("MaskLogin(%q) = %q, want %q", in, got, want)
		}
	}
}
