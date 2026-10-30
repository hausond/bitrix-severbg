// Package config загружает настройки сервиса: YAML-файл (необязательный)
// и переменные окружения, в том числе из файла .env.
//
// Секреты (B24_WEBHOOK_URL, VIDEO_ACCESS_BITRIX_GW_TOKEN, IPEYE_LOGIN,
// IPEYE_PASSWORD) берутся только из окружения и в YAML не хранятся.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// EnvWebhookURL — переменная окружения с URL входящего вебхука Битрикс24.
const EnvWebhookURL = "B24_WEBHOOK_URL"

// Шлюз bitrix-gateway (bitrix.mode: gateway): адрес и токен вызывающего video-access.
const (
	EnvBitrixGatewayURL   = "VIDEO_ACCESS_BITRIX_GW_URL"
	EnvBitrixGatewayToken = "VIDEO_ACCESS_BITRIX_GW_TOKEN" // getenv
)

// Источники данных Битрикс24 (bitrix.mode).
const (
	BitrixDirect  = "direct"  // прямой клиент с вебхуком (internal/bitrix)
	BitrixGateway = "gateway" // через сервис bitrix-gateway (internal/bitrixgw)
)

// Шлюз ipeye-gateway (ipeye.mode: gateway): адрес и токен вызывающего video-access.
const (
	EnvIPEYEGatewayURL   = "VIDEO_ACCESS_IPEYE_GW_URL"
	EnvIPEYEGatewayToken = "VIDEO_ACCESS_IPEYE_GW_TOKEN" // getenv
)

// Источники данных ЛК IPEYE (ipeye.mode).
const (
	IPEYEDirect  = "direct"  // прямые клиенты API и веб-ЛК (internal/ipeye)
	IPEYEGateway = "gateway" // через сервис ipeye-gateway (internal/ipeyegw)
)

// Сервис documents (documents.ocr_mode: documents): адреса основного экземпляра
// (паспорт, Tesseract, PDF) и PaddleOCR, токен вызывающего video-access (один на оба).
const (
	EnvDocumentsURL       = "VIDEO_ACCESS_DOCUMENTS_URL"
	EnvDocumentsPaddleURL = "VIDEO_ACCESS_DOCUMENTS_PADDLE_URL"
	EnvDocumentsToken     = "VIDEO_ACCESS_DOCUMENTS_TOKEN" // getenv
)

// Путь распознавания рабочего цикла (documents.ocr_mode).
const (
	OCRLegacy    = "legacy"    // прежний ocrsvc (internal/docs.OCRService), до шага 10.5
	OCRDocuments = "documents" // сервис documents (internal/documentsgw)
)

// Учётная запись ЛК IPEYE (основной кабинет УК, где псевдопользователи и группы).
const (
	EnvIPEYELogin    = "IPEYE_LOGIN"
	EnvIPEYEPassword = "IPEYE_PASSWORD"
)

// Config — настройки сервиса.
type Config struct {
	// WebhookURL — секрет, только из окружения. Не логировать и не печатать.
	WebhookURL string `yaml:"-"`
	// GatewayURL, GatewayToken — шлюз bitrix-gateway, только из окружения; токен — секрет.
	GatewayURL   string `yaml:"-"`
	GatewayToken string `yaml:"-"`
	// IPEYELogin, IPEYEPassword — секреты, только из окружения.
	IPEYELogin    string `yaml:"-"`
	IPEYEPassword string `yaml:"-"`
	// IPEYEGatewayURL, IPEYEGatewayToken — шлюз ipeye-gateway, только из окружения; токен — секрет.
	IPEYEGatewayURL   string `yaml:"-"`
	IPEYEGatewayToken string `yaml:"-"`
	// DocumentsURL, DocumentsPaddleURL, DocumentsToken — сервис documents, только из
	// окружения; токен — секрет.
	DocumentsURL       string `yaml:"-"`
	DocumentsPaddleURL string `yaml:"-"`
	DocumentsToken     string `yaml:"-"`

	Bitrix    Bitrix    `yaml:"bitrix"`
	IPEYE     IPEYE     `yaml:"ipeye"`
	Requests  Requests  `yaml:"requests"`
	Documents Documents `yaml:"documents"`
	Service   Service   `yaml:"service"`
	Log       Log       `yaml:"log"`
}

// Bitrix — параметры обращения к порталу.
type Bitrix struct {
	// Mode — источник данных рабочего цикла run: direct | gateway (флаг run --bitrix
	// важнее). Диагностические команды всегда ходят напрямую.
	Mode string `yaml:"mode"`
	// GatewayTimeout — срок одного запроса к шлюзу (шлюз сам ждёт очередь лимита
	// и повторяет чтение).
	GatewayTimeout time.Duration `yaml:"gateway_timeout"`
	RateLimitRPS   float64       `yaml:"rate_limit_rps"`
	RateLimitBurst int           `yaml:"rate_limit_burst"`
	MaxAttempts    int           `yaml:"max_attempts"`
	RetryBaseDelay time.Duration `yaml:"retry_base_delay"`
	RetryMaxDelay  time.Duration `yaml:"retry_max_delay"`
	RequestTimeout time.Duration `yaml:"request_timeout"`
	// DownloadTimeout — таймаут скачивания одного файла сделки.
	DownloadTimeout time.Duration `yaml:"download_timeout"`
	// DownloadIdleTimeout — обрыв попытки, если байты файла не идут дольше этого.
	DownloadIdleTimeout time.Duration `yaml:"download_idle_timeout"`
}

