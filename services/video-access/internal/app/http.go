package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/deployrole"
	"bitrix-auto/services/video-access/internal/httpapi"
	"bitrix-auto/services/video-access/internal/store"
)

// TokenPrefix — префикс переменных окружения токенов вызывающих API:
// VIDEO_ACCESS_TOKEN_<CALLER> (панель — VIDEO_ACCESS_TOKEN_PANEL).
const TokenPrefix = "VIDEO_ACCESS"

// checkLiveAll — защита «боевой режим по всем сделкам только на эталоне»: на
// машине с ролью dev он запрещён (живая проверка тестовых сделок — везде).
func checkLiveAll(role deployrole.Role) error {
	if role.AllowsLiveAll() {
		return nil
	}
	return fmt.Errorf("боевой режим по всем сделкам запрещён на машине с ролью %s (роль — файл %s; "+
		"разрешён только reference и production). Живая проверка тестовых сделок — --live-test --once --deal N",
		role, deployrole.EnvFile)
}

// panelAuth — токены вызывающих API. Нет ни одной переменной VIDEO_ACCESS_TOKEN_* —
// nil (API панели отвечает 401, служебные эндпоинты работают); ошибка в токенах —
// ошибка старта.
func panelAuth(environ []string) (*bearer.Authenticator, error) {
	head := TokenPrefix + "_TOKEN_"
	found := false
	for _, kv := range environ {
		if strings.HasPrefix(kv, head) {
			found = true
			break
		}
	}
	if !found {
		return nil, nil
	}
	a, err := bearer.FromEnv(TokenPrefix)
	if err != nil {
		return nil, fmt.Errorf("токены API (%s<CALLER>): %w", head, err)
	}
	return a, nil
}

type httpParams struct {
	addr   string
	engine httpapi.Engine
	st     *store.Store
	sched  *scheduler
	mode   string
	role   deployrole.Role
	log    *slog.Logger
	deps   []httpapi.Dependency
}

// startHTTP поднимает HTTP API (служебные эндпоинты и API панели); stop
// останавливает его, дождавшись текущих запросов (до 5 с).
func startHTTP(ctx context.Context, p httpParams) (stop func(), err error) {
	auth, err := panelAuth(os.Environ())
	if err != nil {
		return nil, err
	}
	handler, err := httpapi.NewHandler(httpapi.Options{
		Engine: p.engine, DB: p.st, Cycles: p.sched, Auth: auth, Dependencies: p.deps,
		Mode: p.mode, DeployRole: string(p.role), Logger: p.log,
	})
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		return nil, fmt.Errorf("HTTP %s: %w", p.addr, err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 60 * time.Second, WriteTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			p.log.Error("HTTP-сервер остановлен", "err", err.Error())
		}
	}()
	callers := []string{}
	if auth != nil {
		callers = auth.Callers()
	} else {
		p.log.Warn("нет токенов " + TokenPrefix + "_TOKEN_<CALLER>: API панели /v1/* отвечает 401")
	}
	p.log.Info("HTTP API запущен", "addr", p.addr, "callers", callers)
	return func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		<-done
	}, nil
}
