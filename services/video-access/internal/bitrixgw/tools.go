package bitrixgw

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	bgw "bitrix-auto/clients/go/bitrix-gateway"

	"bitrix-auto/services/video-access/internal/domain/bitrix"
)

// Методы диагностики (video-access-tools): воронки, дела сделки и тестовые
// объекты шлюза (testdeals). Рабочий цикл ими не пользуется.

// ListCategories возвращает воронки сделок, разрешённые политикой вызывающего.
func (c *Client) ListCategories(ctx context.Context) ([]bitrix.Category, error) {
	var page bgw.CategoryList
	err := c.read(ctx, "listCategories", func(ctx context.Context) (*http.Response, error) {
		return c.api.ListCategories(ctx, &bgw.ListCategoriesParams{})
	}, &page)
	if err != nil {
		return nil, err
	}
	out := make([]bitrix.Category, 0, len(page.Items))
	for _, k := range page.Items {
		out = append(out, bitrix.Category{ID: k.Id, Name: k.Name, Sort: k.Sort, IsDefault: k.IsDefault})
	}
	return out, nil
}

// ListDealActivities возвращает все дела сделки (письма, комментарии, дела).
// Тема и текст — ПДн (в письме о доступе — пароль): не выводить без обезличивания.
func (c *Client) ListDealActivities(ctx context.Context, dealID int64) ([]bitrix.DealActivity, error) {
	limit := pageSize
	params := bgw.ListDealActivitiesParams{Limit: &limit}
	var out []bitrix.DealActivity
	for {
		var page bgw.ActivityList
		err := c.read(ctx, "listDealActivities", func(ctx context.Context) (*http.Response, error) {
			return c.api.ListDealActivities(ctx, dealID, &params)
		}, &page)
		if err != nil {
			return nil, err
		}
		for _, a := range page.Items {
			out = append(out, bitrix.DealActivity{ID: a.Id, TypeID: int64(a.TypeId), ProviderID: deref(a.ProviderId),
				Direction: direction(a.Direction), Completed: a.Completed, Subject: deref(a.Subject),
				Description: deref(a.Description), From: deref(a.From), FromRaw: deref(a.FromRaw), To: deref(a.To),
				Created: portalTime(a.CreatedAt)})
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return out, nil
		}
		params.Cursor = page.NextCursor
	}
}

func direction(d *bgw.ActivityDirection) int64 {
	if d == nil {
		return 0
	}
	return map[bgw.ActivityDirection]int64{bgw.Incoming: 1, bgw.Outgoing: bitrix.ActivityDirectionOut}[*d]
}

// TestContact — тестовый контакт. ФИО — выдуманное или (CopyNameFromDealID) копия
// ФИО контакта сделки из BITRIX_GW_TEST_SOURCE_DEALS: её берёт сам шлюз, через
// video-access ФИО не проходит. Email и комментарий — выдуманные.
type TestContact struct {
	Name, SecondName, LastName string
	CopyNameFromDealID         int64
	Email                      string
	Comment                    string
	AssigneeID                 int64
}

// TestFile — выдуманный файл файлового UF-поля тестовой сделки (синтетика с
// пометкой «ТЕСТ»). Data не копируется.
type TestFile struct {
	Name string
	Data []byte
}

// TestFileCopy — копия файлов поля сделки-источника в поле тестовой сделки. Файлы
// копирует сам шлюз и только из сделок своего списка BITRIX_GW_TEST_SOURCE_DEALS
// (другая — 403): документы через video-access не проходят.
type TestFileCopy struct {
	Field        string // файловое поле тестовой сделки
	SourceDealID int64
	SourceField  string // пусто — то же, что Field
	NamePrefix   string // начало нейтрального имени файла; пусто — file
}

// CreateTestContact создаёт тестовый контакт (шлюз заносит его в свой реестр).
func (c *Client) CreateTestContact(ctx context.Context, s TestContact) (int64, error) {
	body := bgw.TestContactCreate{Email: bgwEmail(s.Email)}
	if s.CopyNameFromDealID > 0 {
		body.CopyNameFromDealId = &s.CopyNameFromDealID
	}
	for _, f := range []struct {
		dst **string
		v   string
	}{{&body.Name, s.Name}, {&body.SecondName, s.SecondName}, {&body.LastName, s.LastName}} {
		if f.v != "" {
			v := f.v
			*f.dst = &v
		}
	}
	if s.Comment != "" {
		body.Comment = &s.Comment
	}
	if s.AssigneeID > 0 {
		body.AssigneeId = &s.AssigneeID
	}
	key := testKey("test-contact", 0, "create", body)
	var out bgw.TestObject
	err := c.write(ctx, "createTestContact", func(ctx context.Context) (*http.Response, error) {
		return c.api.CreateTestContact(ctx, &bgw.CreateTestContactParams{IdempotencyKey: key}, body)
	}, &out)
	return out.Id, err
}