// IPEYE — API личного кабинета IPEYE и ожидание псевдопользователя.
type IPEYE struct {
	// Mode — источник ЛК рабочего цикла run: direct | gateway (флаг run --ipeye
	// важнее). Диагностические команды всегда ходят напрямую.
	Mode string `yaml:"mode"`
	// GatewayTimeout — срок одного запроса к шлюзу (создание через веб-ЛК — около
	// десяти действий по 3 с плюс очередь).
	GatewayTimeout time.Duration `yaml:"gateway_timeout"`
	BaseURL        string        `yaml:"base_url"`
	RateLimitRPS   float64       `yaml:"rate_limit_rps"`
	RateLimitBurst int           `yaml:"rate_limit_burst"`
	MaxAttempts    int           `yaml:"max_attempts"`
	RetryBaseDelay time.Duration `yaml:"retry_base_delay"`
	RetryMaxDelay  time.Duration `yaml:"retry_max_delay"`
	RequestTimeout time.Duration `yaml:"request_timeout"`
	// TestLogins — псевдопользователи, которых можно менять (пароль, удаление)
	// вне боевого режима. Остальных — только в live.
	TestLogins []string `yaml:"test_logins"`
	// UserCheckInterval — как часто проверять, появился ли псевдопользователь
	// (и исправлены ли его права).
	UserCheckInterval time.Duration `yaml:"user_check_interval"`
	// RemindAfter — через сколько после дела напомнить ответственному; дальше —
	// каждые RemindEvery.
	RemindAfter time.Duration `yaml:"remind_after"`
	RemindEvery time.Duration `yaml:"remind_every"`
	// TodoDeadline — срок дела сотруднику от момента создания.
	TodoDeadline time.Duration `yaml:"todo_deadline"`
	// CreateVia — как создаётся псевдопользователь и выдаются недостающие права:
	// lk — сервисом через веб-ЛК (ручные случаи — делом), todo — всегда делом сотруднику.
	CreateVia string `yaml:"create_via"`
	// LKURL — веб-интерфейс ЛК (ipeye_service/index.php); учётная запись — та же, что у API.
	LKURL string `yaml:"lk_url"`
	// LKUserGroup — группа псевдопользователей ЛК для новых жильцов (название;
	// пусто — «Без группы»). Метка в списке ЛК, прав не даёт.
	LKUserGroup string `yaml:"lk_user_group"`
}

// Способы создания псевдопользователя (ipeye.create_via).
const (
	CreateViaLK   = "lk"
	CreateViaTodo = "todo"
)

// Requests — параметры поиска заявок.
type Requests struct {
	// CategoryName — название воронки по умолчанию, если --category не задан.
	CategoryName string `yaml:"category_name"`
}

