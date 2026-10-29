package domain

import "testing"

func TestFormatMoney(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
		wantErr   bool
	}{
		{raw: "1500", want: "1500.00"},
		{raw: "1500.5", want: "1500.50"},
		{raw: " 99.999 ", want: "100.00"},
		{raw: "0.005", want: "0.01"},
		{raw: "-12.345", want: "-12.35"},
		{raw: "1.5e3", want: "1500.00"},
		{raw: "", want: "0.00"},
		{raw: "12,50", wantErr: true},
		{raw: "abc", wantErr: true},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got, err := FormatMoney(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ожидалась ошибка, получено %q", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("FormatMoney(%q) = %q, %v; ожидалось %q", tc.raw, got, err, tc.want)
			}
		})
	}
}

func TestNormalizeCurrency(t *testing.T) {
	if got, err := NormalizeCurrency(" rub "); err != nil || got != "RUB" {
		t.Errorf("получено %q, %v", got, err)
	}
	for _, bad := range []string{"", "RU", "RUBL", "R1B"} {
		if _, err := NormalizeCurrency(bad); err == nil {
			t.Errorf("%q: ожидалась ошибка", bad)
		}
	}
}

func TestValidIdempotencyKey(t *testing.T) {
	for key, ok := range map[string]bool{
		"video-access:deal:9001:send-email:1":          true,
		"video-access:deal:9001:moving_stage.2:C5:WON": true,
		"ab":                     false,
		"Video:deal":             false,
		"video-access deal":      false,
		"video-access:deal/9001": false,
		"video-access:" + string(make([]byte, 0)): false,
	} {
		if got := ValidIdempotencyKey(key); got != ok {
			t.Errorf("ValidIdempotencyKey(%q) = %v, ожидалось %v", key, got, ok)
		}
	}
	long := "a:"
	for len(long) <= 200 {
		long += "b"
	}
	if ValidIdempotencyKey(long) {
		t.Error("ключ длиннее 200 символов принят")
	}
}

func TestRequestHash(t *testing.T) {
	a := RequestHash(OpSendDealEmail, "9001", []byte(`{"subject":"x"}`))
	if a != RequestHash(OpSendDealEmail, "9001", []byte(`{"subject":"x"}`)) {
		t.Error("хеш не детерминирован")
	}
	for _, other := range []string{
		RequestHash(OpSendDealEmail, "9001", []byte(`{"subject":"y"}`)),
		RequestHash(OpSendDealEmail, "9002", []byte(`{"subject":"x"}`)),
		RequestHash(OpCreateDealComment, "9001", []byte(`{"subject":"x"}`)),
	} {
		if other == a {
			t.Error("разные запросы дали один хеш")
		}
	}
}

func TestIsStorableResult(t *testing.T) {
	for status, want := range map[int]bool{200: true, 201: true, 204: true, 504: true, 400: false, 403: false,
		409: false, 429: false, 502: false, 500: false} {
		if got := IsStorableResult(status); got != want {
			t.Errorf("IsStorableResult(%d) = %v, ожидалось %v", status, got, want)
		}
	}
}

func TestStageSemantics(t *testing.T) {
	for code, want := range map[string]string{"S": "success", "F": "failure", "": "in_progress", "P": "in_progress"} {
		if got := StageSemantics(code); got != want {
			t.Errorf("StageSemantics(%q) = %q, ожидалось %q", code, got, want)
		}
	}
}
