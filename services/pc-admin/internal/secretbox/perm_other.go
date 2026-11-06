//go:build !windows

package secretbox

// restrictToOwner: права 0600 уже заданы при создании файла.
func restrictToOwner(string) error { return nil }