// SetTestContactEmail заменяет email тестового контакта (первое значение — новый
// адрес, остальные удаляются).
func (c *Client) SetTestContactEmail(ctx context.Context, id int64, email string) error {
	body := bgw.TestContactUpdate{Email: bgwEmail(email)}
	key := testKey("test-contact", id, "set-email", body)
	return c.write(ctx, "updateTestContact", func(ctx context.Context) (*http.Response, error) {
		return c.api.UpdateTestContact(ctx, id, &bgw.UpdateTestContactParams{IdempotencyKey: key}, body)
	}, &bgw.TestObject{})
}

// DeleteTestContact удаляет тестовый контакт из реестра шлюза.
func (c *Client) DeleteTestContact(ctx context.Context, id int64) error {
	key := testKey("test-contact", id, "delete", nil)
	return c.write(ctx, "deleteTestContact", func(ctx context.Context) (*http.Response, error) {
		return c.api.DeleteTestContact(ctx, id, &bgw.DeleteTestContactParams{IdempotencyKey: key})
	}, nil)
}

// CreateTestDeal создаёт тестовую сделку в тестовой воронке шлюза.
func (c *Client) CreateTestDeal(ctx context.Context, fields map[string]any, copies []TestFileCopy, files map[string][]TestFile) (int64, error) {
	body := dealWrite(fields, copies, files)
	key := testKey("test-deal", 0, "create", body)
	var out bgw.TestObject
	err := c.write(ctx, "createTestDeal", func(ctx context.Context) (*http.Response, error) {
		return c.api.CreateTestDeal(ctx, &bgw.CreateTestDealParams{IdempotencyKey: key}, body)
	}, &out)
	return out.Id, err
}

// UpdateTestDeal меняет поля и файлы тестовой сделки из реестра шлюза.
func (c *Client) UpdateTestDeal(ctx context.Context, id int64, fields map[string]any, copies []TestFileCopy, files map[string][]TestFile) error {
	body := dealWrite(fields, copies, files)
	key := testKey("test-deal", id, "update", body)
	return c.write(ctx, "updateTestDeal", func(ctx context.Context) (*http.Response, error) {
		return c.api.UpdateTestDeal(ctx, id, &bgw.UpdateTestDealParams{IdempotencyKey: key}, body)
	}, &bgw.TestObject{})
}

// DeleteTestDeal удаляет тестовую сделку из реестра шлюза.
func (c *Client) DeleteTestDeal(ctx context.Context, id int64) error {
	key := testKey("test-deal", id, "delete", nil)
	return c.write(ctx, "deleteTestDeal", func(ctx context.Context) (*http.Response, error) {
		return c.api.DeleteTestDeal(ctx, id, &bgw.DeleteTestDealParams{IdempotencyKey: key})
	}, nil)
}

func dealWrite(fields map[string]any, copies []TestFileCopy, files map[string][]TestFile) bgw.TestDealWrite {
	body := bgw.TestDealWrite{Fields: fields}
	if body.Fields == nil {
		body.Fields = map[string]any{}
	}
	if len(files) > 0 {
		up := make(map[string][]bgw.UploadFile, len(files))
		for code, fs := range files {
			for _, f := range fs {
				up[code] = append(up[code], bgw.UploadFile{Name: f.Name, ContentBase64: base64.StdEncoding.EncodeToString(f.Data)})
			}
		}
		body.Files = &up
	}
	if len(copies) > 0 {
		out := make([]bgw.TestFileCopy, 0, len(copies))
		for _, cp := range copies {
			item := bgw.TestFileCopy{Field: cp.Field, SourceDealId: cp.SourceDealID}
			if cp.SourceField != "" {
				item.SourceField = &cp.SourceField
			}
			if cp.NamePrefix != "" {
				item.NamePrefix = &cp.NamePrefix
			}
			out = append(out, item)
		}
		body.CopyFiles = &out
	}
	return body
}

// testKey — <caller>:<объект>:<id>:<действие>:h<отпечаток тела>: повтор того же
// запроса вернёт сохранённый ответ шлюза, а не создаст второй объект.
func testKey(entity string, id int64, action string, body any) string {
	key := Caller + ":" + entity + ":" + strconv.FormatInt(id, 10) + ":" + strings.TrimSpace(action)
	if body == nil {
		return key
	}
	raw, _ := json.Marshal(body)
	sum := sha256.Sum256(raw)
	return key + ":h" + hex.EncodeToString(sum[:8])
}
