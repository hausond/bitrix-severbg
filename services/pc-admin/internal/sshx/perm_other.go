//go:build !windows

package sshx

// restrictToOwner: права 0600 уже заданы при создании файла.
func restrictToOwner(string) error { return nil }
