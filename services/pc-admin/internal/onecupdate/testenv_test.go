package onecupdate_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/onecupdate"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/smbshare"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Выдуманные учётные данные обменки: тесты проверяют, что они не попадают в журнал, аудит, метрики и задачи.
const (
	testUser = "example-smb-user"
	testPass = "example-smb-secret-77"

	version = "8.3.27.2342"
	m1      = "0190a000-0000-7000-8000-000000000001"
	m2      = "0190a000-0000-7000-8000-000000000002"
)

var t0 = time.Date(2026, 11, 9, 8, 0, 0, 0, time.UTC)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fakeShare — обменка и предохранитель: дерево файлов в памяти, счётчики подключений и отказов.
type fakeShare struct {
	mu        sync.Mutex
	files     map[string]string // путь от корня ресурса → содержимое
	sizes     map[string]int64  // подмена размера в каталоге (файл изменился во время чтения)
	dialErr   error
	dials     int
	paused    string
	reports   int
	mtime     time.Time
	cfg       config.OneC
	listCalls int
}

func newShare() *fakeShare {
	return &fakeShare{files: map[string]string{}, sizes: map[string]int64{}, mtime: t0.Add(-time.Hour), cfg: config.OneC{
		User: domain.Secret(testUser), Password: domain.Secret(testPass), Domain: ".", ShareHost: "files.example.test",
		ShareName: "share", SharePath: "Версии 1с", CheckInterval: time.Hour, Timeout: time.Second}}
}

// put кладёт файл дистрибутива версии (путь — от каталога версии).
func (s *fakeShare) put(rel, content string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path.Join(s.cfg.SharePath, version, rel)] = content
}

// putGoodDistribution — минимальный дистрибутив: установщик, трансформация и файл в подкаталоге.
func (s *fakeShare) putGoodDistribution() {
	s.put("1CEnterprise 8 (x86-64).msi", "msi-bytes")
	s.put("1049.mst", "mst-bytes")
	s.put("Data1.cab", "cab-bytes-cab-bytes")
	s.put("sub dir/readme.txt", "x")
}

func (s *fakeShare) Configured() bool { return true }
func (s *fakeShare) PausedReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}
func (s *fakeShare) ReportAuthFailure(context.Context, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = domain.OneCErrAuthFailed
	s.reports++
}
func (s *fakeShare) Config() config.OneC { return s.cfg }
func (s *fakeShare) ShareParams() smbshare.Params {
	return smbshare.Params{Host: s.cfg.ShareHost, Share: s.cfg.ShareName, User: s.cfg.User, Password: s.cfg.Password, Domain: s.cfg.Domain}
}
func (s *fakeShare) Dialer() smbshare.Dialer {
	return func(context.Context, smbshare.Params) (smbshare.Reader, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.dials++
		if s.dialErr != nil {
			return nil, s.dialErr
		}
		return &fakeReader{s: s}, nil
	}
}
func (s *fakeShare) dialCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dials
}
func (s *fakeShare) reportCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reports
}

type fakeReader struct{ s *fakeShare }

