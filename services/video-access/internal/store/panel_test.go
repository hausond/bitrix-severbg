package store

import (
	"context"
	"testing"
	"time"

	"bitrix-auto/services/video-access/internal/domain/requests"
)

func TestListRequests_FiltersAndCursor(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	base := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	states := []struct {
		id      int64
		status  requests.Status
		verdict string
		route   string
	}{
		{9001, requests.StatusDone, "PASS", ""},
		{9002, requests.StatusDone, "REVIEW", requests.RouteResident},
		{9003, requests.StatusWaitingDocuments, "REVIEW", requests.RouteResident},
		{9004, requests.StatusDone, "REVIEW", requests.RouteStaff},
		{9005, requests.StatusChecking, "", ""},
	}
	for i, st := range states {
		s.now = func() time.Time { return base.Add(time.Duration(i) * time.Minute) }
		r, err := s.Create(ctx, st.id, "shadow", "ipeye_access")
		if err != nil {
			t.Fatal(err)
		}
		r.Status, r.Verdict, r.Route = st.status, st.verdict, st.route
		if err := s.Save(ctx, &r); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(items []requests.State) []int64 {
		var out []int64
		for _, r := range items {
			out = append(out, r.DealID)
		}
		return out
	}
	cases := []struct {
		name string
		f    RequestFilter
		want []int64
	}{
		{"all_newest_first", RequestFilter{Limit: 10}, []int64{9005, 9004, 9003, 9002, 9001}},
		{"route_auto", RequestFilter{Route: requests.RouteAuto, Limit: 10}, []int64{9001}},
		{"route_resident", RequestFilter{Route: requests.RouteResident, Limit: 10}, []int64{9003, 9002}},
		{"verdict_and_status", RequestFilter{Verdict: "REVIEW", Statuses: []requests.Status{requests.StatusDone}, Limit: 10},
			[]int64{9004, 9002}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			items, next, err := s.ListRequests(ctx, c.f)
			if err != nil || next != nil || !equalIDs(ids(items), c.want) {
				t.Errorf("ListRequests = %v, next %v, %v; ожидалось %v", ids(items), next, err, c.want)
			}
		})
	}
	var got []int64
	f := RequestFilter{Limit: 2}
	for page := 0; page < 5; page++ {
		items, next, err := s.ListRequests(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, ids(items)...)
		if next == nil {
			break
		}
		f.After = next
	}
	if !equalIDs(got, []int64{9005, 9004, 9003, 9002, 9001}) {
		t.Errorf("постранично: %v", got)
	}
}

func TestListActions_Cursor(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	at := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return at }
	// Одинаковое время начала — порядок по rowid.
	for _, step := range []requests.Status{requests.StatusSettingPassword, requests.StatusEmailing, requests.StatusMovingStage} {
		if err := s.StartAction(ctx, 9001, step, "live"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.StartAction(ctx, 9002, requests.StatusCommenting, "shadow"); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAction(ctx, 9001, requests.StatusEmailing, "ok"); err != nil {
		t.Fatal(err)
	}
	var steps []requests.Status
	f := ActionFilter{DealID: 9001, Limit: 2}
	for page := 0; page < 5; page++ {
		items, next, err := s.ListActions(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range items {
			if a.DealID != 9001 {
				t.Errorf("чужая сделка в выборке: %d", a.DealID)
			}
			steps = append(steps, a.Step)
		}
		if next == nil {
			break
		}
		f.After = next
	}
	want := []requests.Status{requests.StatusMovingStage, requests.StatusEmailing, requests.StatusSettingPassword}
	if len(steps) != len(want) {
		t.Fatalf("шаги: %v", steps)
	}
	for i := range want {
		if steps[i] != want[i] {
			t.Errorf("шаги: %v, ожидалось %v", steps, want)
		}
	}
	all, _, err := s.ListActions(ctx, ActionFilter{Limit: 10})
	if err != nil || len(all) != 4 {
		t.Errorf("весь журнал: %d записей, %v", len(all), err)
	}
}

func TestIdempotentResponse_StoredAndExpires(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	now := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if _, ok, err := s.FindIdempotent(ctx, "panel", "panel:cycle:1:start"); ok || err != nil {
		t.Fatalf("ключа ещё нет: %t %v", ok, err)
	}
	want := IdempotentResponse{Status: 202, Body: []byte(`{"queued_at":"2026-10-30T09:00:00Z"}`)}
	if err := s.SaveIdempotent(ctx, "panel", "panel:cycle:1:start", want, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.FindIdempotent(ctx, "panel", "panel:cycle:1:start")
	if err != nil || !ok || got.Status != 202 || string(got.Body) != string(want.Body) {
		t.Fatalf("сохранённый ответ: %+v %t %v", got, ok, err)
	}
	if _, ok, _ := s.FindIdempotent(ctx, "other", "panel:cycle:1:start"); ok {
		t.Error("ключ другого вызывающего не должен находиться")
	}
	now = now.Add(24*time.Hour + time.Second)
	if _, ok, err := s.FindIdempotent(ctx, "panel", "panel:cycle:1:start"); ok || err != nil {
		t.Errorf("истёкший ключ: %t %v", ok, err)
	}
}

func equalIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
