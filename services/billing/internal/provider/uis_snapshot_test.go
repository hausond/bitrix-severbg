package provider

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDecodeUISSnapshot(t *testing.T) {
	const valid = `{"app_id":42,"balance_minor":-321,"currency":"RUB","observed_at":"2026-11-24T10:11:12.123456789Z"}`
	now := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	got, err := decodeUISSnapshot([]byte(valid), "42", now)
	if err != nil || got.Money == nil || got.Money.Minor != -321 ||
		got.Observation.ObservedAt.Nanosecond() != 123456789 {
		t.Fatalf("valid snapshot: %+v, %v", got, err)
	}
	for _, replacement := range [][2]string{
		{`"app_id":42`, `"app_id":43`},
		{`"app_id":42`, `"app_id":"42"`},
		{`"balance_minor":-321,`, ""},
		{"-321", "null"}, {"-321", "-3.21"}, {"-321", "9223372036854775808"},
		{"RUB", "USD"}, {"2026-11-24", "2026-11-26"}, {"Z", "+01:00"},
		{`"2026-11-24T10:11:12.123456789Z"`, "null"},
		{"}", `,"other":false}`}, {"}", "} {}"},
	} {
		bad := strings.Replace(valid, replacement[0], replacement[1], 1)
		if _, err := decodeUISSnapshot([]byte(bad), "42", now); !errors.Is(err, errSnapshotInvalid) {
			t.Errorf("expected invalid snapshot for %s, got %v", bad, err)
		}
	}
}
