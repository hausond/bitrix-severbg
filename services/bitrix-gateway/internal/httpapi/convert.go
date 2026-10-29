package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"bitrix-auto/services/bitrix-gateway/internal/bitrix"
	"bitrix-auto/services/bitrix-gateway/internal/domain"
	"bitrix-auto/services/bitrix-gateway/internal/httpapi/gen"
)

// portalZone — часовой пояс портала: фильтры по времени уходят в нём (стандарт §4.6).
var portalZone = time.FixedZone("MSK", 3*60*60)

// parsePortalTime разбирает время портала (RFC 3339 со смещением) в UTC.
func parsePortalTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, fmt.Errorf("время %q: ожидается RFC 3339", s)
	}
	return t.UTC(), nil
}

// toDeal — сделка в формате контракта. sel — коды полей для fields (nil — все).
// Значения файловых полей заменяются списком [{"id": …}] без ссылок с подписью;
// те же файлы — в files.
func toDeal(d bitrix.Deal, sel map[string]bool) (gen.Deal, error) {
	created, err := parsePortalTime(d.CreatedTime)
	if err != nil {
		return gen.Deal{}, fmt.Errorf("сделка %d: createdTime: %w", d.ID, err)
	}
	out := gen.Deal{
		Id: d.ID, Title: d.Title, CategoryId: d.CategoryID, StageId: d.StageID, CreatedAt: created,
		ContactIds: append([]int64{}, d.ContactIDs...), Files: []gen.FileRef{}, Fields: map[string]any{},
	}
	if d.AssignedByID > 0 {
		id := d.AssignedByID
		out.AssigneeId = &id
	}
	if d.MovedTime != "" {
		moved, err := parsePortalTime(d.MovedTime)
		if err != nil {
			return gen.Deal{}, fmt.Errorf("сделка %d: movedTime: %w", d.ID, err)
		}
		out.MovedAt = &moved
	}
	for code, raw := range d.Fields {
		if sel != nil && !sel[code] {
			continue
		}
		if !bitrix.IsFileValue(raw) {
			out.Fields[code] = raw
			continue
		}
		refs := []map[string]int64{}
		for _, f := range bitrix.DealFiles(d, code) {
			refs = append(refs, map[string]int64{"id": f.ID})
			out.Files = append(out.Files, gen.FileRef{Id: f.ID, Field: code})
		}
		out.Fields[code] = refs
	}
	sort.Slice(out.Files, func(i, j int) bool {
		if out.Files[i].Field != out.Files[j].Field {
			return out.Files[i].Field < out.Files[j].Field
		}
		return out.Files[i].Id < out.Files[j].Id
	})
	return out, nil
}

func toActivity(a bitrix.Activity) (gen.Activity, error) {
	created, err := parsePortalTime(a.Created)
	if err != nil {
		return gen.Activity{}, fmt.Errorf("дело %d: CREATED: %w", a.ID, err)
	}
	out := gen.Activity{Id: a.ID, DealId: a.OwnerID, TypeId: int(a.TypeID), Completed: a.Completed, CreatedAt: created,
		ProviderId: optString(a.ProviderID), Subject: optString(a.Subject), Description: optString(a.Description),
		From: optString(a.From), FromRaw: optString(a.FromRaw), AuthorId: optInt(a.AuthorID),
		AssigneeId: optInt(a.ResponsibleID)}
	switch a.Direction {
	case bitrix.ActivityDirectionIn:
		d := gen.Incoming
		out.Direction = &d
	case bitrix.ActivityDirectionOut:
		d := gen.Outgoing
		out.Direction = &d
	}
	if t, ok := map[int64]gen.ActivityDescriptionType{1: gen.Text, 2: gen.Bbcode, 3: gen.Html}[a.DescriptionType]; ok {
		out.DescriptionType = &t
	}
	if len(a.To) > 0 {
		to := append([]string{}, a.To...)
		out.To = &to
	}
	return out, nil
}

func toContact(c bitrix.Contact) gen.Contact {
	return gen.Contact{Id: c.ID, Name: optString(c.Name), SecondName: optString(c.SecondName),
		LastName: optString(c.LastName), Emails: toMultifields(c.Emails), Phones: toMultifields(c.Phones)}
}

func toMultifields(in []bitrix.Multifield) []gen.Multifield {
	out := make([]gen.Multifield, 0, len(in))
	for _, m := range in {
		out = append(out, gen.Multifield{Id: m.ID, Value: m.Value, ValueType: optString(m.ValueType)})
	}
	return out
}

func toUser(u bitrix.User) gen.User {
	return gen.User{Id: u.ID, Name: optString(u.Name), SecondName: optString(u.SecondName),
		LastName: optString(u.LastName), Email: optString(u.Email)}
}

func toStage(s bitrix.Stage) gen.Stage {
	return gen.Stage{StageId: s.StatusID, Name: s.Name, Sort: s.Sort, CategoryId: s.CategoryID,
		Semantics: gen.StageSemantics(domain.StageSemantics(s.Semantics))}
}

func toFieldMeta(f bitrix.FieldMeta) gen.FieldMeta {
	out := gen.FieldMeta{Code: f.Code, UpperName: f.UpperName, Type: f.Type, Title: f.Title,
		ListLabel: optString(f.ListLabel), FormLabel: optString(f.FormLabel), IsMultiple: f.IsMultiple,
		IsRequired: f.IsRequired, IsReadOnly: f.IsReadOnly, StatusType: optString(f.StatusType)}
	if len(f.Items) > 0 {
		items := make(map[string]string, len(f.Items))
		for k, v := range f.Items {
			items[k] = v
		}
		out.Items = &items
	}
	return out
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func optInt(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

// cursorToken — непрозрачный курсор: позиция в списке портала.
type cursorToken struct {
	Start int `json:"s"`
	Skip  int `json:"k,omitempty"`
}

func encodeCursor(c *bitrix.Cursor) *string {
	if c == nil {
		return nil
	}
	b, _ := json.Marshal(cursorToken{Start: c.Start, Skip: c.Skip})
	s := base64.RawURLEncoding.EncodeToString(b)
	return &s
}

func decodeCursor(s *string) (bitrix.Cursor, error) {
	if s == nil || *s == "" {
		return bitrix.Cursor{}, nil
	}
	if len(*s) > 500 {
		return bitrix.Cursor{}, invalid("cursor: слишком длинный")
	}
	b, err := base64.RawURLEncoding.DecodeString(*s)
	var t cursorToken
	if err != nil || json.Unmarshal(b, &t) != nil || t.Start < 0 || t.Skip < 0 || t.Skip > 500 {
		return bitrix.Cursor{}, invalid("cursor: неверный курсор (берите next_cursor предыдущей страницы)")
	}
	return bitrix.Cursor{Start: t.Start, Skip: t.Skip}, nil
}

// pageLimit — размер страницы: по умолчанию 50, от 1 до 500.
func pageLimit(l *int) (int, error) {
	if l == nil {
		return 50, nil
	}
	if *l < 1 || *l > 500 {
		return 0, invalid("limit: ожидается число от 1 до 500")
	}
	return *l, nil
}
