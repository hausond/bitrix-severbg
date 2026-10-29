package httpapi

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
	"bitrix-auto/services/bitrix-gateway/internal/httpapi/gen"
	"bitrix-auto/services/bitrix-gateway/internal/store"
)

// Тестовые объекты (/v1/test/*): только при BITRIX_GW_TEST_OBJECTS=on, менять и
// удалять — только объекты из реестра шлюза. Данные — только выдуманные.

// allowTest — защита /v1/test/*; kind/id — объект из пути (0 — создание).
func (s *Server) allowTest(ctx context.Context, kind string, id int64) error {
	registered := true
	if id != 0 {
		if err := checkID(kind+"_id", id); err != nil {
			return err
		}
		var err error
		if registered, err = s.o.Store.IsTestObject(ctx, kind, id); err != nil {
			return err
		}
	}
	return policy(ctx).AllowTestObjects(s.o.TestObjects, registered)
}

func (s *Server) register(ctx context.Context, kind string, id int64) error {
	caller, _ := bearer.CallerFromContext(ctx)
	if err := s.o.Store.AddTestObject(ctx, kind, id, caller); err != nil {
		// Объект в портале уже создан: без записи в реестре его не удалить через шлюз.
		s.log.ErrorContext(ctx, "тестовый объект создан, но не занесён в реестр", "kind", kind, "id", id)
		return err
	}
	return nil
}

func testObject(kind gen.TestObjectKind, id int64) gen.TestObject {
	return gen.TestObject{Kind: kind, Id: id}
}

// CreateTestContact создаёт тестовый контакт и заносит его в реестр.
func (s *Server) CreateTestContact(ctx context.Context, req gen.CreateTestContactRequestObject) (gen.CreateTestContactResponseObject, error) {
	c := req.Body
	if c == nil {
		return nil, invalid("нет тела запроса")
	}
	if err := s.allowTest(ctx, store.KindContact, 0); err != nil {
		return nil, err
	}
	for _, f := range []struct {
		name, v  string
		min, max int
	}{{"name", c.Name, 1, 100}, {"last_name", c.LastName, 1, 100}, {"second_name", deref(c.SecondName), 0, 100},
		{"comment", deref(c.Comment), 0, 1000}} {
		if err := checkText(f.name, f.v, f.min, f.max); err != nil {
			return nil, err
		}
	}
	spec := bitrix.ContactSpec{Name: c.Name, SecondName: deref(c.SecondName), LastName: c.LastName,
		Email: string(c.Email), Comment: deref(c.Comment)}
	if c.AssigneeId != nil {
		spec.AssignedByID = *c.AssigneeId
	}
	return s.idempotent(ctx, domain.OpCreateTestContact, req.Params.IdempotencyKey, "test-contact", c,
		func(ctx context.Context) (jsonResponse, error) {
			id, err := s.o.Portal.CreateContact(ctx, spec)
			if err != nil {
				return jsonResponse{}, err
			}
			if err := s.register(ctx, store.KindContact, id); err != nil {
				return jsonResponse{}, err
			}
			return newJSON(http.StatusCreated, testObject(gen.TestObjectKindContact, id))
		})
}

// UpdateTestContact заменяет email тестового контакта.
func (s *Server) UpdateTestContact(ctx context.Context, req gen.UpdateTestContactRequestObject) (gen.UpdateTestContactResponseObject, error) {
	if req.Body == nil {
		return nil, invalid("нет тела запроса")
	}
	if err := s.allowTest(ctx, store.KindContact, req.ContactId); err != nil {
		return nil, err
	}
	return s.idempotent(ctx, domain.OpUpdateTestContact, req.Params.IdempotencyKey, "contact:"+itoa(req.ContactId), req.Body,
		func(ctx context.Context) (jsonResponse, error) {
			c, err := s.contact(ctx, req.ContactId)
			if err != nil {
				return jsonResponse{}, err
			}
			if err := s.o.Portal.SetContactEmail(ctx, c.ID, string(req.Body.Email), c.Emails); err != nil {
				return jsonResponse{}, err
			}
			return ok(testObject(gen.TestObjectKindContact, c.ID))
		})
}

// DeleteTestContact удаляет тестовый контакт и помечает его удалённым в реестре.
func (s *Server) DeleteTestContact(ctx context.Context, req gen.DeleteTestContactRequestObject) (gen.DeleteTestContactResponseObject, error) {
	if err := s.allowTest(ctx, store.KindContact, req.ContactId); err != nil {
		return nil, err
	}
	return s.idempotent(ctx, domain.OpDeleteTestContact, req.Params.IdempotencyKey, "contact:"+itoa(req.ContactId), nil,
		func(ctx context.Context) (jsonResponse, error) {
			if err := s.o.Portal.DeleteContact(ctx, req.ContactId); err != nil {
				return jsonResponse{}, err
			}
			if err := s.o.Store.MarkTestObjectDeleted(ctx, store.KindContact, req.ContactId); err != nil {
				return jsonResponse{}, err
			}
			return newJSON(http.StatusNoContent, nil)
		})
}