// Documents — проверка документов заявки (паспорт, выписка ЕГРН).
type Documents struct {
	// OCRMode — путь распознавания run: legacy (ocrsvc по ocr_url/paddle_url) |
	// documents (сервис documents по VIDEO_ACCESS_DOCUMENTS_*); флаг run --ocr важнее.
	OCRMode string `yaml:"ocr_mode"`
	// OCRURL — локальный сервис распознавания (ocrsvc): паспорт, текст PDF, Tesseract.
	OCRURL string `yaml:"ocr_url"`
	// PaddleURL — экземпляр ocrsvc с движком paddle (отдельный venv); пусто — не используется.
	PaddleURL string `yaml:"paddle_url"`
	// EGRNEngine — движок OCR для фото/сканов ЕГРН: tesseract | paddle.
	EGRNEngine string `yaml:"egrn_engine"`
	// OCRPrep — предобработка фото/сканов перед Tesseract: basic | norm | adaptive.
	OCRPrep string `yaml:"ocr_prep"`
	// OCRLayout — раскладка текста Tesseract: auto | rows (строки страницы по вертикали).
	OCRLayout string `yaml:"ocr_layout"`
	// EGRNFallbackEngine — запасной OCR для фото/сканов ЕГРН, если основной не
	// нашёл адрес или правообладателей: "" (выключен) | paddle (нужен paddle_url).
	EGRNFallbackEngine string `yaml:"egrn_fallback_engine"`
	// EGRNFallbackMode — какие файлы перечитывать запасным OCR: needed — по
	// одному, пока не останется причин REVIEW, которые он мог бы снять; all — все.
	EGRNFallbackMode string `yaml:"egrn_fallback_mode"`
	// TesseractMaxSide, PaddleMaxSide — длинная сторона страницы перед OCR текста
	// основным и запасным движком, px: большие фото уменьшаются, 0 — без уменьшения.
	TesseractMaxSide int `yaml:"tesseract_max_side"`
	PaddleMaxSide    int `yaml:"paddle_max_side"`
	// PassportMaxSide — то же для распознавания паспорта.
	PassportMaxSide int `yaml:"passport_max_side"`
	// OCRTimeout — таймаут одного запроса к сервису распознавания.
	OCRTimeout time.Duration `yaml:"ocr_timeout"`
	// MaxFileMB — предел размера скачиваемого файла.
	MaxFileMB int `yaml:"max_file_mb"`
	// NameMaxDistance — допуск правок (Левенштейн) на слово ФИО.
	NameMaxDistance int `yaml:"name_max_distance"`
	// AddressMaxDistance — допуск правок на слово в названиях города и улицы.
	AddressMaxDistance int `yaml:"address_max_distance"`
	// RequireContactMatch — несовпадение ФИО контакта с паспортом даёт REVIEW.
	RequireContactMatch bool `yaml:"require_contact_match"`
	// Коды UF-полей сделки.
	PassportField string   `yaml:"passport_field"`
	EGRNField     string   `yaml:"egrn_field"`
	CityField     string   `yaml:"city_field"`
	StreetFields  []string `yaml:"street_fields"`
	// DistrictFields — списки «Микрорайон»: дом адресуется микрорайоном, если
	// улицы нет (или город — из DistrictCities).
	DistrictFields []string `yaml:"district_fields"`
	// DistrictCities — города, где дома нумеруются по микрорайонам: там
	// микрорайон формы важнее выбранной улицы.
	DistrictCities []string `yaml:"district_cities"`
	HouseField     string   `yaml:"house_field"`
	FlatField      string   `yaml:"flat_field"`
}

// Режимы работы сервиса.
const (
	ModeShadow = "shadow" // только логировать, что было бы сделано
	ModeLive   = "live"   // выполнять действия (ещё не реализован)
)

// Service — рабочий цикл (команда run).
type Service struct {
	// Mode — shadow | live.
	Mode string `yaml:"mode"`
	// PollInterval — интервал опроса воронки.
	PollInterval time.Duration `yaml:"poll_interval"`
	// CategoryID — воронка заявок.
	CategoryID int64 `yaml:"category_id"`
	// SourceStage — стадия новых заявок (очередь).
	SourceStage string `yaml:"source_stage"`
	// Forms — типы заявок (CRM-формы), которые обрабатывает сервис; сделки с
	// другими названиями не трогаются. Порядок важен: берётся первая подходящая.
	Forms []Form `yaml:"forms"`
	// ReviewStage — куда переводить заявку, которую смотрит сотрудник.
	ReviewStage string `yaml:"review_stage"`
	// DocumentsStage — куда переводить заявку, по которой жильцу ушло письмо о
	// документах («Ожидает недостающие документы»).
	DocumentsStage string `yaml:"documents_stage"`
	// ReasonGroups — кто исправляет причину REVIEW: жилец (письмо) или сотрудник.
	ReasonGroups ReasonGroups `yaml:"reason_groups"`
	// ResidentEmailInterval — одинаковое письмо жильцу (тот же набор причин) —
	// не чаще этого интервала на сделку.
	ResidentEmailInterval time.Duration `yaml:"resident_email_interval"`
	// PassStage, FormTitleContains — до шага 7.5; заменены на forms (оставлены,
	// чтобы старый конфиг не принимался молча).
	PassStage         string   `yaml:"pass_stage"`
	FormTitleContains []string `yaml:"form_title_contains"`
	// AccountField — код поля «Лицевой счет в УК».
	AccountField string `yaml:"account_field"`
	// LoginField — код поля «Логин заявителя»: если заполнено, логин берётся из него
	// (сотрудник вписывает логин, если сгенерированный был занят).
	LoginField string `yaml:"login_field"`
	// MailSender — адрес общего ящика УК, с которого сотрудники пишут жильцам из
	// воронки (шаг 7.11, mail-sender); отправитель писем сервиса в живом режиме
	// (шаг 8). Пусто — не задан.
	MailSender string `yaml:"mail_sender"`
	// MailSenderName — имя отправителя в письмах сервиса: «<имя> <mail_sender>».
	MailSenderName string `yaml:"mail_sender_name"`
	// MailResponsibleID — ответственный за письма жильцу (RESPONSIBLE_ID письма в CRM);
	// 0 — ответственный по сделке.
	MailResponsibleID int64 `yaml:"mail_responsible_id"`
	// UnsupportedEmailDomains — домены email жильца, куда письма портала не доходят (шаг 8:
	// Gmail). Заявку с таким email сервис не обрабатывает — только передаёт сотруднику.
	UnsupportedEmailDomains []string `yaml:"unsupported_email_domains"`
	// HousesFile — справочник домов.
	HousesFile string `yaml:"houses_file"`
	// TemplatesDir — каталог шаблонов писем и комментариев.
	TemplatesDir string `yaml:"templates_dir"`
	// DBPath — база состояния (SQLite).
	DBPath string `yaml:"db_path"`
	// HTTPAddr — /healthz и /metrics; только localhost. Пусто — не поднимать.
	HTTPAddr string `yaml:"http_addr"`
	// LogFile — файл логов (JSON), дублирует консоль. Пусто — только консоль.
	LogFile string `yaml:"log_file"`
	// MaxAttempts — попыток шага при ошибках (кроме недоступности OCR и сети).
	MaxAttempts int `yaml:"max_attempts"`
	// RetryBaseDelay, RetryMaxDelay — экспоненциальная задержка повторов.
	RetryBaseDelay time.Duration `yaml:"retry_base_delay"`
	RetryMaxDelay  time.Duration `yaml:"retry_max_delay"`
	// ActionTimeout — таймаут одного действия (IPEYE, запись в CRM).
	ActionTimeout time.Duration `yaml:"action_timeout"`
}

