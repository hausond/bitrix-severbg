package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type settings struct {
	browser, userDataDir, profileDir string
	financeURL, expectedAccount      string
	accountURL, accountLabel         string
	accountSelector, cardSelector    string
	rowSelector                      string
}

func loadSettings() (settings, error) {
	s := settings{
		browser:         os.Getenv("UIS_BROWSER_BIN"),
		userDataDir:     os.Getenv("UIS_USER_DATA_DIR"),
		profileDir:      os.Getenv("UIS_PROFILE_DIR"),
		financeURL:      os.Getenv("UIS_FINANCE_URL"),
		expectedAccount: strings.TrimSpace(os.Getenv("UIS_EXPECTED_ACCOUNT")),
		accountURL:      os.Getenv("UIS_ACCOUNT_URL"),
		accountSelector: os.Getenv("UIS_ACCOUNT_SELECTOR"),
		cardSelector:    os.Getenv("UIS_CARD_SELECTOR"),
		rowSelector:     os.Getenv("UIS_BALANCE_ROW_SELECTOR"),
	}
	if s.profileDir == "" {
		s.profileDir = "Default"
	}
	if s.financeURL == "" {
		s.financeURL = "https://go.uiscom.ru/b/account/payment"
	}
	if s.cardSelector == "" {
		s.cardSelector = "main.cmgui-page-main > div > div:first-child"
	}
	if s.rowSelector == "" {
		s.rowSelector = "span.cmgui-typography-title-overlay"
	}
	if s.accountSelector == "" {
		if s.accountURL == "" {
			s.accountURL = "https://go.uiscom.ru/account/profile"
		}
		s.accountSelector = "span.cmgui-typography-secondary"
		s.accountLabel = "Логин"
	}
	if !filepath.IsAbs(s.browser) || !filepath.IsAbs(s.userDataDir) ||
		filepath.Base(s.profileDir) != s.profileDir || strings.ContainsAny(s.profileDir, `:/\`) ||
		s.profileDir == "." || s.profileDir == ".." ||
		s.expectedAccount == "" {
		return settings{}, errors.New("invalid_configuration")
	}
	if !validUISURL(s.financeURL) {
		return settings{}, errors.New("invalid_finance_url")
	}
	if s.accountURL != "" && !validUISURL(s.accountURL) {
		return settings{}, errors.New("invalid_account_url")
	}
	profileRoot, err := filepath.EvalSymlinks(s.userDataDir)
	if err != nil {
		return settings{}, errors.New("profile_directory_unavailable")
	}
	if !outsideGit(profileRoot) {
		return settings{}, errors.New("profile_must_be_outside_git")
	}
	for _, name := range []string{"Local State", filepath.Join(s.profileDir, "Preferences")} {
		if info, err := os.Stat(filepath.Join(profileRoot, name)); err != nil || !info.Mode().IsRegular() {
			return settings{}, errors.New("existing_browser_profile_required")
		}
	}
	s.userDataDir = profileRoot
	return s, nil
}

func validUISURL(rawURL string) bool {
	target, err := url.Parse(rawURL)
	return err == nil && target.Scheme == "https" && target.Host == "go.uiscom.ru" &&
		target.User == nil && target.RawQuery == "" &&
		(strings.Trim(target.Path, "/") != "" || target.Fragment != "")
}

func main() {
	verify := flag.Bool("verify-restart", false, "read twice with a graceful browser restart in between")
	snapshot := flag.Bool("write-snapshot", false, "publish the balance in the configured snapshot directory")
	flag.Parse()
	if *snapshot {
		result := struct {
			Result string `json:"result"`
			Code   string `json:"code"`
		}{Result: "success", Code: "ok"}
		if err := runSnapshot(*verify); err != nil {
			result.Result, result.Code = "error", err.Error()
		}
		_ = json.NewEncoder(os.Stdout).Encode(result)
		if result.Result == "error" {
			os.Exit(1)
		}
		return
	}
	if err := run(*verify); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(verify bool) error {
	s, err := loadSettings()
	if err != nil {
		return err
	}
	first, err := readBalance(s)
	if err != nil {
		return fmt.Errorf("read_1: %w", err)
	}
	output := json.NewEncoder(os.Stdout)
	if !verify {
		return output.Encode(map[string]any{"balance_minor": first, "currency": "RUB"})
	}
	second, err := readBalance(s)
	if err != nil {
		return fmt.Errorf("read_2: %w", err)
	}
	return output.Encode(map[string]any{
		"reads": 2, "account_verified": true, "profile_survived_restart": true,
		"same_balance": first == second,
	})
}