// CreateTestDeal создаёт тестовую сделку в тестовой воронке и заносит её в реестр.
func (s *Server) CreateTestDeal(ctx context.Context, req gen.CreateTestDealRequestObject) (gen.CreateTestDealResponseObject, error) {
	if req.Body == nil {
		return nil, invalid("нет тела запроса")
	}
	if err := s.allowTest(ctx, store.KindDeal, 0); err != nil {
		return nil, err
	}
	return s.idempotent(ctx, domain.OpCreateTestDeal, req.Params.IdempotencyKey, "test-deal", req.Body,
		func(ctx context.Context) (jsonResponse, error) {
			fields, err := s.testDealFields(ctx, *req.Body)
			if err != nil {
				return jsonResponse{}, err
			}
			id, err := s.o.Portal.CreateDeal(ctx, s.o.TestCategoryID, fields)
			if err != nil {
				return jsonResponse{}, err
			}
			if err := s.register(ctx, store.KindDeal, id); err != nil {
				return jsonResponse{}, err
			}
			return newJSON(http.StatusCreated, testObject(gen.TestObjectKindDeal, id))
		})
}

// UpdateTestDeal меняет поля тестовой сделки.
func (s *Server) UpdateTestDeal(ctx context.Context, req gen.UpdateTestDealRequestObject) (gen.UpdateTestDealResponseObject, error) {
	if req.Body == nil {
		return nil, invalid("нет тела запроса")
	}
	if err := s.allowTest(ctx, store.KindDeal, req.DealId); err != nil {
		return nil, err
	}
	return s.idempotent(ctx, domain.OpUpdateTestDeal, req.Params.IdempotencyKey, dealTarget(req.DealId), req.Body,
		func(ctx context.Context) (jsonResponse, error) {
			fields, err := s.testDealFields(ctx, *req.Body)
			if err != nil {
				return jsonResponse{}, err
			}
			if err := s.o.Portal.UpdateDeal(ctx, req.DealId, fields); err != nil {
				return jsonResponse{}, err
			}
			return ok(testObject(gen.TestObjectKindDeal, req.DealId))
		})
}

// DeleteTestDeal удаляет тестовую сделку и помечает её удалённой в реестре.
func (s *Server) DeleteTestDeal(ctx context.Context, req gen.DeleteTestDealRequestObject) (gen.DeleteTestDealResponseObject, error) {
	if err := s.allowTest(ctx, store.KindDeal, req.DealId); err != nil {
		return nil, err
	}
	return s.idempotent(ctx, domain.OpDeleteTestDeal, req.Params.IdempotencyKey, dealTarget(req.DealId), nil,
		func(ctx context.Context) (jsonResponse, error) {
			if err := s.o.Portal.DeleteDeal(ctx, req.DealId); err != nil {
				return jsonResponse{}, err
			}
			if err := s.o.Store.MarkTestObjectDeleted(ctx, store.KindDeal, req.DealId); err != nil {
				return jsonResponse{}, err
			}
			return newJSON(http.StatusNoContent, nil)
		})
}

// testDealFields собирает поля тестовой сделки: воронку задаёт шлюз, контакты —
// только из реестра, файлы — в файловые поля (одиночные или множественные по
// описанию полей портала).
func (s *Server) testDealFields(ctx context.Context, w gen.TestDealWrite) (map[string]any, error) {
	fields := make(map[string]any, len(w.Fields))
	for k, v := range w.Fields {
		switch strings.ToLower(k) {
		case "categoryid", "category_id":
			return nil, invalid("fields: воронку тестовой сделки задаёт шлюз")
		case "contactids", "contactid", "contact_id":
			if err := s.checkTestContacts(ctx, v); err != nil {
				return nil, err
			}
		}
		fields[k] = v
	}
	if w.Files == nil || len(*w.Files) == 0 {
		return fields, nil
	}
	meta, err := s.o.Portal.DealFields(ctx)
	if err != nil {
		return nil, err
	}
	multiple := map[string]bool{}
	isFile := map[string]bool{}
	for _, f := range meta {
		isFile[f.Code] = f.Type == "file"
		multiple[f.Code] = f.IsMultiple
	}
	for code, files := range *w.Files {
		if !isFile[code] {
			return nil, invalid(fmt.Sprintf("files: %s — не файловое поле сделки", code))
		}
		uploads := make([]bitrix.UploadFile, 0, len(files))
		for _, f := range files {
			data, err := base64.StdEncoding.DecodeString(f.ContentBase64)
			if err != nil || strings.TrimSpace(f.Name) == "" {
				return nil, invalid(fmt.Sprintf("files: %s: ожидаются имя и содержимое в base64", code))
			}
			uploads = append(uploads, bitrix.UploadFile{Name: f.Name, Data: data})
		}
		fields[code] = bitrix.FileFieldValue(uploads, multiple[code])
	}
	return fields, nil
}

// checkTestContacts — контакты тестовой сделки только из реестра.
func (s *Server) checkTestContacts(ctx context.Context, v any) error {
	var ids []any
	switch x := v.(type) {
	case []any:
		ids = x
	default:
		ids = []any{x}
	}
	for _, raw := range ids {
		n, isNum := raw.(float64)
		if !isNum || n < 1 || n != float64(int64(n)) {
			return invalid("fields: контакты — массив id")
		}
		registered, err := s.o.Store.IsTestObject(ctx, store.KindContact, int64(n))
		if err != nil {
			return err
		}
		if !registered {
			return &domain.GuardError{Reason: fmt.Sprintf("контакт %d не из реестра тестовых объектов", int64(n))}
		}
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