// Form — тип заявки: CRM-форма, признак по названию сделки и стадия после выдачи доступа.
type Form struct {
	// ID — стабильный идентификатор формы (хранится в базе, виден в отчётах).
	ID string `yaml:"id"`
	// TitleContains — название сделки содержит ВСЕ подстроки (без учёта регистра и вида кавычек).
	TitleContains []string `yaml:"title_contains"`
	// ServiceName — название услуги для писем жильцу.
	ServiceName string `yaml:"service_name"`
	// PassStage — куда переводить сделку после выдачи доступа.
	PassStage string `yaml:"pass_stage"`
	// ArchiveNotice — необязательный абзац письма жильцу о документах (перед просьбой их прислать).
	ArchiveNotice string `yaml:"archive_notice"`
	// RequireAccount — обязателен ли лицевой счёт; не задано — обязателен.
	RequireAccount *bool `yaml:"require_account"`
}

// MailFrom — отправитель писем в формате «Имя <адрес>» (без имени — только адрес);
// пусто — mail_sender не задан.
func (s Service) MailFrom() string {
	addr, name := strings.TrimSpace(s.MailSender), strings.TrimSpace(s.MailSenderName)
	switch {
	case addr == "":
		return ""
	case name == "":
		return addr
	}
	return name + " <" + addr + ">"
}

// AccountRequired — отсутствие лицевого счёта у этой формы считается причиной.
func (f Form) AccountRequired() bool { return f.RequireAccount == nil || *f.RequireAccount }

// ReasonGroups — разделение кодов причин REVIEW: Resident — исправляет жилец
// (письмо о документах), Internal — сотрудник (комментарий и дело). Код, которого
// нет ни в одном списке, считается внутренним.
type ReasonGroups struct {
	Resident []string `yaml:"resident"`
	Internal []string `yaml:"internal"`
}

// Log — настройки логирования.
type Log struct {
	Level string `yaml:"level"` // debug, info, warn, error
}

