package main

import (
	"testing"

	"bitrix-auto/services/video-access/internal/config"
	"bitrix-auto/services/video-access/internal/domain/requests"
)

func TestSyntheticFormTitle(t *testing.T) {
	sc := config.Default().Service
	for _, id := range []string{"ipeye_access", "video_fragment"} {
		title, err := syntheticFormTitle(sc, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if !requests.HasTestTag(title) {
			t.Errorf("%s: в названии %q нет метки теста", id, title)
		}
	}
	if _, err := syntheticFormTitle(sc, "unknown"); err == nil {
		t.Error("неизвестная форма — ошибка")
	}
	if requests.NewTitleMatcher(sc.Forms[0].TitleContains).Match(sourceTitle) ||
		requests.NewTitleMatcher(sc.Forms[1].TitleContains).Match(sourceTitle) {
		t.Errorf("название источника %q не должно узнаваться как форма", sourceTitle)
	}
}

func TestParseSetFields(t *testing.T) {
	got, err := parseSetFields([]string{"UF_CRM_STREET=42", "UF_CRM_HOUSE=999", "UF_CRM_NOTE=Тестовая"})
	if err != nil {
		t.Fatal(err)
	}
	if got["UF_CRM_STREET"] != float64(42) || got["UF_CRM_NOTE"] != "Тестовая" {
		t.Errorf("поля: %#v", got)
	}
	for _, bad := range []string{"title=x", "UF_CRM_X"} {
		if _, err := parseSetFields([]string{bad}); err == nil {
			t.Errorf("%q: ожидалась ошибка", bad)
		}
	}
}
