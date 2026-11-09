package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/remote"
)

// errKeyNotFound — служебный ключ сервиса не настроен (404 ssh_key_not_found).
var errKeyNotFound = errors.New("служебный ключ сервиса не настроен")

// who собирает сведения о действии для аудита: администратор из X-Actor и вызывающий сервис.
func who(ctx context.Context, actor string) remote.Who {
	caller, _ := bearer.CallerFromContext(ctx)
	return remote.Who{Actor: actor, Caller: caller, RequestID: reqid.FromContext(ctx)}
}

// whoFrom собирает сведения о действии из шаблона записи аудита, который передаёт idempotent.
func whoFrom(a domain.AuditRecord) remote.Who {
	return remote.Who{Actor: a.Actor, Caller: a.Caller, RequestID: a.RequestID}
}

// GetInfo — настройки сервиса без секретов.
func (s *Server) GetInfo(ctx context.Context, _ gen.GetInfoRequestObject) (gen.GetInfoResponseObject, error) {
	i := s.o.Info
	polling, err := s.pollingInfo(ctx)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, gen.Info{
		WriteMode: gen.InfoWriteMode(i.WriteMode), DeployRole: gen.InfoDeployRole(i.DeployRole),
		SshUser: i.SSHUser, KeyConfigured: i.PublicKey != "", AutoInstallKey: i.AutoInstallKey, Polling: polling,
	})
}

// pollingInfo собирает объект polling: настройки из окружения, рабочий выключатель и число машин в паузе из базы,
// время последнего тика — у планировщика.
func (s *Server) pollingInfo(ctx context.Context) (gen.PollingInfo, error) {
	p := s.o.Info.Polling
	runtime, err := s.o.Store.PollRuntimeEnabled(ctx)
	if err != nil {
		return gen.PollingInfo{}, err
	}
	paused, err := s.o.Store.CountPausedMachines(ctx)
	if err != nil {
		return gen.PollingInfo{}, err
	}
	out := gen.PollingInfo{
		Enabled: p.Enabled, RuntimeEnabled: runtime, PausedMachines: paused, Concurrency: p.Concurrency,
		StatusIntervalSeconds: seconds(p.StatusInterval), PortsIntervalSeconds: seconds(p.PortsInterval),
		SoftwareIntervalSeconds: seconds(p.SoftwareInterval), FirewallIntervalSeconds: seconds(p.FirewallInterval),
		BackoffMaxSeconds: seconds(p.BackoffMax),
	}
	if s.o.LastTick != nil {
		if t, ok := s.o.LastTick(); ok {
			out.LastTickAt = formatOptTime(&t)
		}
	}
	return out, nil
}

func seconds(d time.Duration) int { return int(d / time.Second) }

// GetPolling — настройки и состояние автоопроса.
func (s *Server) GetPolling(ctx context.Context, _ gen.GetPollingRequestObject) (gen.GetPollingResponseObject, error) {
	out, err := s.pollingInfo(ctx)
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusOK, out)
}

// SetPolling — рабочий выключатель автоопроса. Это настройка сервиса, режимом записи не ограничена.
func (s *Server) SetPolling(ctx context.Context, req gen.SetPollingRequestObject) (gen.SetPollingResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	if req.Body.Enabled == nil {
		return nil, &domain.FieldError{Field: "enabled", Reason: "обязательное поле"}
	}
	enabled := *req.Body.Enabled
	m := mutation{op: domain.OpSetPolling, key: req.Params.IdempotencyKey, target: "poll", body: req.Body,
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionPollToggle, Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		if !s.o.Info.Polling.Enabled {
			return jsonResponse{}, &conflictError{detail: "автоопрос выключен настройкой сервиса (PC_ADMIN_POLL_ENABLED): рабочим выключателем его не включить"}
		}
		a.Detail = "автоопрос поставлен на паузу"
		if enabled {
			a.Detail = "автоопрос возобновлён"
		}
		if _, err := s.o.Store.SetPollRuntime(ctx, enabled, s.o.Now(), a); err != nil {
			return jsonResponse{}, err
		}
		out, err := s.pollingInfo(ctx)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, out)
	})
}

// GetSSHPublicKey — публичный ключ сервиса.
func (s *Server) GetSSHPublicKey(_ context.Context, _ gen.GetSSHPublicKeyRequestObject) (gen.GetSSHPublicKeyResponseObject, error) {
	if s.o.Info.PublicKey == "" {
		return nil, errKeyNotFound
	}
	return newJSON(http.StatusOK, gen.SSHPublicKey{PublicKey: s.o.Info.PublicKey, FingerprintSha256: s.o.Info.KeyFingerprint})
}

// GetMachineStatus — последний снимок состояния из базы; по SSH не ходит.
func (s *Server) GetMachineStatus(ctx context.Context, req gen.GetMachineStatusRequestObject) (gen.GetMachineStatusResponseObject, error) {
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	return s.statusResponse(ctx, req.MachineId)
}