// Default возвращает настройки по умолчанию.
func Default() Config {
	return Config{
		Bitrix: Bitrix{
			Mode:                BitrixDirect,
			GatewayTimeout:      5 * time.Minute,
			RateLimitRPS:        2,
			RateLimitBurst:      1,
			MaxAttempts:         6,
			RetryBaseDelay:      time.Second,
			RetryMaxDelay:       30 * time.Second,
			RequestTimeout:      60 * time.Second,
			DownloadTimeout:     15 * time.Minute,
			DownloadIdleTimeout: 45 * time.Second,
		},
		IPEYE: IPEYE{
			Mode:              IPEYEDirect,
			GatewayTimeout:    6 * time.Minute,
			BaseURL:           "https://ipeye.ru/api/rest",
			RateLimitRPS:      2,
			RateLimitBurst:    1,
			MaxAttempts:       4,
			RetryBaseDelay:    time.Second,
			RetryMaxDelay:     30 * time.Second,
			RequestTimeout:    60 * time.Second,
			TestLogins:        []string{"test_s8_1", "test_s8_2", "test_s8_3"},
			UserCheckInterval: 2 * time.Minute,
			RemindAfter:       24 * time.Hour,
			RemindEvery:       24 * time.Hour,
			TodoDeadline:      24 * time.Hour,
			CreateVia:         CreateViaLK,
			LKURL:             "https://www.ipeye.ru/ipeye_service/index.php",
			LKUserGroup:       "users",
		},
		Requests: Requests{CategoryName: "КЛЮЧИ, ВИДЕО, СПРАВКИ"},
		Documents: Documents{
			OCRMode:             OCRLegacy,
			OCRURL:              "http://127.0.0.1:8010",
			EGRNEngine:          "tesseract",
			OCRPrep:             "basic",
			OCRLayout:           "auto",
			EGRNFallbackMode:    "needed",
			PaddleMaxSide:       2000,
			PassportMaxSide:     1600,
			OCRTimeout:          5 * time.Minute,
			MaxFileMB:           25,
			NameMaxDistance:     2,
			AddressMaxDistance:  2,
			RequireContactMatch: true,
			PassportField:       "UF_CRM_DEAL_1710909192664",
			EGRNField:           "UF_CRM_DEAL_1710908994638",
			CityField:           "UF_CRM_DEAL_1710915072604",
			StreetFields:        []string{"UF_CRM_DEAL_1710922081540", "UF_CRM_DEAL_1757500833801", "UF_CRM_DEAL_1757500727443"},
			DistrictFields:      []string{"UF_CRM_DEAL_1710915231307", "UF_CRM_DEAL_1757500128313", "UF_CRM_DEAL_1757500473249"},
			DistrictCities:      []string{"г. Нефтеюганск", "пгт Пойковский"},
			HouseField:          "UF_CRM_DEAL_1710915275637",
			FlatField:           "UF_CRM_DEAL_1710859378555",
		},
		Service: Service{
			Mode:                    ModeShadow,
			PollInterval:            30 * time.Second,
			CategoryID:              5,
			SourceStage:             "C5:NEW",
			Forms:                   DefaultForms(),
			ReviewStage:             "C5:UC_10SFAP",
			DocumentsStage:          "C5:UC_10SFAP",
			ReasonGroups:            DefaultReasonGroups(),
			ResidentEmailInterval:   24 * time.Hour,
			UnsupportedEmailDomains: []string{"gmail.com", "googlemail.com"},
			AccountField:            "UF_CRM_DEAL_1713849448639",
			LoginField:              "UF_CRM_DEAL_1713849273576",
			HousesFile:              "houses.yaml",
			TemplatesDir:            "templates",
			DBPath:                  "data/ipeye-access.db",
			HTTPAddr:                "127.0.0.1:8085",
			LogFile:                 "logs/ipeye-access.log",
			MaxAttempts:             8,
			RetryBaseDelay:          time.Minute,
			RetryMaxDelay:           30 * time.Minute,
			ActionTimeout:           2 * time.Minute,
		},
		Log: Log{Level: "info"},
	}
}

// Load читает .env (если есть), затем YAML-конфиг (если есть) и окружение.
// Переменные, уже заданные в окружении, имеют приоритет над .env.
// requireConfig=true — отсутствие YAML-файла считается ошибкой
// (когда путь указан явно флагом).
func Load(configPath, envPath string, requireConfig bool) (Config, error) {
	cfg := Default()

	if envPath != "" {
		if err := LoadDotEnv(envPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return cfg, fmt.Errorf("чтение %s: %w", envPath, err)
		}
	}

	if configPath != "" {
		data, err := os.ReadFile(configPath)
		switch {
		case err == nil:
			if err := yaml.Unmarshal(data, &cfg); err != nil {
				return cfg, fmt.Errorf("разбор %s: %w", configPath, err)
			}
		case errors.Is(err, fs.ErrNotExist) && !requireConfig:
			// Конфиг необязателен: работаем на значениях по умолчанию.
		default:
			return cfg, fmt.Errorf("чтение %s: %w", configPath, err)
		}
	}

	cfg.WebhookURL = strings.TrimSpace(os.Getenv(EnvWebhookURL))
	cfg.GatewayURL = strings.TrimSpace(os.Getenv(EnvBitrixGatewayURL))
	cfg.GatewayToken = strings.TrimSpace(os.Getenv(EnvBitrixGatewayToken))
	cfg.IPEYELogin = strings.TrimSpace(os.Getenv(EnvIPEYELogin))
	cfg.IPEYEPassword = os.Getenv(EnvIPEYEPassword)
	cfg.IPEYEGatewayURL = strings.TrimSpace(os.Getenv(EnvIPEYEGatewayURL))
	cfg.IPEYEGatewayToken = strings.TrimSpace(os.Getenv(EnvIPEYEGatewayToken))
	cfg.DocumentsURL = strings.TrimSpace(os.Getenv(EnvDocumentsURL))
	cfg.DocumentsPaddleURL = strings.TrimSpace(os.Getenv(EnvDocumentsPaddleURL))
	cfg.DocumentsToken = strings.TrimSpace(os.Getenv(EnvDocumentsToken))
	return cfg, cfg.Validate()
}

// ErrNoWebhook — не задан B24_WEBHOOK_URL (командам без портала, например
// report, это не мешает).
var ErrNoWebhook = fmt.Errorf("не задан %s: укажите его в окружении или в файле .env", EnvWebhookURL)

// ErrNoIPEYE — не заданы учётные данные ЛК IPEYE (нужны run и проверкам IPEYE).
var ErrNoIPEYE = fmt.Errorf("не заданы %s и %s: укажите их в окружении или в файле .env", EnvIPEYELogin, EnvIPEYEPassword)

// ErrNoGateway — не заданы адрес или токен шлюза для bitrix.mode: gateway.
var ErrNoGateway = fmt.Errorf("bitrix.mode gateway: не заданы %s и %s (окружение или .env)",
	EnvBitrixGatewayURL, EnvBitrixGatewayToken)