func (r *fakeReader) List(_ context.Context, dir string) ([]smbshare.Entry, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.listCalls++
	dir = strings.Trim(dir, "/")
	seen := map[string]smbshare.Entry{}
	for p, content := range r.s.files {
		if !strings.HasPrefix(p, dir+"/") {
			continue
		}
		rest := strings.TrimPrefix(p, dir+"/")
		name, tail, nested := strings.Cut(rest, "/")
		if nested {
			seen[name] = smbshare.Entry{Name: name, IsDir: true, ModTime: r.s.mtime}
			continue
		}
		size := int64(len(content))
		if v, ok := r.s.sizes[p]; ok {
			size = v
		}
		_ = tail
		seen[name] = smbshare.Entry{Name: name, Size: size, ModTime: r.s.mtime}
	}
	if len(seen) == 0 {
		return nil, smbshare.ErrNotFound
	}
	out := make([]smbshare.Entry, 0, len(seen))
	for _, e := range seen {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (r *fakeReader) Stat(context.Context, string) (smbshare.Entry, error) {
	return smbshare.Entry{}, errors.New("не используется")
}

func (r *fakeReader) Open(_ context.Context, name string) (io.ReadCloser, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	c, ok := r.s.files[strings.Trim(name, "/")]
	if !ok {
		return nil, smbshare.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(c)), nil
}

func (r *fakeReader) Close() error { return nil }

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// fakeRemote — машины: ответы команд задаются функциями, вызовы записываются.
type fakeRemote struct {
	mu    sync.Mutex
	calls []string

	preflight func() (domain.PreflightFacts, error)
	stage     func(params map[string]any) (domain.CommandResult, error)
	install   func() (domain.CommandResult, error)
	status    func(n int) (domain.RemoteJobStatus, error)
	cleanup   func() (domain.CommandResult, error)
	software  func(m domain.Machine) (domain.SoftwareState, error)

	statusCalls   int
	stageParams   []map[string]any
	installParams []map[string]any
	inStage, peak int
	stageHold     time.Duration
	// kinds — виды, с которыми вызывали OnecPreflight.
	kinds []domain.JobKind
}

func goodFacts() domain.PreflightFacts {
	return domain.PreflightFacts{OSBuild: 19045, OS64: true, SmbMapping: true, FreeBytes: 100 << 30}
}

func exit(n int) *int { return &n }

func newRemote() *fakeRemote {
	return &fakeRemote{
		preflight: func() (domain.PreflightFacts, error) { return goodFacts(), nil },
		stage: func(map[string]any) (domain.CommandResult, error) {
			return domain.CommandResult{Status: domain.CmdStaged}, nil
		},
		install: func() (domain.CommandResult, error) { return domain.CommandResult{Status: "started"}, nil },
		status: func(n int) (domain.RemoteJobStatus, error) {
			if n < 2 {
				return domain.RemoteJobStatus{Found: true, State: domain.RemoteJobRunning}, nil
			}
			return domain.RemoteJobStatus{Found: true, State: domain.RemoteJobDone, ExitCode: exit(0)}, nil
		},
		cleanup: func() (domain.CommandResult, error) { return domain.CommandResult{Status: domain.CmdCleaned}, nil },
	}
}

func (f *fakeRemote) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
}

func (f *fakeRemote) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeRemote) count(call string) int {
	n := 0
	for _, c := range f.callList() {
		if c == call {
			n++
		}
	}
	return n
}

func (f *fakeRemote) OnecPreflight(_ context.Context, _ domain.Machine, kind domain.JobKind) (domain.PreflightFacts, error) {
	f.record("preflight")
	f.mu.Lock()
	f.kinds = append(f.kinds, kind)
	f.mu.Unlock()
	return f.preflight()
}

func (f *fakeRemote) OnecJobStatus(context.Context, domain.Machine, string, string) (domain.RemoteJobStatus, error) {
	f.mu.Lock()
	n := f.statusCalls
	f.statusCalls++
	f.calls = append(f.calls, "status")
	f.mu.Unlock()
	return f.status(n)
}

func (f *fakeRemote) OnecStage(_ context.Context, _ domain.Machine, params map[string]any, _ time.Duration) (domain.CommandResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "stage")
	f.stageParams = append(f.stageParams, params)
	f.inStage++
	f.peak = max(f.peak, f.inStage)
	hold := f.stageHold
	f.mu.Unlock()
	if hold > 0 {
		time.Sleep(hold)
	}
	defer func() {
		f.mu.Lock()
		f.inStage--
		f.mu.Unlock()
	}()
	return f.stage(params)
}

func (f *fakeRemote) OnecInstallStart(_ context.Context, _ domain.Machine, params map[string]any) (domain.CommandResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "install_start")
	f.installParams = append(f.installParams, params)
	f.mu.Unlock()
	return f.install()
}

func (f *fakeRemote) OnecCleanup(context.Context, domain.Machine, map[string]any) (domain.CommandResult, error) {
	f.record("cleanup")
	return f.cleanup()
}

