// Команда pc-admin — администрирование компьютеров офиса (реестр машин, аудит, SSH).
//
//	pc-admin [-env-file .env]          запустить сервис
//	pc-admin healthcheck [-env-file …] проверить /healthz (для HEALTHCHECK в Docker)
//	pc-admin ssh-keygen -out <файл>    создать служебный ключ ed25519 и напечатать публичную часть
//	pc-admin secret-keygen -out <файл> создать ключ шифрования паролей машин (PC_ADMIN_SECRET_KEY_FILE)
//	pc-admin smb-ls [-depth N]         показать имена, размеры и даты на обменке 1С (только чтение)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/app"
	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/secretbox"
	"bitrix-auto/services/pc-admin/internal/smbshare"
	"bitrix-auto/services/pc-admin/internal/sshx"
)

// version — версия сборки (-ldflags "-X main.version=…").
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "ssh-keygen":
		return keygen(args, stdout, stderr)
	case "secret-keygen":
		return secretKeygen(args, stderr)
	case "smb-ls":
		return smbLs(args, stdout, stderr, smbshare.Dial)
	}
	fs := flag.NewFlagSet("pc-admin "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("env-file", ".env", "файл переменных окружения (нет файла — только окружение)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := config.LoadDotEnv(*envFile); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	switch cmd {
	case "serve":
		return serve(stderr)
	case "healthcheck":
		return healthcheck(stderr)
	}
	fmt.Fprintf(stderr, "неизвестная команда %q (serve, healthcheck, ssh-keygen, secret-keygen, smb-ls)\n", cmd)
	return 2
}

// keygen создаёт служебный ключ ed25519: приватный — в файл (права только
// владельцу, существующий не перезаписывается), публичная часть — в stdout. Файл
// кладут вне репозитория и образа и указывают в PC_ADMIN_SSH_KEY_FILE.
func keygen(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pc-admin ssh-keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "файл для приватного ключа (обязателен; существующий файл не перезаписывается)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*out) == "" {
		fmt.Fprintln(stderr, "ssh-keygen: укажите файл: -out <файл>")
		return 2
	}
	pub, err := sshx.GenerateKeyFile(*out)
	if errors.Is(err, sshx.ErrKeyExists) {
		fmt.Fprintln(stderr, "ssh-keygen: файл уже существует, существующий ключ не перезаписывается")
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "ssh-keygen:", err)
		return 1
	}
	fmt.Fprintf(stderr, "приватный ключ записан в файл; укажите его в %s\nпубличная часть (отпечаток %s):\n",
		config.EnvSSHKeyFile, ssh.FingerprintSHA256(pub))
	fmt.Fprintln(stdout, sshx.PublicKeyLine(pub))
	return 0
}

// secretKeygen создаёт ключ шифрования паролей машин (AES-256, base64) в файле: права только
// владельцу, существующий файл не перезаписывается. Ключ в вывод не попадает. Файл кладут вне
// репозитория и образа и указывают в PC_ADMIN_SECRET_KEY_FILE.
func secretKeygen(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("pc-admin secret-keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "файл для ключа шифрования (обязателен; существующий файл не перезаписывается)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*out) == "" {
		fmt.Fprintln(stderr, "secret-keygen: укажите файл: -out <файл>")
		return 2
	}
	err := secretbox.GenerateKeyFile(*out)
	if errors.Is(err, secretbox.ErrKeyExists) {
		fmt.Fprintln(stderr, "secret-keygen: файл уже существует, существующий ключ не перезаписывается")
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "secret-keygen:", err)
		return 1
	}
	fmt.Fprintf(stderr, "ключ шифрования записан в файл; укажите его в %s и сохраните копию отдельно от базы:"+
		" без ключа зашифрованные пароли машин не восстановить\n", config.EnvSecretKeyFile)
	return 0
}

func serve(stderr io.Writer) int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(stderr, "конфигурация:", err)
		return 1
	}
	var level slog.Level
	_ = level.UnmarshalText([]byte(cfg.LogLevel))
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})).
		With("service", "pc-admin", "version", version)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, cfg, log); err != nil {
		log.Error("сервис не запущен или остановлен с ошибкой", "err", err.Error())
		return 1
	}
	return 0
}

// healthcheck запрашивает /healthz на адресе PC_ADMIN_ADDR (0.0.0.0 → 127.0.0.1).
func healthcheck(stderr io.Writer) int {
	addr := strings.TrimSpace(os.Getenv(config.EnvAddr))
	if addr == "" {
		addr = config.DefaultAddr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(stderr, config.EnvAddr+": ожидается хост:порт")
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(stderr, "healthz:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "healthz: статус", resp.StatusCode)
		return 1
	}
	return 0
}
