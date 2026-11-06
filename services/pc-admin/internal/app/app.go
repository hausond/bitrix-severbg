package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/httpapi"
	"bitrix-auto/services/pc-admin/internal/metrics"
	"bitrix-auto/services/pc-admin/internal/remote"
	"bitrix-auto/services/pc-admin/internal/sshx"
	"bitrix-auto/services/pc-admin/internal/store"
)

const (
	shutdownTimeout   = 15 * time.Second
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
)

// Run запускает сервис и ждёт остановки ctx. При остановке дожидается текущих
// запросов (до 15 с).
func Run(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	auth, err := bearer.FromEnv(config.Prefix)
	if err != nil {
		return err
	}
	var storeOpts []store.Option
	if cfg.Secrets != nil {
		storeOpts = append(storeOpts, store.WithSecretBox(cfg.Secrets))
	}
	st, err := store.Open(ctx, cfg.DBPath, nil, storeOpts...)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := migrateLegacyPasswords(ctx, st, log); err != nil {
		return err
	}

	reg := metrics.New()
	rs, info, err := newRemote(cfg, st, reg, log)
	if err != nil {
		return err
	}
	defer rs.Close()

	handler, err := httpapi.NewHandler(httpapi.Options{
		Store: st, Remote: rs, Info: info, Auth: auth, MaxBodyBytes: cfg.MaxBodyBytes, IdempotencyTTL: cfg.IdempotencyTTL,
		Metrics: reg, Logger: log,
	})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("адрес %s: %w", cfg.Addr, err)
	}
	logStart(log, cfg, auth.Callers())
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
	return serve(ctx, srv, ln)
}

// migrateLegacyPasswords при наличии ключа шифрования один раз шифрует старые пароли машин
// открытым текстом; без ключа оставляет их рабочими и предупреждает числом записей (без значений).
func migrateLegacyPasswords(ctx context.Context, st *store.Store, log *slog.Logger) error {
	if st.SecretsEnabled() {
		n, err := st.EncryptLegacyPasswords(ctx)
		if err != nil {
			return fmt.Errorf("шифрование старых паролей машин: %w", err)
		}
		if n > 0 {
			log.Info("старые пароли машин зашифрованы", "count", n)
		}
		return nil
	}
	n, err := st.CountLegacyPasswords(ctx)
	if err != nil {
		return fmt.Errorf("проверка паролей машин: %w", err)
	}
	if n > 0 {
		log.Warn("пароли машин хранятся открытым текстом: ключ шифрования не задан", "count", n, "env", config.EnvSecretKey)
	}
	return nil
}

// newRemote собирает SSH-клиент и сервис действий на машинах. Служебный ключ
// загружается при старте: файл задан, но не читается или не ed25519 — сервис не
// стартует (ошибка называет параметр, но не содержимое файла).
func newRemote(cfg config.Config, st *store.Store, reg *metrics.Registry, log *slog.Logger) (*remote.Service, httpapi.Info, error) {
	info := httpapi.Info{WriteMode: string(cfg.Guard.Mode()), DeployRole: string(cfg.DeployRole.Role), SSHUser: cfg.SSH.User,
		AutoInstallKey: cfg.AutoInstallKey}
	scfg := sshx.Config{
		User: cfg.SSH.User, Password: cfg.SSH.Password.Reveal(), Port: cfg.SSH.Port,
		DialTimeout: cfg.SSH.DialTimeout, CmdTimeout: cfg.SSH.CmdTimeout, Concurrency: cfg.SSH.Concurrency,
	}
	publicKey := ""
	if cfg.SSH.KeyFile != "" {
		signer, err := sshx.LoadSigner(cfg.SSH.KeyFile)
		if err != nil {
			return nil, httpapi.Info{}, fmt.Errorf("%s: %w", config.EnvSSHKeyFile, err)
		}
		scfg.Signer = signer
		publicKey = sshx.PublicKeyLine(signer.PublicKey())
		info.PublicKey, info.KeyFingerprint = publicKey, ssh.FingerprintSHA256(signer.PublicKey())
	}
	client, err := sshx.New(scfg)
	if err != nil {
		return nil, httpapi.Info{}, err
	}
	rs, err := remote.New(remote.Options{Store: st, Transport: client, Guard: cfg.Guard, PublicKey: publicKey,
		AutoInstall: cfg.AutoInstallKey, Metrics: reg, Logger: log})
	if err != nil {
		return nil, httpapi.Info{}, err
	}
	return rs, info, nil
}

func serve(ctx context.Context, srv *http.Server, ln net.Listener) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return fmt.Errorf("HTTP-сервер: %w", err)
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	err := srv.Shutdown(sctx)
	if serr := <-errc; serr != nil && !errors.Is(serr, http.ErrServerClosed) && err == nil {
		err = serr
	}
	return err
}

func logStart(log *slog.Logger, cfg config.Config, callers []string) {
	if cfg.DeployRole.Warning != "" {
		log.Warn(cfg.DeployRole.Warning, "deploy_role", string(cfg.DeployRole.Role), "deploy_role_file", cfg.DeployRole.Path)
	}
	log.Info("сервис запущен", "addr", cfg.Addr, "callers", callers, "write_mode", string(cfg.Guard.Mode()),
		"deploy_role", string(cfg.DeployRole.Role), "db", cfg.DBPath, "ssh_user", cfg.SSH.User,
		"ssh_password_configured", cfg.SSH.Password != "", "ssh_key_configured", cfg.SSH.KeyFile != "", "secrets_enabled", cfg.Secrets != nil,
		"ssh_concurrency", cfg.SSH.Concurrency, "auto_install_key", cfg.AutoInstallKey)
	if cfg.Guard.Mode() != domain.WriteOff {
		log.Warn("действия на машинах включены", "write_mode", string(cfg.Guard.Mode()))
	}
}
