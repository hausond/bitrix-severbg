package bitrix

// Виды тестовых объектов реестра test_objects: их создаёт команда testdeals
// через тестовые методы bitrix-gateway, и только в них разрешена запись живого
// режима (run --live-test).
const (
	TestKindDeal    = "deal"
	TestKindContact = "contact"
)