func (f *fakeRemote) RefreshSoftware(_ context.Context, _ remote.Who, m domain.Machine) (domain.SoftwareState, error) {
	f.record("refresh_software")
	if f.software != nil {
		return f.software(m)
	}
	return domain.SoftwareState{MachineID: m.ID}, nil
}

type env struct {
	t     *testing.T
	st    *store.Store
	rem   *fakeRemote
	share *fakeShare
	svc   *onecupdate.Service
	logs  *syncBuf
	reg   *metrics.Registry
	now   func() time.Time
	guard domain.Guard
}

type envOpts struct {
	update func(*config.OneCUpdate)
	guard  domain.WriteMode
	now    func() time.Time
}

func newEnv(t *testing.T, o envOpts) *env {
	t.Helper()
	if o.guard == "" {
		o.guard = domain.WriteAll
	}
	if o.now == nil {
		o.now = time.Now
	}
	guard, err := domain.NewGuard(o.guard)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "pc-admin.db"), o.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := &env{t: t, st: st, rem: newRemote(), share: newShare(), logs: &syncBuf{}, reg: metrics.New(), now: o.now, guard: guard}
	upd := config.OneCUpdate{Concurrency: 2, StageTimeout: 15 * time.Minute, InstallTimeout: 30 * time.Second,
		StagingDir: `C:\ProgramData\bitrix-auto\onec`, ManifestMaxFiles: 50, ManifestMaxBytes: 1 << 20, StaleDays: 7}
	if o.update != nil {
		o.update(&upd)
	}
	e.svc = e.newService(upd)
	return e
}

func (e *env) newService(upd config.OneCUpdate) *onecupdate.Service {
	e.t.Helper()
	svc, err := onecupdate.New(onecupdate.Options{Store: e.st, Remote: e.rem, Share: e.share, Guard: e.guard, Update: upd, Metrics: e.reg,
		Logger: slog.New(slog.NewJSONHandler(e.logs, nil)), Now: e.now, TickEvery: 5 * time.Millisecond, PollEvery: 5 * time.Millisecond})
	if err != nil {
		e.t.Fatal(err)
	}
	return svc
}

