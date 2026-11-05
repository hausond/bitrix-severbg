package httpapi

import (
	"context"
	"net/http"
	"strconv"

	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
	"bitrix-auto/services/pc-admin/internal/store"
)

// ListAudit — страница журнала аудита от новых записей к старым.
func (s *Server) ListAudit(ctx context.Context, req gen.ListAuditRequestObject) (gen.ListAuditResponseObject, error) {
	limit, err := domain.PageLimit(req.Params.Limit)
	if err != nil {
		return nil, err
	}
	before, err := domain.AuditCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	f := store.AuditFilter{BeforeID: before, Limit: limit + 1}
	if id := req.Params.MachineId; id != nil {
		if !domain.ValidMachineID(*id) {
			return nil, &domain.FieldError{Field: "machine_id", Reason: "ожидается UUID"}
		}
		f.MachineID = *id
	}
	if a := req.Params.Actor; a != nil {
		if *a == "" {
			return nil, &domain.FieldError{Field: "actor", Reason: "ожидается непустая строка"}
		}
		f.Actor = *a
	}
	items, err := s.o.Store.ListAudit(ctx, f)
	if err != nil {
		return nil, err
	}
	out := gen.AuditList{Items: make([]gen.AuditEntry, 0, len(items))}
	if len(items) > limit {
		items = items[:limit]
		next := strconv.FormatInt(items[limit-1].ID, 10)
		out.NextCursor = &next
	}
	for _, e := range items {
		out.Items = append(out.Items, toAuditEntry(e))
	}
	return newJSON(http.StatusOK, out)
}
