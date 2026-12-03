package httpapi

import (
	"context"
	"strings"

	"bitrix-auto/services/max-gateway/internal/domain"
	"bitrix-auto/services/max-gateway/internal/httpapi/gen"
	"bitrix-auto/services/max-gateway/internal/store"
)

// ListRegistry — записи реестра камер (что мониторится и что предлагает автопоиск).
func (s *Server) ListRegistry(ctx context.Context, _ gen.ListRegistryRequestObject) (gen.ListRegistryResponseObject, error) {
	entries, err := s.o.Store.RegistryEntries(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]gen.RegistryEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, toRegistryEntry(e, s.stateOf(ctx, e.ID)))
	}
	return ok(gen.RegistryList{Entries: out})
}

// CreateRegistryEntry — ручное добавление камеры в реестр (подтверждение не нужно:
// админ добавил сам).
func (s *Server) CreateRegistryEntry(ctx context.Context, req gen.CreateRegistryEntryRequestObject) (gen.CreateRegistryEntryResponseObject, error) {
	if req.Body == nil {
		return nil, &fieldError{field: "body", reason: "нет тела запроса"}
	}
	kind := domain.Kind(req.Body.Kind)
	if kind != domain.KindCamera && kind != domain.KindCloudCamera {
		return nil, &fieldError{field: "kind", reason: "ожидается camera или cloud_camera"}
	}
	host := strings.TrimSpace(req.Body.Host)
	devcode := strOrDefault(req.Body.Devcode, "")
	if kind == domain.KindCamera && host == "" {
		return nil, &fieldError{field: "host", reason: "для локальной камеры нужен адрес"}
	}
	if kind == domain.KindCloudCamera && devcode == "" {
		return nil, &fieldError{field: "devcode", reason: "для облачной камеры нужен devcode"}
	}
	id := ""
	switch kind {
	case domain.KindCamera:
		id = "cam-" + strings.ReplaceAll(host, ".", "-")
	case domain.KindCloudCamera:
		id = "ipeye-" + devcode
	}
	enabled := true
	if req.Body.Enabled != nil {
		enabled = *req.Body.Enabled
	}
	e := store.RegistryEntry{
		ID: id, Kind: kind, Label: strOrDefault(req.Body.Label, ""), Host: host, Devcode: devcode,
		Site: strOrDefault(req.Body.Site, ""), Entrance: strOrDefault(req.Body.Entrance, ""),
		Enabled: enabled,
	}
	if err := s.o.Store.UpsertManual(ctx, e, s.o.Now()); err != nil {
		return nil, err
	}
	return ok(toRegistryEntry(e, s.stateOf(ctx, id)))
}

// UpdateRegistryEntry — включение/выключение записи и метка.
func (s *Server) UpdateRegistryEntry(ctx context.Context, req gen.UpdateRegistryEntryRequestObject) (gen.UpdateRegistryEntryResponseObject, error) {
	e, found, err := s.o.Store.RegistryEntryByID(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, &notFoundError{what: "запись реестра"}
	}
	if req.Body == nil {
		return nil, &fieldError{field: "body", reason: "нет тела запроса"}
	}
	if req.Body.Label != nil {
		e.Label = strings.TrimSpace(*req.Body.Label)
		if err := s.o.Store.UpsertManual(ctx, e, s.o.Now()); err != nil {
			return nil, err
		}
	}
	if _, err := s.o.Store.SetRegistryEnabled(ctx, req.Id, req.Body.Enabled, s.o.Now()); err != nil {
		return nil, err
	}
	e.Enabled = req.Body.Enabled
	return ok(toRegistryEntry(e, s.stateOf(ctx, e.ID)))
}

// DeleteRegistryEntry — удаление записи реестра.
func (s *Server) DeleteRegistryEntry(ctx context.Context, req gen.DeleteRegistryEntryRequestObject) (gen.DeleteRegistryEntryResponseObject, error) {
	ok, err := s.o.Store.DeleteRegistry(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &notFoundError{what: "запись реестра"}
	}
	return jsonResponse{status: 204}, nil
}

// DiscoverRegistry — автопоиск камер сейчас: опрашивает источники и пополняет
// реестр (новые записи — выключенными). Возвращает число найденных/добавленных и
// имена несработавших источников.
func (s *Server) DiscoverRegistry(ctx context.Context, _ gen.DiscoverRegistryRequestObject) (gen.DiscoverRegistryResponseObject, error) {
	if s.o.Discovery == nil {
		return ok(gen.DiscoverResult{Found: 0, Added: ptr(0), Failed: []string{}})
	}
	before, err := s.o.Store.RegistryEntries(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, e := range before {
		known[e.ID] = true
	}
	found, failed := s.o.Discovery.Discover(ctx)
	if len(found) > 0 {
		if err := s.o.Store.UpsertDiscovered(ctx, found, s.o.Now()); err != nil {
			return nil, err
		}
	}
	added := 0
	for _, d := range found {
		if !known[d.ID] {
			added++
		}
	}
	if failed == nil {
		failed = []string{}
	}
	return ok(gen.DiscoverResult{Found: len(found), Added: ptr(added), Failed: failed})
}

// stateOf — состояние устройства (для колонки состояния в реестре); "" — нет данных.
func (s *Server) stateOf(ctx context.Context, id string) domain.State {
	statuses, err := s.o.Store.Statuses(ctx)
	if err != nil {
		return ""
	}
	if st, ok := statuses[id]; ok {
		return st.State
	}
	return ""
}

// toRegistryEntry переводит запись реестра в тип контракта.
func toRegistryEntry(e store.RegistryEntry, state domain.State) gen.RegistryEntry {
	out := gen.RegistryEntry{
		Id:      e.ID,
		Kind:    gen.RegistryEntryKind(e.Kind),
		Label:   e.Label,
		Source:  gen.RegistryEntrySource(e.Source),
		Enabled: e.Enabled,
	}
	if e.Host != "" {
		out.Host = &e.Host
	}
	if e.Devcode != "" {
		out.Devcode = &e.Devcode
	}
	if e.Site != "" {
		out.Site = &e.Site
	}
	if e.Entrance != "" {
		out.Entrance = &e.Entrance
	}
	if !e.SeenAt.IsZero() {
		out.SeenAt = &e.SeenAt
	}
	if state != "" {
		st := gen.RegistryEntryState(state)
		out.State = &st
	}
	return out
}

func strOrDefault(p *string, def string) string {
	if p == nil {
		return def
	}
	return strings.TrimSpace(*p)
}

// notFoundError — запись не найдена (404 <entity>_not_found).
type notFoundError struct{ what string }

func (e *notFoundError) Error() string { return e.what + " не найдена" }
