package domain

// Operation — эндпоинт контракта (operationId): имя в метриках, журнале и
// отпечатке запроса.
type Operation string

// Эндпоинты, меняющие данные сервиса.
const (
	OpCreateMachine  Operation = "createMachine"
	OpImportMachines Operation = "importMachines"
	OpUpdateMachine  Operation = "updateMachine"
	OpDeleteMachine  Operation = "deleteMachine"
	// OpInstallKey и OpForgetHostKey — действия по SSH и над отпечатками хостов.
	OpInstallKey    Operation = "installMachineKey"
	OpForgetHostKey Operation = "forgetMachineHostKey"
	// OpClosePort и OpStartService — закрытие порта остановкой службы или процесса и откат (этап б).
	OpClosePort    Operation = "closeMachinePort"
	OpStartService Operation = "startMachineService"
	// OpCheckOnec — ручная проверка обменки 1С (шаг 10.16a, только чтение).
	OpCheckOnec Operation = "checkOnec"
)

// Действия в журнале аудита.
const (
	ActionMachineCreate = "machine.create"
	ActionMachineUpdate = "machine.update"
	ActionMachineDelete = "machine.delete"
	ActionMachineImport = "machine.import"

	// Обращения по SSH: каждое пишется в аудит (результат ok/denied/error, без
	// значений полей, вывода скриптов и секретов).
	ActionStatusRefresh = "machine.status_refresh"
	// ActionSoftwareRefresh — опрос установленного ПО (этап г); в аудите только результат и код причины.
	ActionSoftwareRefresh = "machine.software_refresh"
	// ActionPortsRefresh и ActionFirewallRefresh — опросы портов и брандмауэра (этап б); в аудите только
	// результат и код причины, без списков и значений.
	ActionPortsRefresh    = "machine.ports_refresh"
	ActionFirewallRefresh = "machine.firewall_refresh"
	// ActionPortClose и ActionServiceStart — команды записи этапа б: в аудите протокол, порт и действие.
	ActionPortClose    = "machine.port_close"
	ActionServiceStart = "machine.service_start"
	// Контроль версий 1С (шаг 10.16a): ручная проверка обменки (результат и код причины), смена эталона (актор
	// system) и остановка автопроверок после отказа учётной записи (актор system). Без путей и учётных данных.
	ActionOneCCheck      = "onec.check"
	ActionOneCReference  = "onec.reference_change"
	ActionOneCAutoPaused = "onec.auto_check_paused"
	ActionInstallKey     = "machine.install_key"
	ActionForgetHostKey  = "machine.forget_host_key"
)

// Результат действия в журнале аудита.
const (
	ResultOK     = "ok"
	ResultDenied = "denied" // защита запретила действие (режим записи, read_only)
	ResultError  = "error"
)

// AuditRecord — запись журнала аудита. MachineID пуст для действий над реестром
// целиком. Detail — без секретов, ФИО и содержимого файлов.
type AuditRecord struct {
	Actor     string
	Caller    string
	Action    string
	MachineID string
	Result    string
	Detail    string
	RequestID string
}
