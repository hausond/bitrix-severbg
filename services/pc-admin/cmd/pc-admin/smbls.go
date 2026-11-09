package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"bitrix-auto/services/pc-admin/internal/config"
	"bitrix-auto/services/pc-admin/internal/smbshare"
)

// maxLsEntries — сколько записей одного каталога печатать (остальные — числом).
const maxLsEntries = 200

// smbLs — разведка обменки: имена, размеры и даты изменения (содержимое файлов не читается). Только чтение,
// одна попытка входа (повторных неверных паролей учётка файлового сервера не терпит).
func smbLs(args []string, stdout, stderr io.Writer, dial smbshare.Dialer) int {
	fs := flag.NewFlagSet("pc-admin smb-ls", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("env-file", ".env", "файл переменных окружения (нет файла — только окружение)")
	depth := fs.Int("depth", 2, "на сколько уровней вглубь печатать")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *depth < 1 || *depth > 6 {
		fmt.Fprintln(stderr, "smb-ls: -depth — число 1–6")
		return 2
	}
	if err := config.LoadDotEnv(*envFile); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	oc, err := config.LoadOneC(os.Getenv)
	if err != nil {
		fmt.Fprintln(stderr, "конфигурация:", err)
		return 1
	}
	for _, r := range []struct {
		name string
		ok   bool
	}{
		{config.EnvOneCShareHost, oc.ShareHost != ""}, {config.EnvOneCShareName, oc.ShareName != ""},
		{config.EnvSMBUser, oc.User != ""}, {config.EnvSMBPassword, oc.Password != ""},
	} {
		if !r.ok {
			fmt.Fprintf(stderr, "smb-ls: не задан %s\n", r.name)
			return 1
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rd, err := dial(ctx, smbshare.Params{Host: oc.ShareHost, Share: oc.ShareName, User: oc.User, Password: oc.Password,
		Domain: oc.Domain, Timeout: oc.Timeout})
	if err != nil {
		fmt.Fprintln(stderr, "smb-ls:", err)
		return 1
	}
	defer rd.Close()
	fmt.Fprintf(stdout, "ресурс: \\\\%s\\%s\n", oc.ShareHost, oc.ShareName)
	code := lsTree(ctx, stdout, rd, oc.SharePath, *depth)
	if code == 3 {
		fmt.Fprintf(stdout, "путь %q не найден — содержимое корня ресурса:\n", oc.SharePath)
		return lsTree(ctx, stdout, rd, "", 1)
	}
	return code
}

// lsTree печатает дерево от пути root на depth уровней. Возвращает 0, 1 (ошибка) или 3 (путь не найден).
func lsTree(ctx context.Context, w io.Writer, rd smbshare.Reader, root string, depth int) int {
	label := root
	if label == "" {
		label = "/"
	}
	fmt.Fprintf(w, "путь: %s\n", label)
	if err := lsDir(ctx, w, rd, root, 1, depth); err != nil {
		if errors.Is(err, smbshare.ErrNotFound) {
			return 3
		}
		fmt.Fprintln(w, "ошибка:", err)
		return 1
	}
	return 0
}

func lsDir(ctx context.Context, w io.Writer, rd smbshare.Reader, dir string, level, depth int) error {
	entries, err := rd.List(ctx, dir)
	if err != nil {
		return err
	}
	// Каталоги выше файлов, дальше по имени.
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	indent := strings.Repeat("  ", level)
	for i, e := range entries {
		if i == maxLsEntries {
			fmt.Fprintf(w, "%s… ещё %d\n", indent, len(entries)-maxLsEntries)
			break
		}
		if e.IsDir {
			fmt.Fprintf(w, "%s%s/  (изменён %s)\n", indent, e.Name, e.ModTime.Format("2006-01-02 15:04"))
			if level < depth {
				sub := e.Name
				if dir != "" {
					sub = dir + "/" + e.Name
				}
				if err := lsDir(ctx, w, rd, sub, level+1, depth); err != nil && !errors.Is(err, smbshare.ErrNotFound) {
					fmt.Fprintf(w, "%s  (не прочитан: %v)\n", indent, err)
				}
			}
			continue
		}
		fmt.Fprintf(w, "%s%s  %d байт  (изменён %s)\n", indent, e.Name, e.Size, e.ModTime.Format("2006-01-02 15:04"))
	}
	return nil
}
