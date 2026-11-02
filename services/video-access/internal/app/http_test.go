package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/video-access/internal/httpapi"
)

func TestCheckLiveAll_ByDeployRole(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cases := []struct {
		name, file string
		allowed    bool
	}{
		{"no_file", filepath.Join(dir, "missing"), false},
		{"garbage", write("junk", "live please"), false},
		{"reference", write("ref", "reference\n"), true},
		{"production", write("prod", "production"), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			role := deployrole.Load(func(k string) string {
				if k == deployrole.EnvFile {
					return c.file
				}
				return ""
			})
			if err := checkLiveAll(role.Role); (err == nil) != c.allowed {
				t.Errorf("роль %s: ошибка %v, ожидалось разрешено=%t", role.Role, err, c.allowed)
			}
		})
	}
}

func TestPanelAuth(t *testing.T) {
	if a, err := panelAuth([]string{"VIDEO_ACCESS_BITRIX_GW_TOKEN=example-not-panel"}); a != nil || err != nil {
		t.Errorf("нет токенов API: %v %v", a, err)
	}
	t.Setenv("VIDEO_ACCESS_TOKEN_PANEL", "")
	if _, err := panelAuth([]string{"VIDEO_ACCESS_TOKEN_PANEL="}); err == nil {
		t.Error("пустой токен — ошибка старта")
	}
	t.Setenv("VIDEO_ACCESS_TOKEN_PANEL", "example-panel-token")
	a, err := panelAuth([]string{"VIDEO_ACCESS_TOKEN_PANEL=example-panel-token"})
	if err != nil || a == nil || len(a.Callers()) != 1 || a.Callers()[0] != "panel" {
		t.Errorf("токен панели: %v %v", a, err)
	}
}

func TestScheduler(t *testing.T) {
	s := newScheduler()
	now := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	if err := s.Enqueue(now); err != nil {
		t.Fatal(err)
	}
	if err := s.Enqueue(now); !errors.Is(err, httpapi.ErrCycleBusy) {
		t.Errorf("второй раз до начала цикла: %v", err)
	}
	select {
	case <-s.Wake():
	default:
		t.Fatal("нет сигнала о внеочередном цикле")
	}
	s.begin(now)
	if st := s.State(); st.Queued || st.Last == nil || !st.Last.FinishedAt.IsZero() {
		t.Errorf("цикл идёт: %+v", st)
	}
	if err := s.Enqueue(now); !errors.Is(err, httpapi.ErrCycleBusy) {
		t.Errorf("во время цикла: %v", err)
	}
	s.finish(now.Add(2*time.Second), 3, errors.New("example error"))
	st := s.State()
	if st.Last.Processed != 3 || st.Last.Error != "example error" || st.Last.FinishedAt.Sub(st.Last.StartedAt) != 2*time.Second {
		t.Errorf("итог цикла: %+v", st.Last)
	}
	if err := s.Enqueue(now); err != nil {
		t.Errorf("после цикла: %v", err)
	}
}
