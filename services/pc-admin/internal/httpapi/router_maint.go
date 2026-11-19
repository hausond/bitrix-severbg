package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/routers"
)

// Обслуживание роутеров (шаг 10.22): бэкапы, перезагрузка, обновление RouterOS и прошивки. Порядок и защиты — в
// routers.Service (maint.go, maint_run.go). Здесь — разбор запроса, идемпотентность, перевод итога и ошибок в ответы.
// Роли панели (admin — всё; pc_admin — проверка обновлений и создание бэкапа) проверяет панель.

// RouterMaintainer — обслуживание роутеров (реализация — routers.Service).
type RouterMaintainer interface {
	SetMaintenanceAccess(ctx context.Context, who routers.Who, id string, enable bool, confirm string, dryRun bool) (routers.WriteOutcome, error)
	CreateBackup(ctx context.Context, who routers.Who, id, reason string, dryRun bool) (routers.BackupOutcome, error)
	CheckUpdates(ctx context.Context, who routers.Who, id string) (routers.UpdateOutcome, error)
	ApproveVersion(ctx context.Context, who routers.Who, major int, version string) (domain.ApprovedVersion, error)
	UpdatesStatus(ctx context.Context) (routers.FleetUpdates, error)
	MaintenanceStatus(ctx context.Context, id string) (routers.MaintStatus, error)
	StartMaintenance(ctx context.Context, who routers.Who, id string, req routers.MaintRequest) (routers.MaintOutcome, error)
}

// disabledRouterMaint — обслуживание не подключено: всё отвечает 501.
type disabledRouterMaint struct{}

func (disabledRouterMaint) SetMaintenanceAccess(context.Context, routers.Who, string, bool, string, bool) (routers.WriteOutcome, error) {
	return routers.WriteOutcome{}, routers.ErrMaintDisabled
}

func (disabledRouterMaint) CreateBackup(context.Context, routers.Who, string, string, bool) (routers.BackupOutcome, error) {
	return routers.BackupOutcome{}, routers.ErrMaintDisabled
}

func (disabledRouterMaint) CheckUpdates(context.Context, routers.Who, string) (routers.UpdateOutcome, error) {
	return routers.UpdateOutcome{}, routers.ErrMaintDisabled
}

func (disabledRouterMaint) ApproveVersion(context.Context, routers.Who, int, string) (domain.ApprovedVersion, error) {
	return domain.ApprovedVersion{}, routers.ErrMaintDisabled
}

func (disabledRouterMaint) UpdatesStatus(context.Context) (routers.FleetUpdates, error) {
	return routers.FleetUpdates{}, routers.ErrMaintDisabled
}

func (disabledRouterMaint) MaintenanceStatus(context.Context, string) (routers.MaintStatus, error) {
	return routers.MaintStatus{}, routers.ErrMaintDisabled
}

func (disabledRouterMaint) StartMaintenance(context.Context, routers.Who, string, routers.MaintRequest) (routers.MaintOutcome, error) {
	return routers.MaintOutcome{}, routers.ErrMaintDisabled
}

// routerMaintTimeout — срок одного запроса обслуживания вместе с очередью: сеанс запуска (снимок, бэкап, скачивание файла).
const routerMaintTimeout = 8 * time.Minute

func toMaintOp(op *domain.MaintenanceOp) *gen.RouterMaintenanceOp {
	if op == nil {
		return nil
	}
	out := &gen.RouterMaintenanceOp{Id: op.ID, Kind: gen.RouterMaintenanceOpKind(op.Kind), State: gen.RouterMaintenanceOpState(op.State),
		StartedAt: op.StartedAt.UTC(), VersionBefore: optString(op.VersionBefore), VersionAfter: optString(op.VersionAfter),
		TargetVersion: optString(op.TargetVersion), Code: optString(op.Code)}
	if op.FinishedAt != nil {
		f := op.FinishedAt.UTC()
		out.FinishedAt = &f
	}
	if op.DowntimeSeconds != nil {
		d := int(*op.DowntimeSeconds)
		out.DowntimeSeconds = &d
	}
	return out
}