// statusResponse собирает ответ из машины (last_seen_at) и последнего снимка.
func (s *Server) statusResponse(ctx context.Context, machineID string) (jsonResponse, error) {
	m, err := s.o.Store.GetMachine(ctx, machineID)
	if err != nil {
		return jsonResponse{}, err
	}
	st, ok, err := s.o.Store.GetStatus(ctx, machineID)
	if err != nil {
		return jsonResponse{}, err
	}
	out, err := toMachineStatus(m, st, ok)
	if err != nil {
		return jsonResponse{}, err
	}
	return newJSON(http.StatusOK, out)
}

// RefreshMachineStatus опрашивает одну машину по SSH и обновляет снимок.
func (s *Server) RefreshMachineStatus(ctx context.Context, req gen.RefreshMachineStatusRequestObject) (gen.RefreshMachineStatusResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	m, err := s.o.Store.GetMachine(ctx, req.MachineId)
	if err != nil {
		return nil, err
	}
	// Опрос доводится до конца, даже если вызывающий отключился: сроки задают таймауты SSH-клиента.
	if _, err := s.o.Remote.Refresh(context.WithoutCancel(ctx), who(ctx, req.Params.XActor), m); err != nil {
		return nil, err
	}
	return s.statusResponse(ctx, m.ID)
}

// RefreshAllMachines запускает опрос всех машин в фоне.
func (s *Server) RefreshAllMachines(ctx context.Context, req gen.RefreshAllMachinesRequestObject) (gen.RefreshAllMachinesResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	n, err := s.o.Remote.RefreshAll(who(ctx, req.Params.XActor))
	if err != nil {
		return nil, err
	}
	return newJSON(http.StatusAccepted, gen.RefreshStarted{Machines: n})
}

// InstallMachineKey кладёт публичный ключ сервиса на машину (команда записи).
func (s *Server) InstallMachineKey(ctx context.Context, req gen.InstallMachineKeyRequestObject) (gen.InstallMachineKeyResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	m := mutation{op: domain.OpInstallKey, key: req.Params.IdempotencyKey, target: req.MachineId, body: struct{}{},
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionInstallKey, MachineID: req.MachineId,
			Result: domain.ResultOK}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		machine, err := s.o.Store.GetMachine(ctx, req.MachineId)
		if err != nil {
			return jsonResponse{}, err
		}
		updated, err := s.o.Remote.InstallKey(ctx, remote.Who{Actor: a.Actor, Caller: a.Caller, RequestID: a.RequestID}, machine)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, toMachine(updated))
	})
}

// ForgetMachineHostKey сбрасывает запомненный отпечаток хоста. К машине не подключается.
func (s *Server) ForgetMachineHostKey(ctx context.Context, req gen.ForgetMachineHostKeyRequestObject) (gen.ForgetMachineHostKeyResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if !domain.ValidMachineID(req.MachineId) {
		return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
	}
	m := mutation{op: domain.OpForgetHostKey, key: req.Params.IdempotencyKey, target: req.MachineId, body: struct{}{},
		audit: domain.AuditRecord{Actor: req.Params.XActor, Action: domain.ActionForgetHostKey, MachineID: req.MachineId,
			Result: domain.ResultOK, Detail: "отпечаток хоста сброшен"}}
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		if err := s.o.Store.ClearHostKey(ctx, req.MachineId, s.o.Now(), a); err != nil {
			return jsonResponse{}, err
		}
		updated, err := s.o.Store.GetMachine(ctx, req.MachineId)
		if err != nil {
			return jsonResponse{}, err
		}
		return newJSON(http.StatusOK, toMachine(updated))
	})
}

// toMachineStatus собирает ответ о состоянии. ok == false — машину не опрашивали:
// online, collected_at и system пусты.
func toMachineStatus(m domain.Machine, st domain.MachineStatus, ok bool) (gen.MachineStatus, error) {
	out := gen.MachineStatus{MachineId: m.ID}
	if m.LastSeenAt != nil {
		seen := m.LastSeenAt.UTC().Format(time.RFC3339)
		out.LastSeenAt = &seen
	}
	if !ok {
		return out, nil
	}
	online := st.Online
	collected := st.CollectedAt.UTC().Format(time.RFC3339)
	out.Online, out.CollectedAt = &online, &collected
	if st.ErrorCode != "" {
		code := st.ErrorCode
		out.ErrorCode = &code
	}
	if st.System != nil {
		// Формат JSON домена совпадает со схемой SystemInfo контракта.
		raw, err := json.Marshal(st.System)
		if err != nil {
			return gen.MachineStatus{}, err
		}
		var sys gen.SystemInfo
		if err := json.Unmarshal(raw, &sys); err != nil {
			return gen.MachineStatus{}, err
		}
		out.System = &sys
	}
	return out, nil
}
