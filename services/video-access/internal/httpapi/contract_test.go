package httpapi_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// contract — api/video-access.v1.yaml для сверки ответов со схемами. Валидатор
// понимает то, что есть в контракте: $ref, allOf, type, required, properties,
// additionalProperties, items, maxItems, enum, pattern, minimum, maximum,
// format date-time и uuid.
type contract struct {
	doc map[string]any
}

func loadContract(t *testing.T) *contract {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "api", "video-access.v1.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return &contract{doc: doc}
}

// responseSchema — схема тела ответа status операции method path (путь — как в контракте).
func (c *contract) responseSchema(t *testing.T, method, path string, status int) (schema map[string]any, mediaType string) {
	t.Helper()
	op, ok := dig(c.doc, "paths", path, strings.ToLower(method)).(map[string]any)
	if !ok {
		t.Fatalf("в контракте нет %s %s", method, path)
	}
	resp, ok := dig(op, "responses", strconv.Itoa(status)).(map[string]any)
	if !ok {
		t.Fatalf("в контракте у %s %s нет ответа %d", method, path, status)
	}
	resp = c.resolve(resp)
	content, _ := resp["content"].(map[string]any)
	for mt, v := range content {
		s, _ := v.(map[string]any)["schema"].(map[string]any)
		return c.resolve(s), mt
	}
	return nil, ""
}

func (c *contract) resolve(s map[string]any) map[string]any {
	for s != nil {
		ref, ok := s["$ref"].(string)
		if !ok {
			return s
		}
		parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
		keys := make([]any, len(parts))
		for i, p := range parts {
			keys[i] = p
		}
		s, _ = dig(c.doc, keys...).(map[string]any)
	}
	return s
}

func dig(v any, keys ...any) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[fmt.Sprint(k)]
	}
	return v
}

// validate сверяет значение v (из encoding/json) со схемой; ошибки — с путём.
func (c *contract) validate(s map[string]any, v any, path string) []string {
	s = c.resolve(s)
	if _, ok := s["allOf"].([]any); ok {
		s = c.mergeAllOf(s)
	}
	var errs []string
	if enum, ok := s["enum"].([]any); ok && !inEnum(enum, v) {
		errs = append(errs, fmt.Sprintf("%s: %v не из %v", path, v, enum))
	}
	switch s["type"] {
	case "object":
		errs = append(errs, c.validateObject(s, v, path)...)
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return append(errs, path+": ожидался массив")
		}
		if maxItems, ok := s["maxItems"].(int); ok && len(arr) > maxItems {
			errs = append(errs, fmt.Sprintf("%s: больше %d элементов", path, maxItems))
		}
		items, _ := s["items"].(map[string]any)
		for i, it := range arr {
			errs = append(errs, c.validate(items, it, fmt.Sprintf("%s[%d]", path, i))...)
		}
	case "string":
		errs = append(errs, validateString(s, v, path)...)
	case "integer":
		n, ok := v.(float64)
		if !ok || n != float64(int64(n)) {
			return append(errs, path+": ожидалось целое")
		}
		if min, ok := s["minimum"].(int); ok && n < float64(min) {
			errs = append(errs, fmt.Sprintf("%s: меньше %d", path, min))
		}
		if max, ok := s["maximum"].(int); ok && n > float64(max) {
			errs = append(errs, fmt.Sprintf("%s: больше %d", path, max))
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			errs = append(errs, path+": ожидалось boolean")
		}
	}
	return errs
}

