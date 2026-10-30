package store

import (
	"bitrix-auto/services/video-access/internal/domain/requests"
	"context"
	"path/filepath"
	"testing"
	"time"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "sub", "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestRequestLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	r, err := s.Create(ctx, 101, "shadow", "")
	if err != nil || r.Status != requests.StatusNew || r.Mode != "shadow" || r.CreatedAt.IsZero() {
		t.Fatalf("create: %+v %v", r, err)
	}
	// Повторный Create не затирает запись.
	r.Status, r.Verdict, r.Reasons, r.HouseID, r.CheckMS = requests.StatusReview, "REVIEW", []string{"owner_mismatch", "no_email"}, "h0001", 1500
	r.CheckedAt = time.Now()
	if err := s.Save(ctx, &r); err != nil {
		t.Fatal(err)
	}
	again, err := s.Create(ctx, 101, "shadow", "")
	if err != nil || again.Status != requests.StatusReview || len(again.Reasons) != 2 || again.HouseID != "h0001" {
		t.Fatalf("повторный create: %+v %v", again, err)
	}

	// Журнал действий.
	if err := s.StartAction(ctx, 101, requests.StatusCommenting, "shadow"); err != nil {
		t.Fatal(err)
	}
	a, ok, err := s.GetAction(ctx, 101, requests.StatusCommenting)
	if err != nil || !ok || a.State != requests.ActionStarted {
		t.Fatalf("started: %+v %v %v", a, ok, err)
	}
	if err := s.FinishAction(ctx, 101, requests.StatusCommenting, "ok"); err != nil {
		t.Fatal(err)
	}
	if a, _, _ = s.GetAction(ctx, 101, requests.StatusCommenting); a.State != requests.ActionDone || a.Result != "ok" || a.FinishedAt.IsZero() {
		t.Fatalf("done: %+v", a)
	}
	if err := s.FinishAction(ctx, 101, requests.StatusEmailing, ""); err == nil {
		t.Fatal("завершение не начатого действия должно быть ошибкой")
	}

	// Незавершённые: review — да; failed без повтора — нет; done — нет.
	s.Create(ctx, 102, "shadow", "")
	f, _ := s.Create(ctx, 103, "shadow", "")
	f.Status = requests.StatusFailed
	s.Save(ctx, &f)
	d, _ := s.Create(ctx, 104, "shadow", "")
	d.Status, d.DoneAt = requests.StatusDone, time.Now()
	s.Save(ctx, &d)
	s.Create(ctx, 105, "live", "")
	un, err := s.Unfinished(ctx, "shadow")
	if err != nil || len(un) != 2 || un[0].DealID != 101 || un[1].DealID != 102 {
		t.Fatalf("unfinished: %+v %v", un, err)
	}

	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Total != 5 || st.ByStatus[requests.StatusReview] != 1 || st.ByReason["no_email"] != 1 || st.GaveUp != 1 ||
		st.Done != 1 || st.Checked != 1 || st.AvgCheck != 1500*time.Millisecond || st.ActionsDone[requests.StatusCommenting] != 1 {
		t.Fatalf("stats: %+v", st)
	}

	// Reset — новая обработка, журнал очищен.
	r, err = s.Reset(ctx, 101, "live", "")
	if err != nil || r.Status != requests.StatusNew || r.Mode != "live" || r.Verdict != "" {
		t.Fatalf("reset: %+v %v", r, err)
	}
	if _, ok, _ := s.GetAction(ctx, 101, requests.StatusCommenting); ok {
		t.Fatal("журнал не очищен")
	}
}

// База первой версии (без колонок ожидания IPEYE) открывается и дополняется.
func TestNewAttemptKeepsJournalHistory(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	r, _ := s.Create(ctx, 7, "live", "video_fragment")
	emailed := time.Date(2026, 10, 21, 10, 0, 0, 0, time.UTC)
	r.Status, r.Verdict, r.Reasons, r.Route = requests.StatusWaitingDocuments, "REVIEW", []string{"egrn_missing"}, requests.RouteResident
	r.ResidentSig, r.ResidentEmailedAt, r.DoneAt = "egrn_missing", emailed, emailed
	if err := s.Save(ctx, &r); err != nil {
		t.Fatal(err)
	}
	for _, step := range []requests.Status{requests.StatusEmailingResident, requests.StatusMovingStage} {
		s.StartAction(ctx, 7, step, "live")
		s.FinishAction(ctx, 7, step, "ok")
	}
	n, err := s.NewAttempt(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if n.Status != requests.StatusNew || n.Attempt != 2 || n.Verdict != "" || len(n.Reasons) != 0 || n.Route != "" || !n.DoneAt.IsZero() ||
		n.Form != "video_fragment" || n.ResidentSig != "egrn_missing" || !n.ResidentEmailedAt.Equal(emailed) {
		t.Fatalf("новая попытка: %+v", n)
	}
	if _, ok, _ := s.GetAction(ctx, 7, requests.StatusEmailingResident); ok {
		t.Fatal("действие прошлой попытки осталось под текущим шагом")
	}
	for _, step := range []requests.Status{"emailing_resident@1", "moving_stage@1", requests.StepReopened} {
		if a, ok, _ := s.GetAction(ctx, 7, step); !ok || a.State != requests.ActionDone {
			t.Fatalf("журнал %s: %+v", step, a)
		}
	}
	// Третья попытка: история второй — под @2, первой — не трогается.
	s.StartAction(ctx, 7, requests.StatusEmailingResident, "live")
	if n, err = s.NewAttempt(ctx, 7); err != nil || n.Attempt != 3 {
		t.Fatalf("третья попытка: %+v %v", n, err)
	}
	for _, step := range []requests.Status{"emailing_resident@1", "emailing_resident@2", "reopened@2", requests.StepReopened} {
		if _, ok, _ := s.GetAction(ctx, 7, step); !ok {
			t.Fatalf("журнал: нет %s", step)
		}
	}
	// Ждущие документы — не в незавершённых.
	n.Status = requests.StatusWaitingDocuments
	s.Save(ctx, &n)
	if u, _ := s.Unfinished(ctx, "live"); len(u) != 0 {
		t.Fatalf("незавершённые: %+v", u)
	}
}

func TestTestObjects(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	for _, o := range []struct {
		kind string
		id   int64
	}{{"contact", 1}, {"deal", 2}, {"deal", 2}} {
		if err := st.AddTestObject(ctx, o.kind, o.id, "A"); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.MarkTestObjectDeleted(ctx, "deal", 2); err != nil {
		t.Fatal(err)
	}
	live, _ := st.TestObjects(ctx, true)
	all, _ := st.TestObjects(ctx, false)
	if len(live) != 1 || live[0].Kind != "contact" || len(all) != 2 {
		t.Errorf("live=%v all=%v", live, all)
	}
}
