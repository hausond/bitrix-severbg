package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"bitrix-auto/services/video-access/internal/domain/houses"
	"bitrix-auto/services/video-access/internal/domain/messages"
)

// LoadHouses читает справочник домов. Отсутствие файла — ошибка
// (errors.Is(err, fs.ErrNotExist)): справочник обязателен.
func LoadHouses(path string) (*houses.Directory, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return houses.Parse(data, path)
}

// LoadHousesOrEmpty читает справочник; нет файла — пустой справочник.
func LoadHousesOrEmpty(path string) (*houses.Directory, error) {
	d, err := LoadHouses(path)
	if errors.Is(err, fs.ErrNotExist) {
		return houses.New(nil), nil
	}
	return d, err
}

// SaveHouses записывает справочник атомарно (через временный файл).
func SaveHouses(path string, hs []houses.House, ignored []string) error {
	data, err := houses.Marshal(hs, ignored)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadTemplates читает шаблоны писем, дел и комментариев из каталога dir.
func LoadTemplates(dir string) (*messages.Templates, error) {
	return messages.Load(os.DirFS(dir))
}
