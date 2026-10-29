// Package bitrixtest — мок портала Битрикс24 на httptest для тестов шлюза: ответы
// в формате облака (ошибки — JSON с error и error_description), учёт вызовов по
// методам. Данные в тестах — только выдуманные.
package bitrixtest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Token — токен вебхука мока (выдуманный, со словом example).
const Token = "exampletoken0001"

// Handler отвечает на n-й вызов метода (с 1) с параметрами params.
type Handler func(n int, params map[string]any) (status int, body string)

// Call — запрос к моку.
type Call struct {
	Method string
	Params map[string]any
}

// Server — мок портала. Методы без обработчика отвечают ERROR_METHOD_NOT_FOUND.
type Server struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	calls    []Call
	handlers map[string]Handler
	// Files — ответы скачивания crm.controller.item.getFile по query token.
	files map[string][]byte
}

// NewServer запускает мок; останавливается в t.Cleanup.
func NewServer(t *testing.T) *Server {
	t.Helper()
	s := &Server{t: t, handlers: map[string]Handler{}, files: map[string][]byte{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

// WebhookURL — URL вебхука мока.
func (s *Server) WebhookURL() string { return s.srv.URL + "/rest/1/" + Token + "/" }

// URL — адрес мока.
func (s *Server) URL() string { return s.srv.URL }

// On задаёт обработчик метода.
func (s *Server) On(method string, h Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[method] = h
}

// OnJSON — фиксированный ответ 200 {"result": result} на метод.
func (s *Server) OnJSON(method, result string) {
	s.On(method, func(int, map[string]any) (int, string) { return http.StatusOK, `{"result":` + result + `}` })
}

// File задаёт содержимое файла, отдаваемого по подписи token.
func (s *Server) File(token string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[token] = data
}

// Calls — вызовы метода (пусто — все вызовы).
func (s *Server) Calls(method string) []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Call
	for _, c := range s.calls {
		if method == "" || c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/rest/1/"+Token+"/") {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"INVALID_CREDENTIALS","error_description":"bad webhook"}`)
		return
	}
	method := strings.TrimSuffix(strings.TrimSuffix(r.URL.Path, "/"), ".json")
	method = method[strings.LastIndex(method, "/")+1:]
	if strings.EqualFold(method, "crm.controller.item.getFile") {
		s.serveFile(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var params map[string]any
	if len(body) > 0 {
		if err := json.Unmarshal(body, &params); err != nil {
			s.t.Errorf("тело запроса к порталу не JSON: %v", err)
		}
	}
	s.mu.Lock()
	s.calls = append(s.calls, Call{Method: method, Params: params})
	n := 0
	for _, c := range s.calls {
		if c.Method == method {
			n++
		}
	}
	h := s.handlers[method]
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if h == nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"ERROR_METHOD_NOT_FOUND","error_description":"Method not found!"}`)
		return
	}
	status, resp := h(n, params)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, resp)
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.calls = append(s.calls, Call{Method: "crm.controller.item.getFile"})
	data, ok := s.files[r.URL.Query().Get("token")]
	s.mu.Unlock()
	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"NOT_FOUND","error_description":"file not found"}`)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Disposition", `attachment; filename="example-scan.jpg"`)
	_, _ = w.Write(data)
}

// FileValue — значение файлового поля в ответе портала: файл id с подписью token
// (urlMachine содержит токен вебхука — как у живого портала).
func (s *Server) FileValue(id int64, token string) string {
	return `{"id":` + itoa(id) + `,"url":"/bitrix/show/` + itoa(id) + `","urlMachine":"` + s.WebhookURL() +
		`crm.controller.item.getFile/?token=` + token + `"}`
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
