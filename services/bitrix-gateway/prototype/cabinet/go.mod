module bitrix-auto/services/bitrix-gateway/prototype/cabinet

go 1.22

require github.com/chromedp/chromedp v0.10.0

require (
	github.com/bitrix24/b24gosdk v0.2.0 // indirect
	github.com/chromedp/cdproto v0.0.0-20240801214329-3f85d328b335 // indirect
	github.com/chromedp/sysutil v1.0.0 // indirect
	github.com/gobwas/httphead v0.1.0 // indirect
	github.com/gobwas/pool v0.2.1 // indirect
	github.com/gobwas/ws v1.4.0 // indirect
	github.com/josharian/intern v1.0.0 // indirect
	github.com/mailru/easyjson v0.7.7 // indirect
	golang.org/x/net v0.35.0 // indirect
	golang.org/x/sys v0.30.0 // indirect
	golang.org/x/time v0.10.0 // indirect
)

require bitrix-auto/services/bitrix-gateway v0.0.0

replace bitrix-auto/services/bitrix-gateway => ../..

replace bitrix-auto/libs/go => ../../../../libs/go