// RequireBitrix проверяет секреты выбранного источника данных Битрикс24:
// вебхук (direct) или адрес и токен шлюза (gateway). Значения в ошибку не попадают.
func (c Config) RequireBitrix(mode string) error {
	switch mode {
	case BitrixDirect:
		if c.WebhookURL == "" {
			return ErrNoWebhook
		}
	case BitrixGateway:
		if c.GatewayURL == "" || c.GatewayToken == "" {
			return ErrNoGateway
		}
	default:
		return fmt.Errorf("bitrix.mode: ожидается direct или gateway, получено %q", mode)
	}
	return nil
}

// ErrNoIPEYEGateway — не заданы адрес или токен шлюза для ipeye.mode: gateway.
var ErrNoIPEYEGateway = fmt.Errorf("ipeye.mode gateway: не заданы %s и %s (окружение или .env)",
	EnvIPEYEGatewayURL, EnvIPEYEGatewayToken)

// RequireIPEYEMode проверяет секреты выбранного источника ЛК IPEYE: учётную
// запись ЛК (direct) или адрес и токен шлюза (gateway). Значения в ошибку не попадают.
func (c Config) RequireIPEYEMode(mode string) error {
	switch mode {
	case IPEYEDirect:
		return c.RequireIPEYE()
	case IPEYEGateway:
		if c.IPEYEGatewayURL == "" || c.IPEYEGatewayToken == "" {
			return ErrNoIPEYEGateway
		}
		return nil
	}
	return fmt.Errorf("ipeye.mode: ожидается direct или gateway, получено %q", mode)
}

// ErrNoDocuments — не заданы адрес или токен сервиса documents для ocr_mode: documents.
var ErrNoDocuments = fmt.Errorf("documents.ocr_mode documents: не заданы %s и %s (окружение или .env)",
	EnvDocumentsURL, EnvDocumentsToken)

// RequireOCRMode проверяет настройки выбранного пути распознавания: для documents —
// адрес и токен сервиса, а при запасном PaddleOCR — ещё адрес его экземпляра.
// Значения в ошибку не попадают.
func (c Config) RequireOCRMode(mode string) error {
	switch mode {
	case OCRLegacy:
		return nil
	case OCRDocuments:
		if c.DocumentsURL == "" || c.DocumentsToken == "" {
			return ErrNoDocuments
		}
		if c.Documents.EGRNFallbackEngine == "paddle" && c.DocumentsPaddleURL == "" {
			return fmt.Errorf("documents.egrn_fallback_engine: paddle при ocr_mode documents требует %s", EnvDocumentsPaddleURL)
		}
		return nil
	}
	return fmt.Errorf("documents.ocr_mode: ожидается legacy или documents, получено %q", mode)
}

// RequireIPEYE — заданы ли учётные данные IPEYE. Значения в ошибку не попадают.
func (c Config) RequireIPEYE() error {
	if c.IPEYELogin == "" || c.IPEYEPassword == "" {
		return ErrNoIPEYE
	}
	return nil
}

// Validate проверяет обязательные параметры. Значение вебхука в текст ошибки не попадает.
// Отсутствие вебхука проверяется последним, чтобы остальные ошибки не терялись.
func (c Config) Validate() error {
	if err := c.validate(); err != nil {
		return err
	}
	return c.RequireBitrix(c.Bitrix.Mode)
}

