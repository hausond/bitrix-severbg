package bitrix

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const signedToken = "signedfiletoken987"

// fileDeal — сделка с файловым полем в формате портала: urlMachine с токеном
// вебхука в пути и подписью в query (токен вычищается в Client.call).
func fileDeal(base string) Deal {
	um := base + "/rest/1/***/crm.controller.item.getFile/?token=" + signedToken
	raw := `[{"id":35729,"url":"/bitrix/services/main/ajax.php?action=x","urlMachine":"` + strings.ReplaceAll(um, "/", `\/`) + `"}]`
	return Deal{ID: 9001, Fields: map[string]json.RawMessage{"UF_CRM_FILE": json.RawMessage(raw)}}
}

func TestDealFiles(t *testing.T) {
	d := fileDeal("https://example.bitrix24.ru")
	files := DealFiles(d, "UF_CRM_FILE")
	if len(files) != 1 || files[0].ID != 35729 || files[0].Field != "UF_CRM_FILE" {
		t.Fatalf("файлы: %+v", files)
	}
	if strings.Contains(files[0].String(), signedToken) {
		t.Fatal("подпись файла попала в String()")
	}
	// Одиночный объект и пустые значения.
	d.Fields["ONE"] = json.RawMessage(`{"id":"7","urlMachine":"https://x/rest/1/***/crm.controller.item.getFile/?token=a"}`)
	d.Fields["EMPTY"] = json.RawMessage(`false`)
	if got := DealFiles(d, "ONE"); len(got) != 1 || got[0].ID != 7 {
		t.Fatalf("одиночный файл: %+v", got)
	}
	if got := DealFiles(d, "EMPTY"); got != nil {
		t.Fatalf("пустое поле: %+v", got)
	}
}

// filePortal — мок портала, отдающий файл через crm.controller.item.getFile.
func filePortal(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *Client) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL+"/rest/1/"+testSecret+"/", testOptions())
	if err != nil {
		t.Fatal(err)
	}
	return srv, c
}

func TestDownloadFileRebuildsURLFromWebhook(t *testing.T) {
	var gotPath, gotToken, gotMethod string
	srv, c := filePortal(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotToken, gotMethod = r.URL.Path, r.URL.Query().Get("token"), r.Method
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Content-Disposition", `attachment; filename="scan.jpg"`)
		w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 1, 2, 3})
	})
	ref := DealFiles(fileDeal(srv.URL), "UF_CRM_FILE")[0]
	f, err := c.DownloadFile(context.Background(), ref, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodGet || gotPath != "/rest/1/"+testSecret+"/crm.controller.item.getFile/" || gotToken != signedToken {
		t.Fatalf("запрос: %s %s token=%q", gotMethod, gotPath, gotToken)
	}
	if len(f.Data) != 7 || f.Name != "scan.jpg" || f.Ext() != ".jpg" || f.Ref.ID != 35729 {
		t.Fatalf("файл: %+v", f)
	}
}

func TestDownloadFileFollowsRedirectToStorage(t *testing.T) {
	var srvURL string
	srv, c := filePortal(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/storage/") {
			w.Write([]byte("%PDF-1.4 ..."))
			return
		}
		http.Redirect(w, r, srvURL+"/storage/abc?sig=1", http.StatusFound)
	})
	srvURL = srv.URL
	f, err := c.DownloadFile(context.Background(), DealFiles(fileDeal(srv.URL), "UF_CRM_FILE")[0], 1<<20)
	if err != nil || !strings.HasPrefix(string(f.Data), "%PDF") {
		t.Fatalf("переадресация на хранилище: %v %q", err, f.Data)
	}
}