func (c *contract) validateObject(s map[string]any, v any, path string) []string {
	obj, ok := v.(map[string]any)
	if !ok {
		return []string{path + ": ожидался объект"}
	}
	var errs []string
	for _, r := range asSlice(s["required"]) {
		if _, ok := obj[r.(string)]; !ok {
			errs = append(errs, fmt.Sprintf("%s: нет обязательного поля %s", path, r))
		}
	}
	props, _ := s["properties"].(map[string]any)
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if ps, ok := props[k].(map[string]any); ok {
			errs = append(errs, c.validate(ps, obj[k], path+"."+k)...)
			continue
		}
		switch ap := s["additionalProperties"].(type) {
		case map[string]any:
			errs = append(errs, c.validate(ap, obj[k], path+"."+k)...)
		case bool:
			if !ap {
				errs = append(errs, fmt.Sprintf("%s: лишнее поле %s", path, k))
			}
		default:
			errs = append(errs, fmt.Sprintf("%s: поле %s не описано в контракте", path, k))
		}
	}
	return errs
}

// mergeAllOf сливает части allOf объекта в одну схему: свойства и обязательные поля.
func (c *contract) mergeAllOf(s map[string]any) map[string]any {
	props := map[string]any{}
	var required []any
	for _, sub := range asSlice(s["allOf"]) {
		part := c.resolve(sub.(map[string]any))
		if p, ok := part["properties"].(map[string]any); ok {
			for k, v := range p {
				props[k] = v
			}
		}
		required = append(required, asSlice(part["required"])...)
	}
	return map[string]any{"type": "object", "properties": props, "required": required}
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validateString(s map[string]any, v any, path string) []string {
	str, ok := v.(string)
	if !ok {
		return []string{path + ": ожидалась строка"}
	}
	var errs []string
	if p, ok := s["pattern"].(string); ok && !regexp.MustCompile(p).MatchString(str) {
		errs = append(errs, fmt.Sprintf("%s: %q не по шаблону %s", path, str, p))
	}
	switch s["format"] {
	case "date-time":
		ts, err := time.Parse(time.RFC3339, str)
		if err != nil || !strings.HasSuffix(str, "Z") || ts.Location() != time.UTC {
			errs = append(errs, fmt.Sprintf("%s: %q — не RFC 3339 UTC", path, str))
		}
	case "uuid":
		if !uuidRe.MatchString(str) {
			errs = append(errs, fmt.Sprintf("%s: %q — не UUID", path, str))
		}
	}
	return errs
}

func inEnum(enum []any, v any) bool {
	for _, e := range enum {
		if fmt.Sprint(e) == fmt.Sprint(v) {
			return true
		}
	}
	return false
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// checkResponse сверяет ответ со схемой контракта.
func (c *contract) checkResponse(t *testing.T, method, path string, status int, contentType string, body []byte) {
	t.Helper()
	schema, mt := c.responseSchema(t, method, path, status)
	if !strings.HasPrefix(contentType, mt) {
		t.Errorf("%s %s %d: Content-Type %q, по контракту %q", method, path, status, contentType, mt)
	}
	if mt == "text/plain" {
		return
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%s %s %d: тело не JSON: %v", method, path, status, err)
	}
	if errs := c.validate(schema, v, "$"); len(errs) > 0 {
		t.Errorf("%s %s %d: ответ не по контракту:\n%s", method, path, status, strings.Join(errs, "\n"))
	}
}

// Валидатор сам должен ловить отклонения, иначе проверки ответов ничего не стоят.
func TestContractValidator_CatchesErrors(t *testing.T) {
	c := loadContract(t)
	schema, _ := c.responseSchema(t, "GET", "/v1/requests/{deal_id}", 200)
	bad := map[string]any{
		"deal_id": 9001.0, "form_id": "ipeye_access", "status": "unknown", "mode": "shadow", "reasons": []any{"Bad Code"},
		"attempts": 0.0, "created_at": "2026-10-30 09:00", "updated_at": "2026-10-30T09:00:00Z", "email": "x",
	}
	errs := strings.Join(c.validate(schema, bad, "$"), "\n")
	for _, want := range []string{"нет обязательного поля journal", "$.status", "$.reasons[0]", "$.created_at", "поле email"} {
		if !strings.Contains(errs, want) {
			t.Errorf("валидатор не заметил %q:\n%s", want, errs)
		}
	}
}
