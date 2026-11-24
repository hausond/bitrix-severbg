package store

import (
	"context"
	"testing"
	"time"

	"bitrix-auto/services/billing/internal/domain"
)

func TestSaveServices_AtomicSnapshotsKeepStableIDs(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	a := sampleAccount().Account
	a.Provider = "regru"
	a.Observation.Source = ProviderSource
	a.Balance, a.Terms = nil, nil
	original := a.Observation.ObservedAt
	save := func(services ...domain.Service) error {
		// Непустой срез при нуле элементов обозначает успешный пустой список.
		return db.Save(ctx, []AccountData{{Account: a, Services: append([]domain.Service{}, services...)}})
	}
	list := func(want int) []domain.Service {
		t.Helper()
		got, err := db.ListServices(ctx, 0, 10)
		if err != nil || len(got) != want {
			t.Fatalf("ожидалось %d услуг: %v, %v", want, got, err)
		}
		return got
	}
	domainService := domain.Service{ServiceID: "111", Type: "domain"}
	if err := save(domainService); err != nil {
		t.Fatal(err)
	}
	id := list(1)[0].ID
	a.Observation.ObservedAt = original.Add(time.Second)
	if err := save(domainService, domainService); err == nil {
		t.Fatal("дубликат внутри одного ответа не должен примениться")
	}
	if got := list(1)[0]; !got.Observation.ObservedAt.Equal(original) {
		t.Fatal("некорректный снимок изменил список")
	}
	if err := save(); err != nil {
		t.Fatal(err)
	}
	list(0)
	a.Observation.ObservedAt = original
	if err := save(domainService); err != nil {
		t.Fatal(err)
	}
	list(0)
	a.Observation.ObservedAt = original.Add(2 * time.Second)
	if err := save(domainService); err != nil {
		t.Fatal(err)
	}
	if got := list(1)[0].ID; got != id {
		t.Fatalf("ID вернувшейся услуги изменился: %d -> %d", id, got)
	}
}
