package domain

import (
	"testing"
	"time"
)

// Все данные в тестах выдуманы: только адреса и подъезды панелей.

var t0 = time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)

func panel(id string) Panel {
	return Panel{ID: id, Site: "МКД Тестовая 1", Entrance: "подъезд 1", Host: "10.0.0.5"}
}

func obs(p Panel, online bool, at time.Time) Observation {
	o := Observation{Panel: p, Online: online, At: at}
	if !online {
		o.Err = "нет связи"
	}
	return o
}

func TestDefaultThresholds(t *testing.T) {
	got := DefaultThresholds()
	if got.ConfirmFail != 3 || got.ConfirmOK != 2 {
		t.Fatalf("DefaultThresholds() = %+v, ожидалось {3 2}", got)
	}
	if !got.Valid() {
		t.Error("пороги по умолчанию должны быть допустимы")
	}
}

func TestThresholds_Valid(t *testing.T) {
	cases := map[string]struct {
		th   Thresholds
		want bool
	}{
		"lower_bound": {Thresholds{1, 1}, true},
		"upper_bound": {Thresholds{100, 100}, true},
		"fail_zero":   {Thresholds{0, 2}, false},
		"fail_101":    {Thresholds{101, 2}, false},
		"ok_zero":     {Thresholds{2, 0}, false},
		"ok_101":      {Thresholds{2, 101}, false},
		"negative":    {Thresholds{-1, 2}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := c.th.Valid(); got != c.want {
				t.Errorf("Thresholds%+v.Valid() = %v, ожидалось %v", c.th, got, c.want)
			}
		})
	}
}

// Первичное появление панели (из unknown) — это не «вернулся»: события нет.
func TestAdvance_FirstOnlineIsUpWithoutEvent(t *testing.T) {
	p := panel("iw-10-0-0-5")
	// Порог возврата 1: одно успешное наблюдение подтверждает Up.
	next := Advance(Status{State: StateUnknown}, obs(p, true, t0), Thresholds{1, 1})
	if next.Status.State != StateUp {
		t.Fatalf("состояние = %q, ожидалось up", next.Status.State)
	}
	if next.Event != nil {
		t.Fatalf("первичное появление не должно порождать событие: %+v", next.Event)
	}
	if !next.Changed {
		t.Error("первый переход в up должен отмечать Changed")
	}
	// Событие «вернулся» возможно только из состояния down.
	if next.Event != nil && next.Event.Kind == EventUp {
		t.Error("EventUp не допустим из неизвестного состояния")
	}
}

// С порогом по умолчанию (2) одно успешное наблюдение ещё не подтверждает Up.
func TestAdvance_ConfirmOKHoldsOne(t *testing.T) {
	p := panel("iw-10-0-0-5")
	next := Advance(Status{State: StateUnknown}, obs(p, true, t0), DefaultThresholds())
	if next.Status.State != StateUnknown {
		t.Fatalf("состояние = %q, ожидалось unknown (порог 2 не достигнут)", next.Status.State)
	}
	if next.Changed || next.Event != nil {
		t.Error("до достижения порога ни изменения состояния, ни события")
	}
}

// Падение подтверждается ровно на ConfirmFail-й неудаче подряд и не раньше.
func TestAdvance_ConfirmFail(t *testing.T) {
	p := panel("iw-10-0-0-5")
	th := Thresholds{ConfirmFail: 3, ConfirmOK: 2}
	cur := Status{State: StateUp, Changed: t0}

	for i := 1; i <= 3; i++ {
		at := t0.Add(time.Duration(i) * time.Minute)
		next := Advance(cur, obs(p, false, at), th)
		switch {
		case i < 3:
			if next.Status.State != StateUp || next.Event != nil {
				t.Fatalf("шаг %d: до порога ожидалось up без события, получено %q %+v",
					i, next.Status.State, next.Event)
			}
			if next.Status.Fail != i {
				t.Fatalf("шаг %d: счётчик неудач = %d, ожидалось %d", i, next.Status.Fail, i)
			}
		default:
			if next.Status.State != StateDown {
				t.Fatalf("шаг %d: состояние = %q, ожидалось down", i, next.Status.State)
			}
			if next.Event == nil || next.Event.Kind != EventDown {
				t.Fatalf("шаг %d: ожидалось событие down, получено %+v", i, next.Event)
			}
			if next.Event.CyclesDown != 3 {
				t.Errorf("CyclesDown = %d, ожидалось 3", next.Event.CyclesDown)
			}
			if !next.Status.Changed.Equal(at) {
				t.Errorf("Changed = %v, ожидалось %v", next.Status.Changed, at)
			}
		}
		cur = next.Status
	}
}

