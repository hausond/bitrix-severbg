package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
)

func scheduleOf(t *testing.T, s *Store, id string) domain.PollSchedule {
	t.Helper()
	all, err := s.ListPollSchedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range all {
		if sc.MachineID == id {
			return sc
		}
	}
	t.Fatalf("машины %s нет в расписании", id)
	return domain.PollSchedule{}
}

func TestStore_RecordPoll_UnreachableCountsAndResets(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001")
	for i, want := range []int{1, 2, 3} {
		at := t0.Add(time.Duration(i) * time.Minute)
		if _, err := s.RecordPoll(ctx, "0001", domain.PollStatus, at, "ssh_unreachable"); err != nil {
			t.Fatal(err)
		}
		st := scheduleOf(t, s, "0001").Kinds[domain.PollStatus]
		if st.Failures != want || !st.LastAttempt.Equal(at) {
			t.Fatalf("после %d-й неудачи: %+v", i+1, st)
		}
	}
	// command_timeout — тоже недоступность; другая неудача серию обрывает, как и успех.
	if _, err := s.RecordPoll(ctx, "0001", domain.PollStatus, t0.Add(10*time.Minute), "command_timeout"); err != nil {
		t.Fatal(err)
	}
	if got := scheduleOf(t, s, "0001").Kinds[domain.PollStatus].Failures; got != 4 {
		t.Fatalf("command_timeout: %d", got)
	}
	if _, err := s.RecordPoll(ctx, "0001", domain.PollStatus, t0.Add(11*time.Minute), "bad_output"); err != nil {
		t.Fatal(err)
	}
	if got := scheduleOf(t, s, "0001").Kinds[domain.PollStatus].Failures; got != 0 {
		t.Fatalf("прочая неудача должна сбросить счётчик: %d", got)
	}
	// Счётчики видов независимы.
	if _, err := s.RecordPoll(ctx, "0001", domain.PollPorts, t0, "ssh_unreachable"); err != nil {
		t.Fatal(err)
	}
	sc := scheduleOf(t, s, "0001")
	if sc.Kinds[domain.PollPorts].Failures != 1 || sc.Kinds[domain.PollStatus].Failures != 0 {
		t.Fatalf("счётчики по видам: %+v", sc.Kinds)
	}
	if _, err := s.RecordPoll(ctx, "9999", domain.PollStatus, t0, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("неизвестная машина: %v", err)
	}
}

func TestStore_RecordPoll_PauseOnAuthFailureAndResume(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001")
	ch, err := s.RecordPoll(ctx, "0001", domain.PollStatus, t0, "ssh_auth_failed")
	if err != nil || !ch.Paused || ch.Resumed != "" {
		t.Fatalf("первый отказ: %+v %v", ch, err)
	}
	if m, _ := s.GetMachine(ctx, "0001"); m.PollPausedReason == nil || *m.PollPausedReason != "ssh_auth_failed" {
		t.Fatalf("причина паузы: %v", m.PollPausedReason)
	}
	if sc := scheduleOf(t, s, "0001"); sc.PausedReason != "ssh_auth_failed" {
		t.Fatalf("расписание: %+v", sc)
	}
	// Повторный отказ не «входит в паузу» заново (в аудит второй раз не писать) и может сменить причину.
	ch, _ = s.RecordPoll(ctx, "0001", domain.PollPorts, t0.Add(time.Minute), "host_key_mismatch")
	if ch.Paused || ch.Resumed != "" {
		t.Fatalf("повторный отказ: %+v", ch)
	}
	if m, _ := s.GetMachine(ctx, "0001"); *m.PollPausedReason != "host_key_mismatch" {
		t.Fatalf("причина должна обновиться: %v", *m.PollPausedReason)
	}
	if n, _ := s.CountPausedMachines(ctx); n != 1 {
		t.Fatalf("машин в паузе: %d", n)
	}
	// Успешный опрос снимает паузу и сообщает прежнюю причину.
	ch, err = s.RecordPoll(ctx, "0001", domain.PollStatus, t0.Add(2*time.Minute), "")
	if err != nil || ch.Paused || ch.Resumed != "host_key_mismatch" {
		t.Fatalf("после успеха: %+v %v", ch, err)
	}
	if m, _ := s.GetMachine(ctx, "0001"); m.PollPausedReason != nil {
		t.Fatalf("пауза не снята: %v", *m.PollPausedReason)
	}
	if n, _ := s.CountPausedMachines(ctx); n != 0 {
		t.Fatalf("машин в паузе: %d", n)
	}
}