func toBackup(b domain.RouterBackup) gen.RouterBackup {
	return gen.RouterBackup{Id: b.ID, TakenAt: b.TakenAt.UTC(), Reason: gen.RouterBackupReason(b.Reason), Size: b.Size, Sha256: b.SHA256}
}

func toUpdateInfo(u *domain.UpdateInfo) *gen.RouterUpdateInfo {
	if u == nil {
		return nil
	}
	t := u.CheckedAt.UTC()
	return &gen.RouterUpdateInfo{CheckedAt: &t, Channel: optString(u.Channel), InstalledVersion: optString(u.Installed),
		LatestVersion: optString(u.Latest), StatusText: optString(u.StatusText), ErrorCode: optString(u.ErrorCode),
		FirmwareCurrent: optString(u.FirmwareCurrent), FirmwareUpgrade: optString(u.FirmwareUpgrade),
		Architecture: optString(u.Architecture), FreeSpace: u.FreeSpace}
}

func toApproved(v domain.ApprovedVersion) gen.ApprovedVersion {
	return gen.ApprovedVersion{Major: v.Major, Version: v.Version, ApprovedAt: v.ApprovedAt.UTC(), ApprovedBy: v.ApprovedBy}
}

// runRouterMaint — действие обслуживания под ключом идемпотентности; status — код успешного ответа.
func (s *Server) runRouterMaint(ctx context.Context, m mutation, status int, call func(ctx context.Context, who routers.Who) (any, error)) (jsonResponse, error) {
	m.timeout = routerMaintTimeout
	return s.idempotent(ctx, m, func(ctx context.Context, a domain.AuditRecord) (jsonResponse, error) {
		body, err := call(ctx, routerWho(a))
		if err != nil {
			return jsonResponse{}, routerWriteErr(err)
		}
		return newJSON(status, body)
	})
}

func (s *Server) maintMutation(op domain.Operation, key, target, action, actor string, body any) mutation {
	return mutation{op: op, key: key, target: target, body: body,
		audit: domain.AuditRecord{Actor: actor, Action: action, MachineID: target, Result: domain.ResultOK}}
}

// SetRouterMaintenanceAccess — включить или выключить права обслуживания у pcadmin.
func (s *Server) SetRouterMaintenanceAccess(ctx context.Context, req gen.SetRouterMaintenanceAccessRequestObject) (gen.SetRouterMaintenanceAccessResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	if req.Body.Confirm != routers.MaintAccessConfirm {
		return nil, &domain.FieldError{Field: "confirm", Reason: "ожидается слово подтверждения " + routers.MaintAccessConfirm}
	}
	id, dry := routerID(req.RouterId), boolOr(req.Body.DryRun)
	body := struct {
		Enable  bool `json:"enable"`
		Confirm string
		DryRun  bool `json:"dry_run"`
	}{req.Body.Enable, req.Body.Confirm, dry}
	m := s.maintMutation(domain.OpRouterMaintAccess, req.Params.IdempotencyKey, id, domain.ActionRouterMaintAccess, req.Params.XActor, body)
	return s.runRouterMaint(ctx, m, http.StatusOK, func(ctx context.Context, who routers.Who) (any, error) {
		out, err := s.o.RouterMaint.SetMaintenanceAccess(ctx, who, id, req.Body.Enable, req.Body.Confirm, dry)
		if err != nil {
			return nil, err
		}
		return toWriteResult(out), nil
	})
}

// ListRouterBackups — бэкапы роутера без содержимого.
func (s *Server) ListRouterBackups(ctx context.Context, req gen.ListRouterBackupsRequestObject) (gen.ListRouterBackupsResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	list, err := s.o.Store.ListBackups(ctx, routerID(req.RouterId))
	if err != nil {
		return nil, routerErr(err)
	}
	out := gen.RouterBackupList{Items: make([]gen.RouterBackup, 0, len(list))}
	for _, b := range list {
		out.Items = append(out.Items, toBackup(b))
	}
	return newJSON(http.StatusOK, out)
}

