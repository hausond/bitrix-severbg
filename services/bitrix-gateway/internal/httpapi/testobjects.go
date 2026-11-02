package httpapi

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
	"bitrix-auto/services/bitrix-gateway/internal/httpapi/gen"
	"bitrix-auto/services/bitrix-gateway/internal/store"
)

// Тестовые объекты (/v1/test/*): только при BITRIX_GW_TEST_OBJECTS=on, менять и
// удалять — только объекты из реестра шлюза. Данные и файлы files — только
// выдуманные; документы настоящих сделок шлюз копирует сам (copy_files) и только
// из сделок BITRIX_GW_TEST_SOURCE_DEALS. Имена и содержимое файлов не логируются.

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

// maxCopies — сколько копий файлов в одном запросе (как maxItems в контракте).
const maxCopies = 20

var (
	namePrefixRe = regexp.MustCompile(`^[a-z0-9-]{1,30}$`)
	extRe        = regexp.MustCompile(`^\.[a-z0-9]{1,5}$`)
)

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
	spec, err := s.testContactSpec(*c)
	if err != nil {
		return nil, err
	}
	return s.idempotent(ctx, domain.OpCreateTestContact, req.Params.IdempotencyKey, "test-contact", c,
		func(ctx context.Context) (jsonResponse, error) {
			if c.CopyNameFromDealId != nil {
				if err := s.copyContactName(ctx, *c.CopyNameFromDealId, &spec); err != nil {
					return jsonResponse{}, err
				}
			}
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

// testContactSpec проверяет тело тестового контакта: ФИО — либо выдуманное в
// запросе, либо копия с контакта сделки-источника (только BITRIX_GW_TEST_SOURCE_DEALS,
// иначе 403 до обращения к порталу).
func (s *Server) testContactSpec(c gen.TestContactCreate) (bitrix.ContactSpec, error) {
	nameMin := 1
	if c.CopyNameFromDealId != nil {
		if c.Name != nil || c.SecondName != nil || c.LastName != nil {
			return bitrix.ContactSpec{}, invalid("copy_name_from_deal_id: name, second_name и last_name не передаются")
		}
		if err := checkID("copy_name_from_deal_id", *c.CopyNameFromDealId); err != nil {
			return bitrix.ContactSpec{}, err
		}
		if !s.o.TestSourceDeals[*c.CopyNameFromDealId] {
			return bitrix.ContactSpec{}, &domain.GuardError{Reason: fmt.Sprintf("сделка %d не из списка "+
				"сделок-источников тестовых данных (BITRIX_GW_TEST_SOURCE_DEALS)", *c.CopyNameFromDealId)}
		}
		nameMin = 0
	}
	for _, f := range []struct {
		name, v  string
		min, max int
	}{{"name", deref(c.Name), nameMin, 100}, {"last_name", deref(c.LastName), nameMin, 100},
		{"second_name", deref(c.SecondName), 0, 100}, {"comment", deref(c.Comment), 0, 1000}} {
		if err := checkText(f.name, f.v, f.min, f.max); err != nil {
			return bitrix.ContactSpec{}, err
		}
	}
	spec := bitrix.ContactSpec{Name: deref(c.Name), SecondName: deref(c.SecondName), LastName: deref(c.LastName),
		Email: string(c.Email), Comment: deref(c.Comment)}
	if c.AssigneeId != nil {
		spec.AssignedByID = *c.AssigneeId
	}
	return spec, nil
}

// copyContactName берёт ФИО первого контакта сделки-источника. ФИО не логируется.
func (s *Server) copyContactName(ctx context.Context, dealID int64, spec *bitrix.ContactSpec) error {
	d, err := s.dealFor(ctx, dealID)
	if err != nil {
		return err
	}
	if len(d.ContactIDs) == 0 {
		return invalid(fmt.Sprintf("copy_name_from_deal_id: у сделки %d нет контакта", dealID))
	}
	src, err := s.contact(ctx, d.ContactIDs[0])
	if err != nil {
		return err
	}
	spec.Name, spec.SecondName, spec.LastName = src.Name, src.SecondName, src.LastName
	return nil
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
// только из реестра, файлы (выдуманные и копии из сделок-источников) — в файловые
// поля (одиночные или множественные по описанию полей портала).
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
	hasFiles := w.Files != nil && len(*w.Files) > 0
	hasCopies := w.CopyFiles != nil && len(*w.CopyFiles) > 0
	if !hasFiles && !hasCopies {
		return fields, nil
	}
	if hasCopies {
		// Сначала защита: ни одного скачивания, если хоть один источник не разрешён.
		if err := s.checkCopies(*w.CopyFiles); err != nil {
			return nil, err
		}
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
	uploads := map[string][]bitrix.UploadFile{}
	// Скачанные документы затираются, как только их base64 попал в поля.
	defer func() {
		for _, ups := range uploads {
			for _, u := range ups {
				clear(u.Data)
			}
		}
	}()
	if hasFiles {
		for code, files := range *w.Files {
			if !isFile[code] {
				return nil, invalid(fmt.Sprintf("files: %s — не файловое поле сделки", code))
			}
			for _, f := range files {
				data, err := base64.StdEncoding.DecodeString(f.ContentBase64)
				if err != nil || strings.TrimSpace(f.Name) == "" {
					return nil, invalid(fmt.Sprintf("files: %s: ожидаются имя и содержимое в base64", code))
				}
				uploads[code] = append(uploads[code], bitrix.UploadFile{Name: f.Name, Data: data})
			}
		}
	}
	if hasCopies {
		if err := s.copyFiles(ctx, *w.CopyFiles, isFile, uploads); err != nil {
			return nil, err
		}
	}
	for code, ups := range uploads {
		fields[code] = bitrix.FileFieldValue(ups, multiple[code])
	}
	return fields, nil
}

// checkCopies — поля в формате контракта и сделки-источники только из
// BITRIX_GW_TEST_SOURCE_DEALS (иначе 403 до обращения к порталу).
func (s *Server) checkCopies(copies []gen.TestFileCopy) error {
	if len(copies) > maxCopies {
		return invalid(fmt.Sprintf("copy_files: не больше %d", maxCopies))
	}
	for _, c := range copies {
		if !fieldRe.MatchString(c.Field) || (c.SourceField != nil && !fieldRe.MatchString(*c.SourceField)) {
			return invalid("copy_files: ожидается код поля UF_CRM_*")
		}
		if c.NamePrefix != nil && !namePrefixRe.MatchString(*c.NamePrefix) {
			return invalid("copy_files: name_prefix — 1–30 символов a-z, 0-9, «-»")
		}
		if err := checkID("copy_files.source_deal_id", c.SourceDealId); err != nil {
			return err
		}
		if !s.o.TestSourceDeals[c.SourceDealId] {
			return &domain.GuardError{Reason: fmt.Sprintf("сделка %d не из списка сделок-источников тестовых файлов "+
				"(BITRIX_GW_TEST_SOURCE_DEALS)", c.SourceDealId)}
		}
	}
	return nil
}

// copyFiles скачивает файлы полей сделок-источников и добавляет их к uploads под
// нейтральными именами <prefix>-<N>.<расширение>: исходные имена (в них бывают ФИО)
// не используются.
func (s *Server) copyFiles(ctx context.Context, copies []gen.TestFileCopy, isFile map[string]bool,
	uploads map[string][]bitrix.UploadFile) error {
	for _, c := range copies {
		if !isFile[c.Field] {
			return invalid(fmt.Sprintf("copy_files: %s — не файловое поле сделки", c.Field))
		}
		srcField := c.Field
		if c.SourceField != nil {
			srcField = *c.SourceField
		}
		prefix := "file"
		if c.NamePrefix != nil {
			prefix = *c.NamePrefix
		}
		src, err := s.dealFor(ctx, c.SourceDealId)
		if err != nil {
			return err
		}
		for _, ref := range bitrix.DealFiles(src, srcField) {
			f, err := s.o.Portal.DownloadFile(ctx, ref, s.o.MaxFileBytes)
			if err != nil {
				return err
			}
			name := prefix + "-" + itoa(len(uploads[c.Field])+1) + fileExt(f.Name, f.ContentType)
			uploads[c.Field] = append(uploads[c.Field], bitrix.UploadFile{Name: name, Data: f.Data})
		}
	}
	return nil
}

// fileExt — расширение файла по исходному имени (только само расширение) или по
// типу содержимого; неизвестное — .jpg (сканы документов жильцов — фото).
func fileExt(name, contentType string) string {
	if ext := strings.ToLower(filepath.Ext(name)); extRe.MatchString(ext) {
		return ext
	}
	switch ct, _, _ := strings.Cut(strings.ToLower(contentType), ";"); strings.TrimSpace(ct) {
	case "application/pdf":
		return ".pdf"
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/heic":
		return ".heic"
	}
	return ".jpg"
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
