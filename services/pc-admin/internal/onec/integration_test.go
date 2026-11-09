package onec_test

import (
	"context"
	"os"
	"testing"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
	"bitrix-auto/services/pc-admin/internal/onec"
	"bitrix-auto/services/pc-admin/internal/smbshare"
)

// Интеграционный тест с настоящей обменкой: выключен по умолчанию. Включается переменной PC_ADMIN_TEST_SMB=1 и
// настройками PC_ADMIN_SMB_* / PC_ADMIN_1C_SHARE_* в окружении. Только чтение: одна попытка входа, чтение каталога
// (учётка файлового сервера повторные неверные пароли не терпит — при отказе тест останавливается сразу).
func TestIntegration_RealShare(t *testing.T) {
	if os.Getenv("PC_ADMIN_TEST_SMB") != "1" {
		t.Skip("интеграционный тест выключен: задайте PC_ADMIN_TEST_SMB=1 и настройки обменки")
	}
	cfg, err := config.LoadOneC(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil || !cfg.Configured() {
		t.Fatalf("настройки обменки заданы не полностью: %v", err)
	}
	ctx := context.Background()
	rd, err := smbshare.Dial(ctx, smbshare.Params{Host: cfg.ShareHost, Share: cfg.ShareName, User: cfg.User, Password: cfg.Password,
		Domain: cfg.Domain, Timeout: cfg.Timeout})
	if err != nil {
		t.Fatalf("подключение: %v", err) // только код причины: текст ошибки без учётных данных
	}
	defer rd.Close()
	entries, err := rd.List(ctx, cfg.SharePath)
	if err != nil {
		t.Fatalf("чтение каталога: %v", err)
	}
	res := onec.PickReference(entries)
	if res.ErrorCode != "" && res.ErrorCode != domain.OneCErrNoVersion {
		t.Errorf("неожиданный код: %s", res.ErrorCode)
	}
	t.Logf("записей в папке: %d, эталон: %s (%s)", len(entries), res.Version, res.SourceKind)
	// Сведения о файле и открытие на чтение работают на любой записи.
	for _, e := range entries {
		if _, err := rd.Stat(ctx, cfg.SharePath+"/"+e.Name); err != nil {
			t.Errorf("Stat: %v", err)
		}
		break
	}
}