func (e *env) addMachine(id string, online *bool, readOnly bool) domain.Machine {
	e.t.Helper()
	m := domain.Machine{ID: id, Name: "pc-" + id[len(id)-1:], IP: "11.100.22." + id[len(id)-1:], ReadOnly: readOnly, Online: online,
		CreatedAt: t0, UpdatedAt: t0}
	rec := domain.AuditRecord{Actor: "admin.test", Caller: "panel", Action: domain.ActionMachineCreate, Result: domain.ResultOK, RequestID: "r"}
	if err := e.st.CreateMachine(context.Background(), m, rec); err != nil {
		e.t.Fatal(err)
	}
	if online != nil {
		st := domain.MachineStatus{MachineID: id, CollectedAt: t0, Online: *online}
		if !*online {
			st.ErrorCode = "unreachable"
		}
		if err := e.st.SaveStatus(context.Background(), st); err != nil {
			e.t.Fatal(err)
		}
	}
	got, err := e.st.GetMachine(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

// setOS записывает снимок состояния машины с названием ОС (online — машина в сети).
func (e *env) setOS(machineID, osName string) {
	e.t.Helper()
	sys := &domain.SystemStatus{}
	sys.OS.Name = osName
	if err := e.st.SaveStatus(context.Background(), domain.MachineStatus{MachineID: machineID, CollectedAt: t0, Online: true, System: sys}); err != nil {
		e.t.Fatal(err)
	}
}

// setNoOneC записывает свежий успешный список ПО без платформы 1С (статус none).
func (e *env) setNoOneC(machineID string) {
	e.t.Helper()
	items := []domain.SoftwareItem{{Name: "7-Zip", Version: "23.1", Publisher: "x", Arch: 64}}
	if err := e.st.ReplaceSoftware(context.Background(), machineID, e.now().UTC(), domain.SoftwareInventory{Items: items}); err != nil {
		e.t.Fatal(err)
	}
}

// setReference записывает эталон: каталог версии на обменке.
func (e *env) setReference(kind string) {
	e.t.Helper()
	v, _ := domain.ParseOneCVersion(version)
	res := domain.OneCCheckResult{Version: v, SourceRelPath: version, SourceKind: kind, MTime: e.share.mtime}
	_, err := e.st.SaveOneCCheck(context.Background(), res, t0, "", domain.AuditRecord{Actor: domain.ActorSystem,
		Action: domain.ActionOneCReference, Result: domain.ResultOK})
	if err != nil {
		e.t.Fatal(err)
	}
}

// readyManifest записывает готовый манифест напрямую (не читая обменку).
func (e *env) readyManifest() []domain.ManifestFile {
	e.t.Helper()
	files := []domain.ManifestFile{
		{RelPath: "1049.mst", Size: 9, SHA256: sum("mst-bytes")},
		{RelPath: "1CEnterprise 8 (x86-64).msi", Size: 9, SHA256: sum("msi-bytes")},
		{RelPath: "Data1.cab", Size: 19, SHA256: sum("cab-bytes-cab-bytes")},
	}
	mt := e.share.mtime
	if err := e.st.BeginManifest(context.Background(), version, &mt); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.SaveManifestReady(context.Background(), version, files, t0); err != nil {
		e.t.Fatal(err)
	}
	return files
}

// ready — эталон и манифест готовы.
func (e *env) ready() { e.setReference(domain.OneCSourceDir); e.readyManifest() }

func (e *env) setSoftware(machineID, installed string) {
	e.t.Helper()
	items := []domain.SoftwareItem{{Name: "1С:Предприятие 8.3 (" + installed + ")", Version: installed, Publisher: "1С", Arch: 64}}
	if err := e.st.ReplaceSoftware(context.Background(), machineID, e.now().UTC(), domain.SoftwareInventory{Items: items}); err != nil {
		e.t.Fatal(err)
	}
}

func who() remote.Who { return remote.Who{Actor: "admin.test", Caller: "panel", RequestID: "req-1"} }

// run запускает цикл сервиса и возвращает остановку.
func (e *env) run() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.svc.Run(ctx) }()
	return func() { cancel(); <-done }
}

// waitFinal ждёт окончательного состояния задачи.
func (e *env) waitFinal(id string) domain.Job {
	e.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		j, err := e.st.GetJob(context.Background(), id)
		if err != nil {
			e.t.Fatal(err)
		}
		if j.State.Final() {
			return j
		}
		time.Sleep(5 * time.Millisecond)
	}
	j, _ := e.st.GetJob(context.Background(), id)
	e.t.Fatalf("задача не завершилась: %+v, вызовы %v", j, e.rem.callList())
	return domain.Job{}
}

// request ставит задачу в очередь (проверки готовности проходят в самом запросе).
func (e *env) request(m domain.Machine, stageOnly bool) onecupdate.Accepted {
	e.t.Helper()
	acc, err := e.svc.Request(context.Background(), who(), m, stageOnly)
	if err != nil {
		e.t.Fatalf("запрос обновления: %v", err)
	}
	return acc
}

func (e *env) audit(action string) []store.AuditEntry {
	e.t.Helper()
	items, err := e.st.ListAudit(context.Background(), store.AuditFilter{Limit: 200})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []store.AuditEntry
	for _, it := range items {
		if it.Action == action {
			out = append(out, it)
		}
	}
	return out
}

func boolp(b bool) *bool { return &b }

// assertNoSecret проверяет, что пароль обменки не попал в журнал и аудит.
func (e *env) assertNoSecret() {
	e.t.Helper()
	if strings.Contains(e.logs.String(), testPass) || strings.Contains(e.logs.String(), testUser) {
		e.t.Error("учётные данные обменки попали в журнал")
	}
	items, _ := e.st.ListAudit(context.Background(), store.AuditFilter{Limit: 500})
	for _, it := range items {
		if strings.Contains(it.Detail, testPass) || strings.Contains(it.Detail, testUser) {
			e.t.Errorf("учётные данные обменки попали в аудит: %s", it.Action)
		}
	}
}