func TestStore_PauseResumedBySettingsChanges(t *testing.T) {
	ctx := context.Background()
	for name, resume := range map[string]func(t *testing.T, s *Store){
		"пароль": func(t *testing.T, s *Store) {
			pw := domain.Secret("example-new-pw-1")
			if _, err := s.UpdateMachine(ctx, "0001", domain.MachinePatch{Password: &pw}, t0, rec(domain.ActionMachineUpdate)); err != nil {
				t.Fatal(err)
			}
		},
		"отпечаток_хоста": func(t *testing.T, s *Store) {
			if err := s.ClearHostKey(ctx, "0001", t0, rec(domain.ActionForgetHostKey)); err != nil {
				t.Fatal(err)
			}
		},
		"установка_ключа": func(t *testing.T, s *Store) {
			if err := s.MarkKeyInstalled(ctx, "0001", t0, rec(domain.ActionInstallKey)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			addMachines(t, s, "0001")
			if _, err := s.RecordPoll(ctx, "0001", domain.PollStatus, t0, "ssh_auth_failed"); err != nil {
				t.Fatal(err)
			}
			resume(t, s)
			if m, _ := s.GetMachine(ctx, "0001"); m.PollPausedReason != nil {
				t.Fatalf("пауза не снята: %v", *m.PollPausedReason)
			}
			entries, _ := s.ListAudit(ctx, AuditFilter{MachineID: "0001", Limit: 50})
			n := 0
			for _, e := range entries {
				if e.Action == domain.ActionPollResume {
					n++
					if e.Actor != domain.ActorSystem {
						t.Errorf("актор записи о выходе из паузы: %q", e.Actor)
					}
				}
			}
			if n != 1 {
				t.Fatalf("записей poll.resume: %d", n)
			}
		})
	}
}

func TestStore_ChangesWithoutPauseWriteNoResumeAudit(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001")
	if err := s.ClearHostKey(ctx, "0001", t0, rec(domain.ActionForgetHostKey)); err != nil {
		t.Fatal(err)
	}
	entries, _ := s.ListAudit(ctx, AuditFilter{MachineID: "0001", Limit: 50})
	for _, e := range entries {
		if e.Action == domain.ActionPollResume {
			t.Fatalf("паузы не было, а запись о выходе из неё есть: %+v", e)
		}
	}
}

