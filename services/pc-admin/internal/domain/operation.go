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
	// OpUpdateOnec — задача обновления платформы 1С на машине (шаг 10.16b, запись на машине).
	OpUpdateOnec Operation = "updateMachineOnec"
	// Каталог баз 1С (шаг 10.17a).
	OpCreateOnecBase          Operation = "createOnecBase"
	OpCreateOnecBaseFromFound Operation = "createOnecBaseFromFound"
	OpUpdateOnecBase          Operation = "updateOnecBase"
	OpDeleteOnecBase          Operation = "deleteOnecBase"
	// Назначение баз машинам и прописывание общего списка (шаг 10.17b).
	OpPutOnecBasesAssigned Operation = "putMachineOnecBasesAssigned"
	OpBulkAssignOnecBases  Operation = "bulkAssignOnecBases"
	OpApplyOnecBases       Operation = "applyMachineOnecBases"
	OpRemoveOnecBases      Operation = "removeMachineOnecBases"
	OpApplyOnecBasesBulk   Operation = "applyOnecBasesBulk"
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
	// Обновление платформы 1С (шаг 10.16b): «начато» до выполнения и результат после — актор, машина, версия, режим,
	// код результата, id задачи; без путей, учётных данных и логов. Проверка готовности (чтение) в аудит не пишется.
	ActionOneCUpdate = "onec.update"
	ActionInstallKey = "machine.install_key"
	// Базы 1С (шаг 10.17a): сбор со списков на машине (чтение; результат и код причины) и правки каталога баз (имена
	// полей, без значений).
	ActionOneCBasesCollect = "machine.onec_bases_collect"
	ActionOneCBasesVerify  = "machine.onec_bases_verify"
	ActionOneCBasesApply   = "machine.onec_bases_apply"
	ActionOneCBasesRemove  = "machine.onec_bases_remove"
	ActionOneCBasesAssign  = "machine.onec_bases_assign"
	ActionOneCBaseCreate   = "onec_base.create"
	ActionOneCBaseUpdate   = "onec_base.update"
	ActionOneCBaseDelete   = "onec_base.delete"
	ActionForgetHostKey    = "machine.forget_host_key"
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
