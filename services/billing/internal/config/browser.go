package config

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Browser включает вход от Nginx при заданном адресе прослушивания.
type Browser struct {
	Addr, AuthURL, Token string
	Origins              []string
}

func loadBrowser() (Browser, error) {
	b := Browser{Addr: env("BILLING_BROWSER_ADDR", "")}
	if b.Addr == "" {
		return b, nil
	}
	host, port, err := net.SplitHostPort(b.Addr)
	n, e := strconv.ParseUint(port, 10, 16)
	if err != nil || e != nil || n == 0 || !net.ParseIP(host).IsLoopback() {
		return Browser{}, errors.New("BILLING_BROWSER_ADDR: требуется loopback-адрес и порт")
	}
	b.AuthURL = env("BILLING_PANEL_AUTH_URL", "http://127.0.0.1:8090/api/v1/auth/me")
	u, err := url.Parse(b.AuthURL)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() || u.Path != "/api/v1/auth/me" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Browser{}, errors.New("BILLING_PANEL_AUTH_URL: требуется внутренний маршрут Nginx на loopback")
	}
	b.Token = env("BILLING_TOKEN_PANEL_BROWSER", "")
	if strings.TrimSpace(b.Token) == "" {
		return Browser{}, errors.New("требуется BILLING_TOKEN_PANEL_BROWSER")
	}
	if list := env("BILLING_PANEL_ORIGINS", ""); list != "" {
		for _, item := range strings.Split(list, ",") {
			origin := strings.TrimSpace(item)
			u, err := url.Parse(origin)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || origin != "https://"+u.Host || strings.Contains(u.Host, "*") {
				return Browser{}, errors.New("BILLING_PANEL_ORIGINS: ожидаются точные HTTPS origin")
			}
			b.Origins = append(b.Origins, origin)
		}
	}
	return b, nil
}