func TestStore_ListPollSchedule_UsesSnapshotTimesAndAttempts(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001", "0002")

	// Машина, опрошенная вручную ещё до автоопроса: время берётся из сохранённых снимков.
	if err := s.SaveStatus(ctx, domain.MachineStatus{MachineID: "0001", CollectedAt: t0, Online: true, System: sampleSystem("PC1")}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplacePorts(ctx, "0001", t0.Add(time.Minute), domain.PortInventory{}); err != nil {
		t.Fatal(err)
	}
	sc := scheduleOf(t, s, "0001")
	if sc.Online == nil || !*sc.Online || !sc.StatusCollectedAt.Equal(t0) ||
		!sc.Kinds[domain.PollStatus].LastAttempt.Equal(t0) || !sc.Kinds[domain.PollPorts].LastAttempt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("расписание по снимкам: %+v", sc)
	}
	if _, ok := sc.Kinds[domain.PollSoftware]; ok {
		t.Errorf("ПО не опрашивали, а в расписании есть: %+v", sc.Kinds)
	}

	// Попытка позже снимка (неудача) переносит время попытки, снимок остаётся прежним.
	if _, err := s.RecordPoll(ctx, "0001", domain.PollPorts, t0.Add(time.Hour), "script_failed"); err != nil {
		t.Fatal(err)
	}
	if got := scheduleOf(t, s, "0001").Kinds[domain.PollPorts].LastAttempt; !got.Equal(t0.Add(time.Hour)) {
		t.Fatalf("время попытки: %v", got)
	}
	// Попытка, записанная раньше времени снимка (например, из старого итога), время снимка не «откатывает».
	if _, err := s.RecordPoll(ctx, "0001", domain.PollPorts, t0.Add(-time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	if got := scheduleOf(t, s, "0001").Kinds[domain.PollPorts].LastAttempt; !got.Equal(t0.Add(time.Minute)) {
		t.Fatalf("время попытки: %v, ожидалось время снимка", got)
	}
	// Машина без опросов: ни состояния, ни попыток.
	sc2 := scheduleOf(t, s, "0002")
	if sc2.Online != nil || !sc2.StatusCollectedAt.IsZero() || len(sc2.Kinds) != 0 || sc2.PausedReason != "" {
		t.Fatalf("новая машина: %+v", sc2)
	}
}

func TestStore_AttemptedAtVisibleInMachineAndSnapshots(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001")
	if m, _ := s.GetMachine(ctx, "0001"); m.StatusAttemptedAt != nil || m.PollPausedReason != nil {
		t.Fatalf("до опросов: %+v", m)
	}
	if err := s.SaveStatus(ctx, domain.MachineStatus{MachineID: "0001", CollectedAt: t0, Online: true, System: sampleSystem("PC1")}); err != nil {
		t.Fatal(err)
	}
	later := t0.Add(time.Hour)
	if err := s.SaveStatus(ctx, domain.MachineStatus{MachineID: "0001", CollectedAt: later, ErrorCode: "ssh_unreachable"}); err != nil {
		t.Fatal(err)
	}
	m, _ := s.GetMachine(ctx, "0001")
	if m.StatusAttemptedAt == nil || !m.StatusAttemptedAt.Equal(later) || m.LastSeenAt == nil || !m.LastSeenAt.Equal(t0) {
		t.Fatalf("попытка и последний ответ различаются: %+v", m)
	}
	if st, _ := s.GetPortsState(ctx, "0001"); st.AttemptedAt != nil {
		t.Fatalf("порты не опрашивали: %+v", st)
	}
	if _, err := s.RecordPoll(ctx, "0001", domain.PollPorts, later, "script_failed"); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.GetPortsState(ctx, "0001"); st.AttemptedAt == nil || !st.AttemptedAt.Equal(later) || st.CollectedAt != nil {
		t.Fatalf("неудачная попытка без снимка: %+v", st)
	}
}

func TestStore_PollRuntimeSwitch(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pc-admin.db")
	s := openAt(t, path, nil)
	if on, err := s.PollRuntimeEnabled(ctx); err != nil || !on {
		t.Fatalf("по умолчанию автоопрос идёт: %v %v", on, err)
	}
	a := domain.AuditRecord{Actor: "admin.test", Caller: "panel", Action: domain.ActionPollToggle, Result: domain.ResultOK, RequestID: "req-1"}
	if changed, err := s.SetPollRuntime(ctx, true, t0, a); err != nil || changed {
		t.Fatalf("включение включённого: %v %v", changed, err)
	}
	if changed, err := s.SetPollRuntime(ctx, false, t0, a); err != nil || !changed {
		t.Fatalf("пауза: %v %v", changed, err)
	}
	if changed, _ := s.SetPollRuntime(ctx, false, t0, a); changed {
		t.Fatal("повторная пауза не должна считаться изменением")
	}
	// Пауза переживает «перезапуск»: база открывается заново.
	_ = s.Close()
	s2 := openAt(t, path, nil)
	if on, err := s2.PollRuntimeEnabled(ctx); err != nil || on {
		t.Fatalf("после переоткрытия: %v %v", on, err)
	}
	if changed, err := s2.SetPollRuntime(ctx, true, t0, a); err != nil || !changed {
		t.Fatalf("возобновление: %v %v", changed, err)
	}
	entries, _ := s2.ListAudit(ctx, AuditFilter{Limit: 20})
	n := 0
	for _, e := range entries {
		if e.Action == domain.ActionPollToggle {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("записей poll.toggle: %d, ожидалось 2 (только изменения)", n)
	}
}

func TestStore_PollStateRemovedWithMachine(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addMachines(t, s, "0001")
	if _, err := s.RecordPoll(ctx, "0001", domain.PollStatus, t0, "ssh_auth_failed"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMachine(ctx, "0001", t0, rec(domain.ActionMachineDelete)); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountPausedMachines(ctx); n != 0 {
		t.Fatalf("пауза удалённой машины осталась: %d", n)
	}
	var rows int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM poll_state").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("итоги опросов удалённой машины остались: %d %v", rows, err)
	}
}
