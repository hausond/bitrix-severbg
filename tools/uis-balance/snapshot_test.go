package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotReplacementAndFailures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, snapshotFilename)
	read := func(minor int64) func() (int64, error) {
		return func() (int64, error) { return minor, nil }
	}
	for _, minor := range []int64{-123, 0} {
		if err := collectSnapshot(dir, 42, read(minor)); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got balanceSnapshot
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got.AppID != 42 || got.BalanceMinor != minor || got.Currency != "RUB" ||
			got.ObservedAt.IsZero() || got.ObservedAt.Location().String() != "UTC" {
			t.Fatalf("incorrect snapshot: %+v", got)
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range []error{errSession, errBalance, errors.New("browser_start_failed")} {
		if err := collectSnapshot(dir, 42, func() (int64, error) { return 0, problem }); !errors.Is(err, problem) {
			t.Fatalf("got %v, want %v", err, problem)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(before) {
			t.Fatal("failed read changed the published snapshot")
		}
	}
}

func TestSnapshotRejectsConcurrentCollector(t *testing.T) {
	dir := t.TempDir()
	err := collectSnapshot(dir, 42, func() (int64, error) {
		second := collectSnapshot(dir, 42, func() (int64, error) {
			t.Error("second collector reached the browser")
			return 0, nil
		})
		if second == nil || second.Error() != "collector_busy" {
			t.Fatalf("expected collector_busy, got %v", second)
		}
		return 0, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