func (c Config) validate() error {
	if c.Bitrix.RateLimitRPS <= 0 {
		return errors.New("bitrix.rate_limit_rps должен быть больше 0")
	}
	if c.Bitrix.Mode != BitrixDirect && c.Bitrix.Mode != BitrixGateway {
		return fmt.Errorf("bitrix.mode: ожидается direct или gateway, получено %q", c.Bitrix.Mode)
	}
	if c.Bitrix.GatewayTimeout <= 0 {
		return errors.New("bitrix.gateway_timeout должен быть больше 0")
	}
	if c.Bitrix.MaxAttempts < 1 {
		return errors.New("bitrix.max_attempts должен быть не меньше 1")
	}
	if c.Documents.OCRMode != OCRLegacy && c.Documents.OCRMode != OCRDocuments {
		return fmt.Errorf("documents.ocr_mode: ожидается legacy или documents, получено %q", c.Documents.OCRMode)
	}
	switch c.Documents.EGRNEngine {
	case "tesseract", "paddle":
	default:
		return fmt.Errorf("documents.egrn_engine: ожидается tesseract или paddle, получено %q", c.Documents.EGRNEngine)
	}
	switch c.Documents.OCRPrep {
	case "basic", "deskew", "norm", "adaptive":
	default:
		return fmt.Errorf("documents.ocr_prep: ожидается basic, deskew, norm или adaptive, получено %q", c.Documents.OCRPrep)
	}
	switch c.Documents.OCRLayout {
	case "auto", "rows":
	default:
		return fmt.Errorf("documents.ocr_layout: ожидается auto или rows, получено %q", c.Documents.OCRLayout)
	}
	switch c.Documents.EGRNFallbackEngine {
	case "":
	case "paddle":
		if c.Documents.EGRNEngine == "paddle" {
			return errors.New("documents.egrn_fallback_engine: paddle уже основной движок")
		}
		if c.Documents.PaddleURL == "" {
			return errors.New("documents.egrn_fallback_engine: paddle требует documents.paddle_url")
		}
	default:
		return fmt.Errorf("documents.egrn_fallback_engine: ожидается пусто или paddle, получено %q", c.Documents.EGRNFallbackEngine)
	}
	switch c.Documents.EGRNFallbackMode {
	case "needed", "all":
	default:
		return fmt.Errorf("documents.egrn_fallback_mode: ожидается needed или all, получено %q", c.Documents.EGRNFallbackMode)
	}
	if c.Documents.TesseractMaxSide < 0 || c.Documents.PaddleMaxSide < 0 || c.Documents.PassportMaxSide < 0 {
		return errors.New("documents: tesseract_max_side, paddle_max_side и passport_max_side не могут быть отрицательными")
	}
	if c.Documents.NameMaxDistance < 0 || c.Documents.AddressMaxDistance < 0 {
		return errors.New("documents: допуски name_max_distance и address_max_distance не могут быть отрицательными")
	}
	if c.Documents.MaxFileMB <= 0 {
		return errors.New("documents.max_file_mb должен быть больше 0")
	}
	if c.IPEYE.RateLimitRPS <= 0 || c.IPEYE.MaxAttempts < 1 {
		return errors.New("ipeye: rate_limit_rps > 0 и max_attempts >= 1")
	}
	if c.IPEYE.UserCheckInterval < time.Second || c.IPEYE.RemindAfter <= 0 || c.IPEYE.RemindEvery <= 0 || c.IPEYE.TodoDeadline <= 0 {
		return errors.New("ipeye: user_check_interval >= 1s, remind_after, remind_every и todo_deadline > 0")
	}
	if c.IPEYE.Mode != IPEYEDirect && c.IPEYE.Mode != IPEYEGateway {
		return fmt.Errorf("ipeye.mode: ожидается direct или gateway, получено %q", c.IPEYE.Mode)
	}
	if c.IPEYE.GatewayTimeout <= 0 {
		return errors.New("ipeye.gateway_timeout должен быть больше 0")
	}
	if c.IPEYE.CreateVia != CreateViaLK && c.IPEYE.CreateVia != CreateViaTodo {
		return fmt.Errorf("ipeye.create_via %q: ожидается %s или %s", c.IPEYE.CreateVia, CreateViaLK, CreateViaTodo)
	}
	switch strings.ToLower(c.Log.Level) {
	case "", "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log.level: неизвестный уровень %q", c.Log.Level)
	}
	return c.Service.validate()
}

func (s Service) validate() error {
	switch s.Mode {
	case ModeShadow, ModeLive:
	default:
		return fmt.Errorf("service.mode: ожидается shadow или live, получено %q", s.Mode)
	}
	if s.PollInterval < time.Second {
		return errors.New("service.poll_interval должен быть не меньше 1s")
	}
	if s.CategoryID < 0 {
		return errors.New("service.category_id не может быть отрицательным")
	}
	if s.SourceStage == "" || s.ReviewStage == "" || s.DocumentsStage == "" {
		return errors.New("service: нужно задать source_stage, review_stage и documents_stage")
	}
	if s.PassStage != "" || len(s.FormTitleContains) > 0 {
		return errors.New("service.pass_stage и service.form_title_contains заменены списком service.forms " +
			"(у каждой формы — title_contains и pass_stage), см. config.example.yaml")
	}
	if err := validateForms(s.Forms); err != nil {
		return err
	}
	if err := s.ReasonGroups.validate(); err != nil {
		return err
	}
	if s.MailSender != "" && (strings.Count(s.MailSender, "@") != 1 || strings.ContainsAny(s.MailSender, " 	,;<>")) {
		return errors.New("service.mail_sender: ожидается один адрес электронной почты")
	}
	if strings.ContainsAny(s.MailSenderName, "<>@\"\r\n") {
		return errors.New("service.mail_sender_name: имя без «<», «>», «@», кавычек и переводов строк")
	}
	if s.MailResponsibleID < 0 {
		return errors.New("service.mail_responsible_id не может быть отрицательным")
	}
	if s.ResidentEmailInterval < 0 {
		return errors.New("service.resident_email_interval не может быть отрицательным")
	}
	if s.AccountField == "" || s.HousesFile == "" || s.TemplatesDir == "" || s.DBPath == "" {
		return errors.New("service: нужно задать account_field, houses_file, templates_dir и db_path")
	}
	if s.MaxAttempts < 1 {
		return errors.New("service.max_attempts должен быть не меньше 1")
	}
	if s.RetryBaseDelay <= 0 || s.RetryMaxDelay < s.RetryBaseDelay {
		return errors.New("service: retry_base_delay > 0 и retry_max_delay >= retry_base_delay")
	}
	if s.ActionTimeout <= 0 {
		return errors.New("service.action_timeout должен быть больше 0")
	}
	return nil
}

