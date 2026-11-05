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
)

// Действия в журнале аудита.
const (
	ActionMachineCreate = "machine.create"
	ActionMachineUpdate = "machine.update"
	ActionMachineDelete = "machine.delete"
	ActionMachineImport = "machine.import"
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