// CreateRouterBackup — создать бинарный бэкап роутера.
func (s *Server) CreateRouterBackup(ctx context.Context, req gen.CreateRouterBackupRequestObject) (gen.CreateRouterBackupResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id, dry := routerID(req.RouterId), boolOr(req.Params.DryRun)
	m := s.maintMutation(domain.OpRouterBackupCreate, req.Params.IdempotencyKey, id, domain.ActionRouterBackupCreate, req.Params.XActor,
		struct {
			DryRun bool `json:"dry_run"`
		}{dry})
	return s.runRouterMaint(ctx, m, http.StatusOK, func(ctx context.Context, who routers.Who) (any, error) {
		out, err := s.o.RouterMaint.CreateBackup(ctx, who, id, domain.BackupManual, dry)
		if err != nil {
			return nil, err
		}
		res := gen.RouterBackupResult{Status: out.Status}
		if out.Backup != nil {
			b := toBackup(*out.Backup)
			res.Backup = &b
		}
		return res, nil
	})
}

// DeleteRouterBackup — удалить бэкап из истории сервиса.
func (s *Server) DeleteRouterBackup(ctx context.Context, req gen.DeleteRouterBackupRequestObject) (gen.DeleteRouterBackupResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	rec := domain.AuditRecord{Actor: req.Params.XActor, Caller: callerName(ctx), RequestID: reqid.FromContext(ctx),
		Action: domain.ActionRouterBackupDelete, MachineID: id, Result: domain.ResultOK, Detail: "backup=" + strconv.FormatInt(req.BackupId, 10)}
	if err := s.o.Store.DeleteBackup(ctx, id, req.BackupId, s.o.Now(), rec); err != nil {
		return nil, routerErr(err)
	}
	return jsonResponse{status: http.StatusNoContent}, nil
}

// binaryResponse — ответ application/octet-stream вложением (скачивание бэкапа).
type binaryResponse struct {
	name string
	body []byte
}

// VisitDownloadRouterBackupResponse пишет вложение.
func (b binaryResponse) VisitDownloadRouterBackupResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+b.name+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(b.body)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(b.body)
	return err
}

// DownloadRouterBackup отдаёт бэкап вложением; скачивание — отдельное действие с аудитом (без записи в аудит файл не отдаётся).
func (s *Server) DownloadRouterBackup(ctx context.Context, req gen.DownloadRouterBackupRequestObject) (gen.DownloadRouterBackupResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	b, err := s.o.Store.GetBackup(ctx, id, req.BackupId)
	if err != nil {
		return nil, routerErr(err)
	}
	rec := domain.AuditRecord{Actor: req.Params.XActor, Caller: callerName(ctx), RequestID: reqid.FromContext(ctx),
		Action: domain.ActionRouterBackupDownload, MachineID: id, Result: domain.ResultOK, Detail: "backup=" + strconv.FormatInt(b.ID, 10)}
	if err := s.o.Store.AppendAudit(ctx, rec, s.o.Now()); err != nil {
		return nil, err
	}
	return binaryResponse{name: domain.BackupDownloadName(b), body: b.Content}, nil
}

// GetRouterMaintenance — состояние обслуживания роутера.
func (s *Server) GetRouterMaintenance(ctx context.Context, req gen.GetRouterMaintenanceRequestObject) (gen.GetRouterMaintenanceResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	st, err := s.o.RouterMaint.MaintenanceStatus(ctx, id)
	if err != nil {
		return nil, routerErr(err)
	}
	rw, ru := int(st.Config.RebootWait/time.Second), int(st.Config.UpdateWait/time.Second)
	out := gen.RouterMaintenanceStatus{WriteMode: gen.RouterMaintenanceStatusWriteMode(st.WriteMode), MaintenanceEnabled: st.MaintenanceEnabled,
		FleetBusy: st.FleetBusy, AttentionOpen: st.AttentionOpen, Operation: toMaintOp(st.Operation), Update: toUpdateInfo(st.Update),
		WaitRebootSeconds: &rw, WaitUpdateSeconds: &ru}
	if st.CooldownUntil != nil {
		t := st.CooldownUntil.UTC()
		out.RebootCooldownUntil = &t
	}
	if backups, err := s.o.Store.ListBackups(ctx, id); err == nil && len(backups) > 0 {
		t := backups[0].TakenAt.UTC()
		out.LastBackupAt = &t
	}
	return newJSON(http.StatusOK, out)
}

