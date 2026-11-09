package httpapi

import (
	"time"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/store"
)

// Перевод типов домена в модели контракта. Необязательные поля без значения
// остаются nil и уходят в JSON как null.

func toMachine(m domain.Machine) gen.Machine {
	out := gen.Machine{
		Id: m.ID, Name: m.Name, Ip: m.IP, Group: m.Group, Assignee: m.Assignee, ReadOnly: m.ReadOnly,
		Online: m.Online, SshKeyInstalled: m.SSHKeyInstalled, SshHostKeyPinned: m.SSHHostKeySHA256 != "",
		// Пароль машины — секрет: наружу только признак, что он задан.
		SshPasswordSet: m.SSHPassword != "",
		LastErrorCode:  m.LastErrorCode, PollPausedReason: m.PollPausedReason,
		CreatedAt: m.CreatedAt.UTC(), UpdatedAt: m.UpdatedAt.UTC(),
		StatusAttemptedAt: formatOptTime(m.StatusAttemptedAt),
	}
	if m.LastSeenAt != nil {
		seen := m.LastSeenAt.UTC().Format(time.RFC3339)
		out.LastSeenAt, out.LastOnlineAt = &seen, &seen
	}
	return out
}

func toAuditEntry(e store.AuditEntry) gen.AuditEntry {
	out := gen.AuditEntry{
		Id: e.ID, At: e.At.UTC(), Actor: e.Actor, Caller: e.Caller, Action: e.Action,
		Result: gen.AuditEntryResult(e.Result), RequestId: e.RequestID,
	}
	if e.MachineID != "" {
		id := e.MachineID
		out.MachineId = &id
	}
	if e.Detail != "" {
		detail := e.Detail
		out.Detail = &detail
	}
	return out
}