func validateForms(forms []Form) error {
	if len(forms) == 0 {
		return errors.New("service.forms: нужна хотя бы одна форма")
	}
	ids := map[string]bool{}
	for i, f := range forms {
		switch {
		case strings.TrimSpace(f.ID) == "":
			return fmt.Errorf("service.forms[%d]: не задан id", i)
		case ids[f.ID]:
			return fmt.Errorf("service.forms: id %q повторяется", f.ID)
		case len(f.TitleContains) == 0:
			return fmt.Errorf("service.forms %q: нужна хотя бы одна подстрока title_contains", f.ID)
		case f.PassStage == "":
			return fmt.Errorf("service.forms %q: не задан pass_stage", f.ID)
		case strings.TrimSpace(f.ServiceName) == "":
			return fmt.Errorf("service.forms %q: не задано service_name (название услуги для писем)", f.ID)
		}
		ids[f.ID] = true
	}
	return nil
}

func (g ReasonGroups) validate() error {
	resident := map[string]bool{}
	for _, c := range g.Resident {
		resident[c] = true
	}
	for _, c := range g.Internal {
		if resident[c] {
			return fmt.Errorf("service.reason_groups: код %q и в resident, и в internal", c)
		}
	}
	return nil
}

// DefaultForms — формы воронки «КЛЮЧИ, ВИДЕО, СПРАВКИ», по которым выдаётся
// доступ IPEYE (шаг 7.5): постоянный доступ к архиву и фрагмент видеозаписи —
// жильцу в обоих случаях выдаётся постоянный аккаунт.
func DefaultForms() []Form {
	return []Form{
		{
			ID:            "ipeye_access",
			TitleContains: []string{"Заполнение CRM-формы", "IPEYE"},
			ServiceName:   "постоянный доступ к архиву видеозаписей глубиной до 7 суток через приложение IPEYE",
			PassStage:     "C5:FINAL_INVOICE",
		},
		{
			ID:            "video_fragment",
			TitleContains: []string{"Заполнение CRM-формы", "фрагмента видеозаписи"},
			ServiceName: "подготовка и отправка на e-mail заказанного фрагмента видеозаписи с одной камеры " +
				"из архива видеозаписей глубиной не более 7 суток",
			PassStage: "C5:FINAL_INVOICE",
			ArchiveNotice: "Обратите внимание: архив камер хранится 7 суток. Чем раньше вы пришлёте документы, " +
				"тем больше шансов, что нужная запись сохранится.",
		},
	}
}

// DefaultReasonGroups — разделение причин по решению владельца (шаг 7.5).
func DefaultReasonGroups() ReasonGroups {
	return ReasonGroups{
		Resident: []string{"passport_missing", "passport_not_recognized", "egrn_missing", "egrn_wrong_document",
			"egrn_owners_not_found", "egrn_address_not_found", "egrn_address_no_flat", "flat_unknown",
			"house_address_unknown", "owner_mismatch", "no_account", "egrn_address_not_served",
			"egrn_not_recognized", "passport_file_unsupported", "egrn_file_unsupported"},
		Internal: []string{"house_not_found", "house_no_cameras", "house_cameras_unverified", "house_no_ipeye_group",
			"house_no_ipeye_group_id", "house_ambiguous", "house_address_ambiguous", "house_no_login_prefix", "ipeye_group_empty",
			"owner_uncertain", "owner_initials_only", "owner_partial", "egrn_owner_legal", "egrn_owner_hidden",
			"passport_unsupported", "passport_error", "contact_no_name", "egrn_unsupported", "egrn_error",
			"form_address_incomplete", "address_mismatch", "no_contact",
			"no_email", "email_domain_unsupported", "check_failed", "ambiguous_action", "action_failed",
			// ФИО контакта ≠ паспорт — пока внутренняя (решение владельца, шаг 7.5).
			"contact_mismatch"},
	}
}

// LoadDotEnv читает файл формата KEY=VALUE и выставляет переменные окружения,
// которые ещё не заданы. Поддерживаются комментарии (#), префикс export
// и значения в кавычках.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	s := bufio.NewScanner(f)
	lineNo := 0
	for s.Scan() {
		lineNo++
		line := strings.TrimSpace(s.Text())
		if lineNo == 1 {
			line = strings.TrimPrefix(line, string(rune(0xFEFF))) // BOM от редакторов Windows
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			// Значение не выводим: строка может содержать секрет.
			return fmt.Errorf("строка %d: ожидается KEY=VALUE", lineNo)
		}
		key = strings.TrimSpace(key)
		value = unquote(strings.TrimSpace(value))
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("строка %d: %w", lineNo, err)
		}
	}
	return s.Err()
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
		return v[1 : len(v)-1]
	}
	return v
}