// CheckRouterUpdates — проверка обновлений RouterOS на роутере.
func (s *Server) CheckRouterUpdates(ctx context.Context, req gen.CheckRouterUpdatesRequestObject) (gen.CheckRouterUpdatesResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	id := routerID(req.RouterId)
	m := s.maintMutation(domain.OpRouterUpdateCheck, req.Params.IdempotencyKey, id, domain.ActionRouterUpdateCheck, req.Params.XActor, struct{}{})
	return s.runRouterMaint(ctx, m, http.StatusOK, func(ctx context.Context, who routers.Who) (any, error) {
		out, err := s.o.RouterMaint.CheckUpdates(ctx, who, id)
		if err != nil {
			return nil, err
		}
		return gen.RouterUpdateCheckResult{Update: *toUpdateInfo(&out.Info), State: gen.RouterUpdateCheckResultState(out.State)}, nil
	})
}

// GetRoutersUpdatesStatus — сводка парка по версиям RouterOS.
func (s *Server) GetRoutersUpdatesStatus(ctx context.Context, req gen.GetRoutersUpdatesStatusRequestObject) (gen.GetRoutersUpdatesStatusResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	fl, err := s.o.RouterMaint.UpdatesStatus(ctx)
	if err != nil {
		return nil, routerErr(err)
	}
	out := gen.RoutersUpdatesStatus{Items: make([]gen.RouterUpdateRow, 0, len(fl.Rows)), Approved: make([]gen.ApprovedVersion, 0, len(fl.Approved)),
		Counts: fl.Counts, FleetBusy: &fl.Busy}
	wm := gen.RoutersUpdatesStatusWriteMode(fl.WriteMode)
	out.WriteMode = &wm
	for _, a := range fl.Approved {
		out.Approved = append(out.Approved, toApproved(a))
	}
	for _, r := range fl.Rows {
		out.Items = append(out.Items, toUpdateRow(r))
	}
	return newJSON(http.StatusOK, out)
}

func toUpdateRow(r domain.UpdateRow) gen.RouterUpdateRow {
	var id openapi_types.UUID
	_ = id.UnmarshalText([]byte(r.RouterID))
	m, maint := r.Major, r.Maintenance
	row := gen.RouterUpdateRow{RouterId: id, Name: r.Name, RosVersion: optString(r.ROSVersion), Major: &m,
		State: gen.RouterUpdateRowState(r.State), MaintenanceEnabled: &maint, Operation: toMaintOp(r.Op)}
	if r.LastBackup != nil {
		t := r.LastBackup.UTC()
		row.LastBackupAt = &t
	}
	if u := r.Update; u != nil {
		t := u.CheckedAt.UTC()
		out := u.FirmwareOutdated()
		row.CheckedAt, row.Channel, row.LatestVersion = &t, optString(u.Channel), optString(u.Latest)
		row.FirmwareCurrent, row.FirmwareUpgrade, row.FirmwareOutdated = optString(u.FirmwareCurrent), optString(u.FirmwareUpgrade), &out
	}
	return row
}

// SetRouterApprovedVersion — утвердить разрешённую версию линейки.
func (s *Server) SetRouterApprovedVersion(ctx context.Context, req gen.SetRouterApprovedVersionRequestObject) (gen.SetRouterApprovedVersionResponseObject, error) {
	if err := domain.CheckActor(req.Params.XActor); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	version, err := domain.CheckApprovedVersion(req.Major, req.Body.Version)
	if err != nil {
		return nil, err
	}
	target := "major-" + strconv.Itoa(req.Major)
	m := s.maintMutation(domain.OpRouterUpdateApprov, req.Params.IdempotencyKey, target, domain.ActionRouterUpdateApprove, req.Params.XActor,
		struct {
			Version string `json:"version"`
		}{version})
	m.audit.MachineID = ""
	return s.runRouterMaint(ctx, m, http.StatusOK, func(ctx context.Context, who routers.Who) (any, error) {
		v, err := s.o.RouterMaint.ApproveVersion(ctx, who, req.Major, version)
		if err != nil {
			return nil, err
		}
		return toApproved(v), nil
	})
}

