package httpapi

import (
	"context"
	"sort"

	"bitrix-auto/services/max-gateway/internal/domain"
	"bitrix-auto/services/max-gateway/internal/httpapi/gen"
)

// ListDevices — текущее состояние всех устройств (домофоны и камеры). Порядок
// устойчивый (вид, площадка, подъезд, адрес), чтобы панель управления не
// «перетасовывала» список между обновлениями. ПДн нет.
func (s *Server) ListDevices(ctx context.Context, _ gen.ListDevicesRequestObject) (gen.ListDevicesResponseObject, error) {
	return s.listDevices(ctx, "")
}

// ListDomophones — состояние панелей домофонов (фильтр по виду).
func (s *Server) ListDomophones(ctx context.Context, _ gen.ListDomophonesRequestObject) (gen.ListDomophonesResponseObject, error) {
	return s.listDevices(ctx, string(domain.KindDomophone))
}

// ListCameras — состояние камер: локальных и облачных (фильтр по виду).
func (s *Server) ListCameras(ctx context.Context, _ gen.ListCamerasRequestObject) (gen.ListCamerasResponseObject, error) {
	return s.listDevices(ctx, "camera")
}

// listDevices собирает список устройств; filter — вид («domophone» — только
// домофоны, «camera» — локальные и облачные, "" — все).
func (s *Server) listDevices(ctx context.Context, filter string) (jsonResponse, error) {
	statuses, err := s.o.Store.Statuses(ctx)
	if err != nil {
		return jsonResponse{}, err
	}
	ids := make([]string, 0, len(statuses))
	for id := range statuses {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		return lessDevice(statuses[ids[i]].Device, statuses[ids[j]].Device)
	})
	out := make([]gen.Device, 0, len(ids))
	for _, id := range ids {
		st := statuses[id]
		if !matchFilter(st.Device.Kind, filter) {
			continue
		}
		out = append(out, toDevice(st))
	}
	return ok(gen.DeviceList{Devices: out})
}

// matchFilter сообщает, попадает ли вид устройства в фильтр запроса.
func matchFilter(kind domain.Kind, filter string) bool {
	switch filter {
	case "":
		return true
	case "camera":
		return kind == domain.KindCamera || kind == domain.KindCloudCamera || kind == domain.KindGatewayCamera
	default:
		return string(kind) == filter
	}
}

// lessDevice — порядок устройств: вид, площадка, подъезд, метка, адрес, id.
func lessDevice(a, b domain.Device) bool {
	switch {
	case a.Kind != b.Kind:
		return a.Kind < b.Kind
	case a.Site != b.Site:
		return a.Site < b.Site
	case a.Entrance != b.Entrance:
		return a.Entrance < b.Entrance
	case a.Label != b.Label:
		return a.Label < b.Label
	case a.Host != b.Host:
		return a.Host < b.Host
	}
	return a.ID < b.ID
}

// toDevice переводит доменное состояние в тип контракта. Пустые строки и
// нулевые времена не отдаются как значения — только как отсутствующие поля.
func toDevice(st domain.Status) gen.Device {
	d := gen.Device{
		Id:        st.Device.ID,
		Kind:      gen.DeviceKind(st.Device.Kind),
		State:     gen.DeviceState(st.State),
		FailCount: st.Fail,
		OkCount:   st.OK,
	}
	if st.Device.Label != "" {
		d.Label = &st.Device.Label
	}
	if st.Device.Site != "" {
		d.Site = &st.Device.Site
	}
	if st.Device.Entrance != "" {
		d.Entrance = &st.Device.Entrance
	}
	if st.Device.Host != "" {
		d.Host = &st.Device.Host
	}
	if st.Device.Devcode != "" {
		d.Devcode = &st.Device.Devcode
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
