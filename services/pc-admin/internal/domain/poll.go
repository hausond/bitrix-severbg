package domain

import "time"

// Автоопрос машин (шаг 10.15): виды опроса, коды, после которых машину не опрашивают, и данные для планировщика.

// PollKind — вид опроса машины.
type PollKind string

// Виды опроса. Состояние — лёгкий опрос (system_status); остальные — тяжёлые.
const (
	PollStatus   PollKind = "status"
	PollPorts    PollKind = "ports"
	PollSoftware PollKind = "software"
	PollFirewall PollKind = "firewall"
)

// PollKinds — виды опроса в порядке планирования: сначала состояние.
var PollKinds = []PollKind{PollStatus, PollPorts, PollSoftware, PollFirewall}

// Heavy — вид тяжёлый: опрашивается только у машины, которая по последнему снимку состояния онлайн.
func (k PollKind) Heavy() bool { return k != PollStatus }

// Коды отказов, после которых автоопрос машины останавливается (пауза).
const (
	PauseAuthFailed      = "ssh_auth_failed"
	PauseHostKeyMismatch = "host_key_mismatch"
)

// IsPauseCode — отказ во входе: автоопрос этой машины останавливается. Повторные неверные пароли могут
// заблокировать учётную запись на самой машине (политика Windows), поэтому повторов нет.
func IsPauseCode(code string) bool {
	return code == PauseAuthFailed || code == PauseHostKeyMismatch
}

// IsUnreachableCode — машина недоступна (нет соединения или команда не уложилась в срок): пауза между
// опросами растёт (1×, 2×, 4× интервала до предела).
func IsUnreachableCode(code string) bool {
	return code == "ssh_unreachable" || code == "command_timeout"
}

// Актор и вызывающий записей аудита, которые пишет сам сервис (переходы автоопроса).
const (
	ActorSystem  = "system"
	CallerSystem = "pc-admin"
)

// PollChange — что изменила запись результата опроса в паузе автоопроса машины.
type PollChange struct {
	// Paused — машина вошла в паузу этим результатом (раньше её не было).
	Paused bool
	// Resumed — прежняя причина паузы, которую снял этот результат; пусто — паузы не было.
	Resumed string
}

// PollKindState — итог последней попытки опроса машины по одному виду.
type PollKindState struct {
	// LastAttempt — время последней попытки (ручной или автоматической), удачной или нет; ноль — не опрашивали.
	LastAttempt time.Time
	// Failures — сколько попыток подряд не достучались (ssh_unreachable, command_timeout).
	Failures int
}

// PollSchedule — всё, что планировщику нужно знать о машине.
type PollSchedule struct {
	MachineID string
	// Online — по последнему снимку состояния; nil — состояние не опрашивали.
	Online *bool
	// StatusCollectedAt — время последнего снимка состояния (попытки): по нему тяжёлые виды решают, не устарел ли «онлайн».
	StatusCollectedAt time.Time
	// PausedReason — причина паузы; пусто — машину опрашивают.
	PausedReason string
	Kinds        map[PollKind]PollKindState
}

// Действия аудита, которые пишет планировщик, и переключатель.
const (
	// ActionPollOffline и ActionPollOnline — машина стала недоступна / снова ответила (по опросу состояния).
	ActionPollOffline = "poll.machine_offline"
	ActionPollOnline  = "poll.machine_online"
	// ActionPollPause и ActionPollResume — вход машины в паузу автоопроса и выход из неё.
	ActionPollPause  = "poll.pause"
	ActionPollResume = "poll.resume"
	// ActionPollToggle — рабочий выключатель автоопроса (PUT /v1/poll).
	ActionPollToggle = "poll.toggle"
)

// OpSetPolling — эндпоинт PUT /v1/poll.
const OpSetPolling Operation = "setPolling"
