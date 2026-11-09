package onecupdate

import (
	"testing"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/domain"
)

func TestBuildShareAccess(t *testing.T) {
	base := config.OneC{User: domain.Secret("example-user"), Password: domain.Secret("example-pass"), Domain: ".",
		ShareHost: "files.example.test", ShareName: "share", SharePath: `Версии 1с`}
	acc, err := buildShareAccess(base, "8.3.27.2342")
	if err != nil {
		t.Fatal(err)
	}
	if acc.Host != "files.example.test" || acc.Share != "share" || acc.Path != "Версии 1с/8.3.27.2342" || acc.User != "example-user" || acc.Domain != "." {
		t.Errorf("доступ: %+v", acc)
	}

	slashes := base
	slashes.SharePath = `\Версии 1с\`
	if acc, _ := buildShareAccess(slashes, "8.3.27.2342"); acc.Path != "Версии 1с/8.3.27.2342" {
		t.Errorf("обратные слэши и края приводятся к виду «а/б»: %q", acc.Path)
	}

	port445 := base
	port445.ShareHost = "files.example.test:445"
	if acc, err := buildShareAccess(port445, "v"); err != nil || acc.Host != "files.example.test" {
		t.Errorf("порт 445 допустим и отбрасывается: %+v %v", acc, err)
	}
	other := base
	other.ShareHost = "files.example.test:8445"
	if _, err := buildShareAccess(other, "v"); err == nil {
		t.Error("другой порт: машина подключается только к 445")
	}
}