// Дребезг: online, offline(1), online — состояние остаётся up, событий нет,
// счётчик неудач сбрасывается успехом.
func TestAdvance_FlapDoesNotNotify(t *testing.T) {
	p := panel("iw-10-0-0-5")
	th := Thresholds{ConfirmFail: 3, ConfirmOK: 2}
	cur := Status{State: StateUp, Changed: t0}

	steps := []struct {
		name   string
		online bool
		wantOK int
		wantF  int
	}{
		{"online", true, 1, 0},
		{"offline", false, 0, 1},
		{"online", true, 1, 0},
	}
	for i, s := range steps {
		at := t0.Add(time.Duration(i+1) * time.Minute)
		next := Advance(cur, obs(p, s.online, at), th)
		if next.Event != nil {
			t.Fatalf("шаг %s: дребезг не должен порождать событие: %+v", s.name, next.Event)
		}
		if next.Status.State != StateUp {
			t.Fatalf("шаг %s: состояние = %q, ожидалось up", s.name, next.Status.State)
		}
		if next.Status.OK != s.wantOK || next.Status.Fail != s.wantF {
			t.Fatalf("шаг %s: ok=%d fail=%d, ожидалось ok=%d fail=%d",
				s.name, next.Status.OK, next.Status.Fail, s.wantOK, s.wantF)
		}
		cur = next.Status
	}
	if cur.Fail != 0 {
		t.Errorf("после возврата счётчик неудач должен быть сброшен: %d", cur.Fail)
	}
}

// Возврат подтверждается M удачами подряд; событие up с положительным DownFor.
func TestAdvance_Recovery(t *testing.T) {
	p := panel("iw-10-0-0-5")
	th := Thresholds{ConfirmFail: 3, ConfirmOK: 2}
	downAt := t0
	cur := Status{State: StateDown, Changed: downAt, Fail: 3}

	at1 := downAt.Add(5 * time.Minute)
	next := Advance(cur, obs(p, true, at1), th)
	if next.Status.State != StateDown || next.Event != nil {
		t.Fatalf("первая удача не подтверждает возврат: %q %+v", next.Status.State, next.Event)
	}
	if next.Status.OK != 1 || next.Status.Fail != 0 {
		t.Fatalf("счётчики: ok=%d fail=%d, ожидалось ok=1 fail=0", next.Status.OK, next.Status.Fail)
	}
	cur = next.Status

	at2 := downAt.Add(10 * time.Minute)
	next = Advance(cur, obs(p, true, at2), th)
	if next.Status.State != StateUp {
		t.Fatalf("вторая удача: состояние = %q, ожидалось up", next.Status.State)
	}
	if next.Event == nil || next.Event.Kind != EventUp {
		t.Fatalf("ожидалось событие up, получено %+v", next.Event)
	}
	if next.Event.DownFor <= 0 {
		t.Errorf("DownFor = %v, ожидалось больше нуля", next.Event.DownFor)
	}
	if want := at2.Sub(downAt); next.Event.DownFor != want {
		t.Errorf("DownFor = %v, ожидалось %v", next.Event.DownFor, want)
	}
}

// После подтверждённого падения новые неудачи не порождают повторных событий,
// но счётчик продолжает расти.
func TestAdvance_DownEventOnce(t *testing.T) {
	p := panel("iw-10-0-0-5")
	th := Thresholds{ConfirmFail: 1, ConfirmOK: 1}
	cur := Status{State: StateDown, Changed: t0, Fail: 5}
	next := Advance(cur, obs(p, false, t0.Add(time.Minute)), th)
	if next.Event != nil {
		t.Fatalf("повторное событие down не ожидалось: %+v", next.Event)
	}
	if next.Status.Fail != 6 {
		t.Errorf("счётчик неудач = %d, ожидалось 6", next.Status.Fail)
	}
	if next.Changed {
		t.Error("смена состояния не происходила")
	}
}

// Счётчики fail/ok сбрасываются при смене направления наблюдения.
func TestAdvance_CountersResetOnDirectionChange(t *testing.T) {
	p := panel("iw-10-0-0-5")
	th := Thresholds{ConfirmFail: 10, ConfirmOK: 10}

	// Из накопленных неудач приходит успех.
	next := Advance(Status{State: StateUp, Fail: 4}, obs(p, true, t0), th)
	if next.Status.Fail != 0 || next.Status.OK != 1 {
		t.Fatalf("после успеха: ok=%d fail=%d, ожидалось ok=1 fail=0", next.Status.OK, next.Status.Fail)
	}

	// Из накопленных удач приходит неудача.
	next = Advance(Status{State: StateUp, OK: 7}, obs(p, false, t0), th)
	if next.Status.OK != 0 || next.Status.Fail != 1 {
		t.Fatalf("после неудачи: ok=%d fail=%d, ожидалось ok=0 fail=1", next.Status.OK, next.Status.Fail)
	}
	if next.Status.LastErr != "нет связи" {
		t.Errorf("LastErr = %q, ожидалось «нет связи»", next.Status.LastErr)
	}
}

// Успешное наблюдение фиксирует LastOK и очищает текст ошибки.
func TestAdvance_LastOKAndError(t *testing.T) {
	p := panel("iw-10-0-0-5")
	at := t0.Add(time.Hour)
	next := Advance(Status{State: StateUp, LastErr: "старая ошибка"}, obs(p, true, at), Thresholds{1, 1})
	if !next.Status.LastOK.Equal(at) {
		t.Errorf("LastOK = %v, ожидалось %v", next.Status.LastOK, at)
	}
	if next.Status.LastErr != "" {
		t.Errorf("LastErr должен очищаться при успехе: %q", next.Status.LastErr)
	}
}
