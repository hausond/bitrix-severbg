package app

import (
	"errors"
	"testing"

	"bitrix-auto/services/ipeye-gateway/internal/ipeye"
)

func TestIsWriteOp(t *testing.T) {
	for op, want := range map[string]bool{
		"GET /users/members":                   false,
		"GET /devices":                         false,
		"POST /users/login":                    false,
		"POST proc_login":                      false,
		"POST proc_sub_users_list":             false,
		"PATCH /users/members":                 true,
		"DELETE /users/members":                true,
		"POST proc_sub_user_add step-1":        true,
		"POST proc_sub_user_edit_multi step-3": true,
		"GET page_login":                       false,
	} {
		if got := IsWriteOp(op); got != want {
			t.Errorf("IsWriteOp(%q) = %v", op, got)
		}
	}
}

func TestResultOf(t *testing.T) {
	for want, err := range map[string]error{
		"ok":           nil,
		"error":        errors.New("x"),
		"rate_limited": &ipeye.Error{Kind: ipeye.KindRateLimited},
		"unauthorized": &ipeye.Error{Kind: ipeye.KindUnauthorized},
		"captcha":      &ipeye.Error{Kind: ipeye.KindCaptcha},
		"forbidden":    &ipeye.Error{Kind: ipeye.KindMutationNotAllowed},
		"not_found":    &ipeye.Error{Kind: ipeye.KindNotFound},
		"unavailable":  &ipeye.Error{Kind: ipeye.KindTransport},
	} {
		if got := resultOf(err); got != want {
			t.Errorf("resultOf(%v) = %q, want %q", err, got, want)
		}
	}
}
