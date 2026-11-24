package httpapi

import (
	"context"
	"sort"

	"bitrix-auto/services/max-gateway/internal/domain"
	"bitrix-auto/services/max-gateway/internal/httpapi/gen"
)

// ListDomophones — текущее состояние всех известных панелей. Порядок устойчивый
// (площадка, подъезд, адрес), чтобы панель управления не «перетасовывала» список
// между обновлениями. ПДн нет: только адреса и подъезды панелей.
func (s *Server) ListDomophones(ctx context.Context, _ gen.ListDomophonesRequestObject) (gen.ListDomophonesResponseObject, error) {
	statuses, err := s.o.Store.Statuses(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(statuses))
	for id := range statuses {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		return lessPanel(statuses[ids[i]].Panel, statuses[ids[j]].Panel)
	})
	out := make([]gen.Domophone, 0, len(ids))
	for _, id := range ids {
		out = append(out, toDomophone(statuses[id]))
	}
	return ok(gen.DomophoneList{Domophones: out})
}

// lessPanel — порядок панелей: площадка, затем подъезд, затем адрес, затем id
// (для полного детерминизма).
func lessPanel(a, b domain.Panel) bool {
	switch {
	case a.Site != b.Site:
		return a.Site < b.Site
	case a.Entrance != b.Entrance:
		return a.Entrance < b.Entrance
	case a.Host != b.Host:
		return a.Host < b.Host
	}
	return a.ID < b.ID
}

// toDomophone переводит доменное состояние в тип контракта. Пустые строки и
// нулевые времена не отдаются как значения — только как отсутствующие поля.
func toDomophone(st domain.Status) gen.Domophone {
	d := gen.Domophone{
		Id:        st.Panel.ID,
		Site:      st.Panel.Site,
		Entrance:  st.Panel.Entrance,
		Host:      st.Panel.Host,
		State:     gen.DomophoneState(st.State),
		FailCount: st.Fail,
		OkCount:   st.OK,
	}
	if st.LastErr != "" {
		d.LastError = &st.LastErr
	}
	if !st.Changed.IsZero() {
		d.LastChangeAt = &st.Changed
	}
	if !st.LastOK.IsZero() {
		d.LastOkAt = &st.LastOK
	}
	return d
}
