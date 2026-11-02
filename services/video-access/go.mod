module bitrix-auto/services/video-access

go 1.22

require (
	bitrix-auto/clients/go/bitrix-gateway v0.0.0-00010101000000-000000000000
	bitrix-auto/clients/go/documents v0.0.0-00010101000000-000000000000
	bitrix-auto/clients/go/ipeye-gateway v0.0.0-00010101000000-000000000000
	bitrix-auto/libs/go v0.0.0-00010101000000-000000000000
	github.com/oapi-codegen/runtime v1.2.0
	gopkg.in/yaml.v3 v3.0.1
	modernc.org/sqlite v1.36.0
)

require (
	github.com/apapsch/go-jsonmerge/v2 v2.0.0 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/ncruces/go-strftime v0.1.9 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/exp v0.0.0-20230315142452-642cacee5cc0 // indirect
	golang.org/x/sys v0.30.0 // indirect
	modernc.org/libc v1.61.13 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.8.2 // indirect
)

replace bitrix-auto/clients/go/bitrix-gateway => ../../clients/go/bitrix-gateway

replace bitrix-auto/clients/go/documents => ../../clients/go/documents

replace bitrix-auto/clients/go/ipeye-gateway => ../../clients/go/ipeye-gateway

replace bitrix-auto/libs/go => ../../libs/go
