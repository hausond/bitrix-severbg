package httpapi

import (
	"context"

	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
)

// Заготовки: правка правил брандмауэра (этап б, следующий шаг), этапы в, д, е: эндпоинты описаны в контракте, но подключений к машинам в
// сервисе ещё нет — все отвечают 501 not_implemented. Запись на машинах появится
// вместе с каталогом команд и защитой domain.Guard.

// CreateFirewallRule — добавление правила брандмауэра (следующий шаг после части 1 этапа б).
func (s *Server) CreateFirewallRule(_ context.Context, _ gen.CreateFirewallRuleRequestObject) (gen.CreateFirewallRuleResponseObject, error) {
	return nil, notImplemented("изменение правил брандмауэра появится на следующем шаге этапа б")
}

// InstallSoftware — установка ПО (этап в).
func (s *Server) InstallSoftware(_ context.Context, _ gen.InstallSoftwareRequestObject) (gen.InstallSoftwareResponseObject, error) {
	return nil, notImplemented("установка ПО появится на этапе в")
}

// ListScans — сканирования сети (этап д).
func (s *Server) ListScans(_ context.Context, _ gen.ListScansRequestObject) (gen.ListScansResponseObject, error) {
	return nil, notImplemented("скан сети появится на этапе д")
}

// StartScan — запуск скана сети (этап д).
func (s *Server) StartScan(_ context.Context, _ gen.StartScanRequestObject) (gen.StartScanResponseObject, error) {
	return nil, notImplemented("скан сети появится на этапе д")
}

// ListMachineFiles — поиск по индексу файлов (этап е).
func (s *Server) ListMachineFiles(_ context.Context, _ gen.ListMachineFilesRequestObject) (gen.ListMachineFilesResponseObject, error) {
	return nil, notImplemented("индекс файлов появится на этапе е")
}
