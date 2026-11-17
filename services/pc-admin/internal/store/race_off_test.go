//go:build !race

package store

// raceEnabled — тесты собраны с детектором гонок (go test -race): он замедляет код в разы,
// поэтому проверки по времени выполнения при нём пропускаются.
const raceEnabled = false
