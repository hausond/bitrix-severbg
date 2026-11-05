package httpapi

import (
	"context"

	"bitrix-auto/services/pc-admin/internal/httpapi/gen"
)

// Заготовки этапов а–е: эндпоинты описаны в контракте, но подключений к машинам в
// сервисе ещё нет — все отвечают 501 not_implemented. Запись на машинах появится
// вместе с каталогом команд и защитой domain.Guard.

// GetMachineStatus — состояние ПК (этап а).
func (s *Server) GetMachineStatus(_ context.Context, _ gen.GetMachineStatusRequestObject) (gen.GetMachineStatusResponseObject, error) {
	return nil, notImplemented("состояние ПК появится на этапе а")
}

// ListMachinePorts — порты, которые слушает машина (этап б).
func (s *Server) ListMachinePorts(_ context.Context, _ gen.ListMachinePortsRequestObject) (gen.ListMachinePortsResponseObject, error) {
	return nil, notImplemented("список портов появится на этапе б")
}

// ListFirewallRules — правила брандмауэра (этап б).
func (s *Server) ListFirewallRules(_ context.Context, _ gen.ListFirewallRulesRequestObject) (gen.ListFirewallRulesResponseObject, error) {
	return nil, notImplemented("правила брандмауэра появятся на этапе б")
}

// CreateFirewallRule — добавление правила брандмауэра (этап б).
func (s *Server) CreateFirewallRule(_ context.Context, _ gen.CreateFirewallRuleRequestObject) (gen.CreateFirewallRuleResponseObject, error) {
	return nil, notImplemented("изменение правил брандмауэра появится на этапе б")
}

// ListSoftware — установленное ПО (этап г).
func (s *Server) ListSoftware(_ context.Context, _ gen.ListSoftwareRequestObject) (gen.ListSoftwareResponseObject, error) {
	return nil, notImplemented("инвентаризация ПО появится на этапе г")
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
