package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const snapshotFilename = "uis-balance.json"

type balanceSnapshot struct {
	AppID        uint64    `json:"app_id"`
	BalanceMinor int64     `json:"balance_minor"`
	Currency     string    `json:"currency"`
	ObservedAt   time.Time `json:"observed_at"`
}

func runSnapshot(verify bool) error {
	if verify {
		return errors.New("incompatible_modes")
	}
	s, err := loadSettings()
	if err != nil {
		return err
	}
	rawID := os.Getenv("UIS_APP_ID")
	id, err := strconv.ParseUint(rawID, 10, 64)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != rawID {
		return errors.New("invalid_app_id")
	}
	dir := os.Getenv("UIS_SNAPSHOT_DIR")
	if !filepath.IsAbs(dir) {
		return errors.New("invalid_snapshot_directory")
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return errors.New("snapshot_directory_unavailable")
	}
	if !outsideGit(dir) || withinDir(dir, s.userDataDir) || withinDir(s.userDataDir, dir) {
		return errors.New("snapshot_directory_not_isolated")
	}
	return collectSnapshot(dir, id, func() (int64, error) { return readBalance(s) })
}

func outsideGit(path string) bool {
	for dir := path; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
			return false
		}
		if dir == filepath.Dir(dir) {
			return true
		}
	}
}

func withinDir(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

func collectSnapshot(dir string, id uint64, read func() (int64, error)) error {
	lock, err := os.OpenFile(filepath.Join(dir, ".collector.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return errors.New("snapshot_lock_unavailable")
	}
	defer lock.Close()
	if err := lockSnapshot(lock); err != nil {
		return err
	}
	minor, err := read()
	if err != nil {
		return err
	}
	s := balanceSnapshot{AppID: id, BalanceMinor: minor, Currency: "RUB", ObservedAt: time.Now().UTC()}
	if err := publishSnapshot(dir, s); err != nil {
		return errors.New("snapshot_write_failed")
	}
	return nil
}

func publishSnapshot(dir string, s balanceSnapshot) error {
	temp, err := os.CreateTemp(dir, ".uis-balance-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err := json.NewEncoder(temp).Encode(s); err != nil {
		temp.Close()
		return err
	}
	if err := errors.Join(temp.Sync(), temp.Close()); err != nil {
		return err
	}
	return replaceSnapshot(temp.Name(), filepath.Join(dir, snapshotFilename))
}
