package domain

// Operation — эндпоинт контракта (operationId с маленькой буквы): имя в метриках,
// журнале и отпечатке запроса.
type Operation string

// Эндпоинты /v1/*.
const (
	OpGetSnapshot           Operation = "getSnapshot"
	OpGetPseudoUser         Operation = "getPseudoUser"
	OpCreatePseudoUser      Operation = "createPseudoUser"
	OpGrantPseudoUserWatch  Operation = "grantPseudoUserWatch"
	OpSetPseudoUserPassword           = Operation("setPseudoUserPassword")
	OpDeletePseudoUser      Operation = "deletePseudoUser"
)

// IsWrite — эндпоинт меняет IPEYE (нужны режим записи и Idempotency-Key).
func (o Operation) IsWrite() bool {
	switch o {
	case OpCreatePseudoUser, OpGrantPseudoUserWatch, OpSetPseudoUserPassword, OpDeletePseudoUser:
		return true
	}
	return false
}
