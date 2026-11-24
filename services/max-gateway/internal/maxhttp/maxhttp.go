// Package maxhttp строит HTTP-клиент для API MAX. API подписан сертификатами
// НУЦ Минцифры, которых нет в системном хранилище, поэтому клиент доверяет
// системному пулу плюс встроенным сертификатам (каталог certs/) и, если задан,
// дополнительному файлу MAX_GW_EXTRA_CA_FILE.
//
// Доверие расширяется только у возвращаемого клиента: http.DefaultTransport,
// tls.Config по умолчанию и системное хранилище не меняются. Проверка
// сертификата никогда не отключается.
package maxhttp

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"bitrix-auto/services/max-gateway/internal/certs"
)

// clientTimeout — страховка поверх контекстов вызовов (notify задаёт свой срок
// каждому вызову), совпадает с таймаутом клиента по умолчанию в библиотеке MAX.
const clientTimeout = 30 * time.Second

// EnvExtraCAFile — переменная окружения с путём к дополнительному файлу CA.
const EnvExtraCAFile = "MAX_GW_EXTRA_CA_FILE"

// NewClient возвращает клиент с RootCAs = системный пул + встроенные
// сертификаты + extraCAFile (PEM или DER; пустая строка — не задан).
// Ошибка — если файл не читается или в нём нет сертификатов.
func NewClient(extraCAFile string) (*http.Client, error) {
	pool, err := Pool(extraCAFile)
	if err != nil {
		return nil, err
	}
	return clientWithRoots(pool), nil
}

// Pool собирает пул доверия: системный + встроенные + extraCAFile.
func Pool(extraCAFile string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		// Системный пул недоступен (бывает на минимальных образах): работаем
		// только со своими сертификатами, а не отключаем проверку.
		pool = x509.NewCertPool()
	}
	if err := addEmbedded(pool, certs.FS); err != nil {
		return nil, err
	}
	if extraCAFile = strings.TrimSpace(extraCAFile); extraCAFile != "" {
		if err := addFile(pool, extraCAFile); err != nil {
			return nil, err
		}
	}
	return pool, nil
}

func addFile(pool *x509.CertPool, name string) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return fmt.Errorf("%s: %w", EnvExtraCAFile, err)
	}
	n, err := addCerts(pool, data)
	if err != nil {
		return fmt.Errorf("%s %s: %w", EnvExtraCAFile, name, err)
	}
	if n == 0 {
		return fmt.Errorf("%s %s: сертификатов не найдено", EnvExtraCAFile, name)
	}
	return nil
}

func clientWithRoots(pool *x509.CertPool) *http.Client {
	// Свой транспорт: копия настроек по умолчанию, чтобы не трогать общий.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: tr, Timeout: clientTimeout}
}

// addEmbedded добавляет все *.cer, *.crt, *.pem из корня fsys. Ни одного
// сертификата — ошибка: без них MAX недоступен, и это лучше увидеть на старте.
func addEmbedded(pool *x509.CertPool, fsys fs.FS) error {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return fmt.Errorf("встроенные сертификаты: %w", err)
	}
	total := 0
	for _, e := range entries {
		if e.IsDir() || !isCertFile(e.Name()) {
			continue
		}
		data, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return fmt.Errorf("встроенный сертификат %s: %w", e.Name(), err)
		}
		n, err := addCerts(pool, data)
		if err != nil {
			return fmt.Errorf("встроенный сертификат %s: %w", e.Name(), err)
		}
		total += n
	}
	if total == 0 {
		return errors.New("встроенные сертификаты НУЦ Минцифры не найдены (каталог certs/)")
	}
	return nil
}

func isCertFile(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".cer", ".crt", ".pem":
		return true
	}
	return false
}

// addCerts разбирает данные как PEM (один или несколько блоков CERTIFICATE;
// посторонние блоки пропускаются), а если PEM-блоков нет — как DER (один
// сертификат или несколько подряд). Возвращает число добавленных сертификатов.
func addCerts(pool *x509.CertPool, data []byte) (int, error) {
	n := 0
	rest := data
	sawPEM := false
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		sawPEM = true
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return n, fmt.Errorf("сертификат PEM не разобран: %w", err)
		}
		pool.AddCert(cert)
		n++
	}
	if sawPEM {
		return n, nil
	}
	list, err := x509.ParseCertificates(data)
	if err != nil {
		return 0, fmt.Errorf("не PEM и не DER: %w", err)
	}
	for _, c := range list {
		pool.AddCert(c)
	}
	return len(list), nil
}
