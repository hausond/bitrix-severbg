package bitrixgw

import "testing"

// TestFileDealsEvictsOldest: карта «файл → сделка» ограничена — старые записи
// вытесняются, а не копятся всё время работы процесса.
func TestFileDealsEvictsOldest(t *testing.T) {
	f := newFileDeals(3)
	for id := int64(1); id <= 3; id++ {
		f.Store(id, id*10)
	}
	// Обращение продлевает жизнь записи 1 (LRU): теперь вытеснится 2.
	if _, ok := f.Load(1); !ok {
		t.Fatal("файл 1 должен быть в карте")
	}
	f.Store(4, 40)

	if _, ok := f.Load(1); !ok {
		t.Error("файл 1 использован недавно — должен остаться")
	}
	if _, ok := f.Load(4); !ok {
		t.Error("файл 4 только что добавлен — должен быть в карте")
	}
	if _, ok := f.Load(2); ok {
		t.Error("файл 2 самый старый — должен быть вытеснен")
	}
}

// TestFileDealsOverwritesSameFile: повторная запись того же файла не растит карту.
func TestFileDealsOverwritesSameFile(t *testing.T) {
	f := newFileDeals(2)
	f.Store(7, 100)
	f.Store(7, 200)
	if deal, ok := f.Load(7); !ok || deal != 200 {
		t.Fatalf("файл 7: сделка %d, ok=%v; ожидалось 200", deal, ok)
	}
	if len(f.m) != 1 {
		t.Fatalf("записей %d, ожидалась 1", len(f.m))
	}
}

// TestFileDealsUnknownFile: неизвестный файл — не найдено (скачивание отклонится).
func TestFileDealsUnknownFile(t *testing.T) {
	if _, ok := newFileDeals(2).Load(99); ok {
		t.Error("неизвестный файл не должен находиться")
	}
}