func TestDownloadFileBlocksRedirectToRESTMethod(t *testing.T) {
	var srvURL string
	srv, c := filePortal(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "crm.deal.delete") {
			t.Error("переадресация на изменяющий метод ушла в сеть")
		}
		http.Redirect(w, r, srvURL+"/rest/1/"+testSecret+"/crm.deal.delete.json?id=1", http.StatusFound)
	})
	srvURL = srv.URL
	_, err := c.DownloadFile(context.Background(), DealFiles(fileDeal(srv.URL), "UF_CRM_FILE")[0], 1<<20)
	if !errors.Is(err, ErrMethodNotAllowed) {
		t.Fatalf("ожидалась ErrMethodNotAllowed, получено %v", err)
	}
}

func TestGuardTransportDownloadOnlyGET(t *testing.T) {
	g := &guardTransport{next: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("не должно вызываться")
	})}
	ctx := context.WithValue(context.Background(), downloadKey{}, true)
	req := httptest.NewRequest(http.MethodPost, "https://example.bitrix24.ru/rest/1/x/crm.controller.item.getFile/", nil).WithContext(ctx)
	if _, err := g.RoundTrip(req); !errors.Is(err, ErrMethodNotAllowed) {
		t.Fatalf("POST при скачивании должен блокироваться: %v", err)
	}
	// Метод скачивания вне контекста скачивания (через Client.call / SDK) — запрещён.
	req = httptest.NewRequest(http.MethodPost, "https://example.bitrix24.ru/rest/1/x/crm.controller.item.getFile.json", nil)
	if _, err := g.RoundTrip(req); !errors.Is(err, ErrMethodNotAllowed) {
		t.Fatalf("getFile через call должен блокироваться: %v", err)
	}
}

func TestDownloadFileErrorsDoNotLeakSecrets(t *testing.T) {
	srv, c := filePortal(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"ERROR_FILE","error_description":"bad token=`+signedToken+` at /rest/1/`+testSecret+`/"}`)
	})
	_, err := c.DownloadFile(context.Background(), DealFiles(fileDeal(srv.URL), "UF_CRM_FILE")[0], 1<<20)
	if err == nil {
		t.Fatal("ожидалась ошибка")
	}
	if strings.Contains(err.Error(), testSecret) || strings.Contains(err.Error(), signedToken) {
		t.Fatalf("секрет в тексте ошибки: %s", err)
	}

	// Сетевая ошибка: *url.Error содержит URL — в тексте его быть не должно.
	url := srv.URL
	srv.Close()
	_, err = c.DownloadFile(context.Background(), DealFiles(fileDeal(url), "UF_CRM_FILE")[0], 1<<20)
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("ожидалась ErrTransport, получено %v", err)
	}
	if strings.Contains(err.Error(), testSecret) || strings.Contains(err.Error(), signedToken) {
		t.Fatalf("секрет в тексте сетевой ошибки: %s", err)
	}
}

func TestDownloadFileTooLarge(t *testing.T) {
	srv, c := filePortal(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, 2048))
	})
	_, err := c.DownloadFile(context.Background(), DealFiles(fileDeal(srv.URL), "UF_CRM_FILE")[0], 1024)
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("ожидалась ErrFileTooLarge, получено %v", err)
	}
}

func TestDownloadFileIdleTimeoutRetries(t *testing.T) {
	calls := 0
	srv, _ := filePortal(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte("\x89PNG"))
		if calls == 1 {
			w.(http.Flusher).Flush()
			<-r.Context().Done() // «замирание» канала: тело не дописывается
			return
		}
		w.Write([]byte("rest"))
	})
	opts := testOptions()
	opts.DownloadIdleTimeout = 100 * time.Millisecond
	c, err := New(srv.URL+"/rest/1/"+testSecret+"/", opts)
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.DownloadFile(context.Background(), DealFiles(fileDeal(srv.URL), "UF_CRM_FILE")[0], 1<<20)
	if err != nil || string(f.Data) != "\x89PNGrest" || calls != 2 {
		t.Fatalf("ожидался успешный повтор после простоя: err=%v data=%q calls=%d", err, f.Data, calls)
	}
}
