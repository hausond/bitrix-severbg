package onecupdate_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/smbshare"
)

func (e *env) ensure() {
	e.t.Helper()
	if err := e.svc.EnsureManifest(context.Background()); err != nil {
		e.t.Fatalf("EnsureManifest: %v", err)
	}
}

func (e *env) manifest() domain.Manifest {
	e.t.Helper()
	m, ok, err := e.svc.Manifest(context.Background(), version)
	if err != nil || !ok {
		e.t.Fatalf("манифест: ok=%v err=%v", ok, err)
	}
	return m
}

func TestManifest_BuildsHashesOfEveryFile(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.share.putGoodDistribution()
	e.setReference(domain.OneCSourceDir)
	e.ensure()
	m := e.manifest()
	if m.State != domain.ManifestReady || m.Files != 4 || m.Bytes != 9+9+19+1 || m.BuiltAt == nil || m.ErrorCode != "" {
		t.Fatalf("манифест: %+v", m)
	}
	files, err := e.st.LoadManifestFiles(context.Background(), version)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]domain.ManifestFile{}
	for _, f := range files {
		got[f.RelPath] = f
	}
	for rel, content := range map[string]string{"1049.mst": "mst-bytes", "1CEnterprise 8 (x86-64).msi": "msi-bytes", "Data1.cab": "cab-bytes-cab-bytes",
		"sub dir/readme.txt": "x"} {
		f, ok := got[rel]
		if !ok || f.SHA256 != sum(content) || f.Size != int64(len(content)) {
			t.Errorf("%s: %+v", rel, f)
		}
	}
}

// Готовый манифест не пересчитывается, пока каталог версии не изменился; изменился — считается заново.
func TestManifest_RebuildOnlyWhenSourceChanges(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.share.putGoodDistribution()
	e.setReference(domain.OneCSourceDir)
	e.ensure()
	e.ensure()
	if n := e.share.dialCount(); n != 1 {
		t.Fatalf("подключений к обменке: %d, ожидалось 1", n)
	}
	e.share.mtime = e.share.mtime.Add(time.Minute)
	e.share.put("Data1.cab", "other-cab")
	e.setReference(domain.OneCSourceDir)
	e.ensure()
	if n := e.share.dialCount(); n != 2 {
		t.Errorf("после смены каталога манифест считается заново: подключений %d", n)
	}
	files, _ := e.st.LoadManifestFiles(context.Background(), version)
	for _, f := range files {
		if f.RelPath == "Data1.cab" && f.SHA256 != sum("other-cab") {
			t.Error("хэш не обновился")
		}
	}
}

func TestManifest_Failures(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *env)
		code  string
	}{
		{"дистрибутив — архив", func(e *env) { e.share.putGoodDistribution(); e.setReference(domain.OneCSourceFile) }, domain.ManifestErrArchive},
		{"небезопасное имя", func(e *env) {
			e.share.putGoodDistribution()
			e.share.put("bad*name.txt", "x")
			e.setReference(domain.OneCSourceDir)
		}, domain.ManifestErrUnsafeName},
		{"слишком много файлов", func(e *env) {
			e.share.putGoodDistribution()
			e.share.put("a.txt", "x")
			e.share.put("b.txt", "x")
			e.setReference(domain.OneCSourceDir)
		}, domain.ManifestErrTooLarge},
		{"нет установщика", func(e *env) { e.share.put("readme.txt", "x"); e.setReference(domain.OneCSourceDir) }, domain.ManifestErrNoInstaller},
		{"каталога нет", func(e *env) { e.setReference(domain.OneCSourceDir) }, domain.OneCErrPathNotFound},
		{"обменка недоступна", func(e *env) {
			e.share.putGoodDistribution()
			e.share.dialErr = smbshare.ErrUnreachable
			e.setReference(domain.OneCSourceDir)
		}, domain.OneCErrUnreachable},
		{"размер изменился при чтении", func(e *env) {
			e.share.putGoodDistribution()
			e.share.sizes["Версии 1с/"+version+"/Data1.cab"] = 999
			e.setReference(domain.OneCSourceDir)
		}, domain.ManifestErrReadFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, envOpts{update: func(u *config.OneCUpdate) {
				if c.code == domain.ManifestErrTooLarge {
					u.ManifestMaxFiles = 5
				}
			}})
			c.setup(e)
			e.ensure()
			m := e.manifest()
			if m.State != domain.ManifestFailed || m.ErrorCode != c.code {
				t.Fatalf("манифест: %+v", m)
			}
			if files, _ := e.st.LoadManifestFiles(context.Background(), version); len(files) != 0 {
				t.Errorf("у неудачного манифеста файлов нет: %d", len(files))
			}
		})
	}
}

func TestManifest_ByteLimit(t *testing.T) {
	e := newEnv(t, envOpts{update: func(u *config.OneCUpdate) { u.ManifestMaxBytes = 30 }})
	e.share.putGoodDistribution()
	e.setReference(domain.OneCSourceDir)
	e.ensure()
	if m := e.manifest(); m.State != domain.ManifestFailed || m.ErrorCode != domain.ManifestErrTooLarge {
		t.Fatalf("манифест: %+v", m)
	}
}

// Отказ учётной записи включает предохранитель; пока он включён, расчёт к обменке не обращается.
func TestManifest_AuthFailureTripsFuse(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.share.putGoodDistribution()
	e.share.dialErr = smbshare.ErrAuth
	e.setReference(domain.OneCSourceDir)
	e.ensure()
	if m := e.manifest(); m.State != domain.ManifestFailed || m.ErrorCode != domain.OneCErrAuthFailed {
		t.Fatalf("манифест: %+v", m)
	}
	if e.share.reportCount() != 1 {
		t.Errorf("предохранитель: %d отчётов", e.share.reportCount())
	}
	dials := e.share.dialCount()
	e.ensure()
	if e.share.dialCount() != dials {
		t.Error("при остановленной работе с обменкой подключений нет")
	}
}

// Временная неудача повторяется не раньше чем через 10 минут; неудача по существу (нет установщика) — не повторяется.
func TestManifest_RetryOfTransientFailure(t *testing.T) {
	var mu sync.Mutex
	now := t0
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	e := newEnv(t, envOpts{now: clock})
	e.share.putGoodDistribution()
	e.share.dialErr = smbshare.ErrUnreachable
	e.setReference(domain.OneCSourceDir)
	e.ensure()
	if n := e.share.dialCount(); n != 1 {
		t.Fatalf("подключений %d", n)
	}
	advance(5 * time.Minute)
	e.ensure()
	if n := e.share.dialCount(); n != 1 {
		t.Errorf("раньше 10 минут повтора нет: %d", n)
	}
	advance(6 * time.Minute)
	e.share.dialErr = nil
	e.ensure()
	if m := e.manifest(); m.State != domain.ManifestReady {
		t.Errorf("после повтора манифест готов: %+v", m)
	}

	e2 := newEnv(t, envOpts{now: clock})
	e2.share.put("readme.txt", "x")
	e2.setReference(domain.OneCSourceDir)
	e2.ensure()
	advance(time.Hour)
	e2.ensure()
	if n := e2.share.dialCount(); n != 1 {
		t.Errorf("неудача по существу не повторяется: %d подключений", n)
	}
}

func TestManifest_NoReferenceNoAccess(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.ensure()
	if e.share.dialCount() != 0 {
		t.Error("без эталона к обменке не обращаются")
	}
}
