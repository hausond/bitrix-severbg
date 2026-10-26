package ipeye

import (
	"context"
	"net/http"
)

// GuardRoundTrip — запрос через защитный транспорт (для тестов).
func GuardRoundTrip(next http.RoundTripper, req *http.Request) (*http.Response, error) {
	return (&guardTransport{next: next}).RoundTrip(req)
}

// LKGuardRoundTrip — запрос через защитный транспорт веб-ЛК (для тестов).
func LKGuardRoundTrip(next http.RoundTripper, req *http.Request) (*http.Response, error) {
	return (&lkGuardTransport{next: next}).RoundTrip(req)
}

// LKMutationForTest — метка изменяющего запроса веб-ЛК (для тестов).
type LKMutationForTest struct{ Route, Login, SubUser, GroupID string }

// WithLKMutation помечает контекст, как это делает метод клиента.
func WithLKMutation(ctx context.Context, m LKMutationForTest) context.Context {
	return context.WithValue(ctx, lkMutationKey{}, lkMutation{route: m.Route, login: m.Login, subUser: m.SubUser, groupID: m.GroupID})
}
