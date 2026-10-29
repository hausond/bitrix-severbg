package domain

// Operation — эндпоинт контракта (operationId в api/bitrix-gateway.v1.yaml).
type Operation string

// Эндпоинты контракта.
const (
	OpListCategories      Operation = "listCategories"
	OpListStages          Operation = "listStages"
	OpListDealFields      Operation = "listDealFields"
	OpListDeals           Operation = "listDeals"
	OpGetDeal             Operation = "getDeal"
	OpDownloadDealFile    Operation = "downloadDealFile"
	OpListDealActivities  Operation = "listDealActivities"
	OpListDealProductRows Operation = "listDealProductRows"
	OpListStageHistory    Operation = "listStageHistory"
	OpGetContact          Operation = "getContact"
	OpGetCurrentUser      Operation = "getCurrentUser"
	OpGetUser             Operation = "getUser"
	OpUpdateDealStage     Operation = "updateDealStage"
	OpCreateDealComment   Operation = "createDealComment"
	OpSendDealEmail       Operation = "sendDealEmail"
	OpCreateDealTodo      Operation = "createDealTodo"
	OpCompleteDealTodo    Operation = "completeDealTodo"
	OpCreateTestContact   Operation = "createTestContact"
	OpUpdateTestContact   Operation = "updateTestContact"
	OpDeleteTestContact   Operation = "deleteTestContact"
	OpCreateTestDeal      Operation = "createTestDeal"
	OpUpdateTestDeal      Operation = "updateTestDeal"
	OpDeleteTestDeal      Operation = "deleteTestDeal"
)

type opKind int

const (
	kindRead opKind = iota + 1
	kindWrite
	kindTest
)

var operations = map[Operation]opKind{
	OpListCategories: kindRead, OpListStages: kindRead, OpListDealFields: kindRead, OpListDeals: kindRead,
	OpGetDeal: kindRead, OpDownloadDealFile: kindRead, OpListDealActivities: kindRead,
	OpListDealProductRows: kindRead, OpListStageHistory: kindRead, OpGetContact: kindRead,
	OpGetCurrentUser: kindRead, OpGetUser: kindRead,
	OpUpdateDealStage: kindWrite, OpCreateDealComment: kindWrite, OpSendDealEmail: kindWrite,
	OpCreateDealTodo: kindWrite, OpCompleteDealTodo: kindWrite,
	OpCreateTestContact: kindTest, OpUpdateTestContact: kindTest, OpDeleteTestContact: kindTest,
	OpCreateTestDeal: kindTest, OpUpdateTestDeal: kindTest, OpDeleteTestDeal: kindTest,
}

// IsKnown — эндпоинт есть в контракте (служебные /healthz, /readyz, /metrics — не в политике).
func (o Operation) IsKnown() bool {
	_, ok := operations[o]
	return ok
}

// IsWrite — эндпоинт меняет портал (запись в сделки или тестовые объекты).
func (o Operation) IsWrite() bool {
	k := operations[o]
	return k == kindWrite || k == kindTest
}

// IsTestObjects — эндпоинт /v1/test/*.
func (o Operation) IsTestObjects() bool {
	return operations[o] == kindTest
}
