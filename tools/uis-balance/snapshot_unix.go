//go:build unix

package main

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func lockSnapshot(file *os.File) error {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return errors.New("collector_busy")
	}
	if err != nil {
		return errors.New("snapshot_lock_unavailable")
	}
	return nil
}

func replaceSnapshot(temp, target string) error {
	return os.Rename(temp, target)
}
