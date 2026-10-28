package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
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
	if err != nil || r.Status != StatusNew || r.Mode != "shadow" || r.CreatedAt.IsZero() {
		t.Fatalf("create: %+v %v", r, err)
	}
	// Повторный Create не затирает запись.
	r.Status, r.Verdict, r.Reasons, r.HouseID, r.CheckMS = StatusReview, "REVIEW", []string{"owner_mismatch", "no_email"}, "h0001", 1500
	r.CheckedAt = time.Now()
	if err := s.Save(ctx, &r); err != nil {
		t.Fatal(err)
	}
	again, err := s.Create(ctx, 101, "shadow", "")
	if err != nil || again.Status != StatusReview || len(again.Reasons) != 2 || again.HouseID != "h0001" {
		t.Fatalf("повторный create: %+v %v", again, err)
	}

	// Журнал действий.
	if err := s.StartAction(ctx, 101, StatusCommenting, "shadow"); err != nil {
		t.Fatal(err)
	}
	a, ok, err := s.GetAction(ctx, 101, StatusCommenting)
	if err != nil || !ok || a.State != ActionStarted {
		t.Fatalf("started: %+v %v %v", a, ok, err)
	}
	if err := s.FinishAction(ctx, 101, StatusCommenting, "ok"); err != nil {
		t.Fatal(err)
	}
	if a, _, _ = s.GetAction(ctx, 101, StatusCommenting); a.State != ActionDone || a.Result != "ok" || a.FinishedAt.IsZero() {
		t.Fatalf("done: %+v", a)
	}
	if err := s.FinishAction(ctx, 101, StatusEmailing, ""); err == nil {
		t.Fatal("завершение не начатого действия должно быть ошибкой")
	}

	// Незавершённые: review — да; failed без повтора — нет; done — нет.
	s.Create(ctx, 102, "shadow", "")
	f, _ := s.Create(ctx, 103, "shadow", "")
	f.Status = StatusFailed
	s.Save(ctx, &f)
	d, _ := s.Create(ctx, 104, "shadow", "")
	d.Status, d.DoneAt = StatusDone, time.Now()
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
	if st.Total != 5 || st.ByStatus[StatusReview] != 1 || st.ByReason["no_email"] != 1 || st.GaveUp != 1 ||
		st.Done != 1 || st.Checked != 1 || st.AvgCheck != 1500*time.Millisecond || st.ActionsDone[StatusCommenting] != 1 {
		t.Fatalf("stats: %+v", st)
	}

	// Reset — новая обработка, журнал очищен.
	r, err = s.Reset(ctx, 101, "live", "")
	if err != nil || r.Status != StatusNew || r.Mode != "live" || r.Verdict != "" {
		t.Fatalf("reset: %+v %v", r, err)
	}
	if _, ok, _ := s.GetAction(ctx, 101, StatusCommenting); ok {
		t.Fatal("журнал не очищен")
	}
}

// База первой версии (без колонок ожидания IPEYE) открывается и дополняется.
func TestMigrateOldDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(schema, `,
	request_ref     TEXT    NOT NULL DEFAULT '',
	waiting_since   INTEGER NOT NULL DEFAULT 0,
	reminded_at     INTEGER NOT NULL DEFAULT 0,
	reminders       INTEGER NOT NULL DEFAULT 0,
	access_note     TEXT    NOT NULL DEFAULT ''`, "", 1)
	if old == schema {
		t.Fatal("в схеме не найдены новые колонки")
	}
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO requests (deal_id, mode, status, created_at, updated_at) VALUES (7, 'shadow', 'done', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, ok, err := s.Get(ctx, 7)
	if err != nil || !ok || r.Status != StatusDone || r.RequestRef != "" {
		t.Fatalf("старая запись: %+v %v", r, err)
	}
	now := time.UnixMilli(time.Now().UnixMilli())
	r.Status, r.RequestRef, r.WaitingSince, r.RemindedAt, r.Reminders, r.AccessNote = StatusWaitingUser, "todo:9", now, now, 2, "missing=1"
	if err := s.Save(ctx, &r); err != nil {
		t.Fatal(err)
	}
	r, _, _ = s.Get(ctx, 7)
	if r.RequestRef != "todo:9" || !r.WaitingSince.Equal(now) || !r.RemindedAt.Equal(now) || r.Reminders != 2 || r.AccessNote != "missing=1" {
		t.Fatalf("новые поля: %+v", r)
	}
}

func TestNewAttemptKeepsJournalHistory(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	r, _ := s.Create(ctx, 7, "live", "video_fragment")
	emailed := time.Date(2026, 10, 21, 10, 0, 0, 0, time.UTC)
	r.Status, r.Verdict, r.Reasons, r.Route = StatusWaitingDocuments, "REVIEW", []string{"egrn_missing"}, RouteResident
	r.ResidentSig, r.ResidentEmailedAt, r.DoneAt = "egrn_missing", emailed, emailed
	if err := s.Save(ctx, &r); err != nil {
		t.Fatal(err)
	}
	for _, step := range []Status{StatusEmailingResident, StatusMovingStage} {
		s.StartAction(ctx, 7, step, "live")
		s.FinishAction(ctx, 7, step, "ok")
	}
	n, err := s.NewAttempt(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if n.Status != StatusNew || n.Attempt != 2 || n.Verdict != "" || len(n.Reasons) != 0 || n.Route != "" || !n.DoneAt.IsZero() ||
		n.Form != "video_fragment" || n.ResidentSig != "egrn_missing" || !n.ResidentEmailedAt.Equal(emailed) {
		t.Fatalf("новая попытка: %+v", n)
	}
	if _, ok, _ := s.GetAction(ctx, 7, StatusEmailingResident); ok {
		t.Fatal("действие прошлой попытки осталось под текущим шагом")
	}
	for _, step := range []Status{"emailing_resident@1", "moving_stage@1", StepReopened} {
		if a, ok, _ := s.GetAction(ctx, 7, step); !ok || a.State != ActionDone {
			t.Fatalf("журнал %s: %+v", step, a)
		}
	}
	// Третья попытка: история второй — под @2, первой — не трогается.
	s.StartAction(ctx, 7, StatusEmailingResident, "live")
	if n, err = s.NewAttempt(ctx, 7); err != nil || n.Attempt != 3 {
		t.Fatalf("третья попытка: %+v %v", n, err)
	}
	for _, step := range []Status{"emailing_resident@1", "emailing_resident@2", "reopened@2", StepReopened} {
		if _, ok, _ := s.GetAction(ctx, 7, step); !ok {
			t.Fatalf("журнал: нет %s", step)
		}
	}
	// Ждущие документы — не в незавершённых.
	n.Status = StatusWaitingDocuments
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