// maintStart — общий разбор запроса перезагрузки, обновления и прошивки.
func (s *Server) maintStart(ctx context.Context, kind string, op domain.Operation, action string, rid gen.RouterID, key, actor string,
	dry *gen.DryRun, body *gen.RouterMaintenanceRequest) (jsonResponse, error) {
	if err := domain.CheckActor(actor); err != nil {
		return jsonResponse{}, err
	}
	if body == nil {
		return jsonResponse{}, &domain.FieldError{Field: "body", Reason: "нет тела запроса"}
	}
	id, dryRun := routerID(rid), dry != nil && bool(*dry)
	mreq := routers.MaintRequest{Kind: kind, Confirm: body.Confirm, Fallback: body.FallbackAccess, DryRun: dryRun}
	fp := struct {
		Kind     string `json:"kind"`
		Confirm  string `json:"confirm"`
		Fallback bool   `json:"fallback_access"`
		DryRun   bool   `json:"dry_run"`
	}{kind, body.Confirm, body.FallbackAccess, dryRun}
	m := s.maintMutation(op, key, id, action, actor, fp)
	return s.runRouterMaint(ctx, m, http.StatusAccepted, func(ctx context.Context, who routers.Who) (any, error) {
		out, err := s.o.RouterMaint.StartMaintenance(ctx, who, id, mreq)
		if err != nil {
			return nil, err
		}
		return toMaintAccepted(out), nil
	})
}

func toMaintAccepted(o routers.MaintOutcome) gen.RouterMaintenanceAccepted {
	pv := o.Preview
	up := int(pv.Uptime)
	wait := int(pv.Wait / time.Second)
	prev := gen.RouterMaintenancePreview{Kind: pv.Kind, Version: pv.Version, TargetVersion: optString(pv.TargetVersion), WaitSeconds: wait,
		EstimatedDowntime: optString(pv.Estimated), WillBackup: &pv.WillBackup, NoRollback: &pv.NoRollback}
	if pv.HasUptime {
		prev.UptimeSeconds = &up
	}
	return gen.RouterMaintenanceAccepted{Status: o.Status, Operation: toMaintOp(o.Op), Preview: &prev}
}

// RebootRouter — перезагрузка роутера.
func (s *Server) RebootRouter(ctx context.Context, req gen.RebootRouterRequestObject) (gen.RebootRouterResponseObject, error) {
	return s.maintStart(ctx, domain.MaintReboot, domain.OpRouterReboot, domain.ActionRouterReboot, req.RouterId,
		req.Params.IdempotencyKey, req.Params.XActor, req.Params.DryRun, req.Body)
}

// InstallRouterUpdate — обновление RouterOS до разрешённой версии.
func (s *Server) InstallRouterUpdate(ctx context.Context, req gen.InstallRouterUpdateRequestObject) (gen.InstallRouterUpdateResponseObject, error) {
	return s.maintStart(ctx, domain.MaintUpdate, domain.OpRouterUpdateInst, domain.ActionRouterUpdateInstall, req.RouterId,
		req.Params.IdempotencyKey, req.Params.XActor, req.Params.DryRun, req.Body)
}

// UpgradeRouterFirmware — обновление прошивки RouterBOARD с перезагрузкой.
func (s *Server) UpgradeRouterFirmware(ctx context.Context, req gen.UpgradeRouterFirmwareRequestObject) (gen.UpgradeRouterFirmwareResponseObject, error) {
	return s.maintStart(ctx, domain.MaintFirmware, domain.OpRouterFirmware, domain.ActionRouterFirmware, req.RouterId,
		req.Params.IdempotencyKey, req.Params.XActor, req.Params.DryRun, req.Body)
}
