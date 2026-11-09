// Package smbshare — чтение каталога обменки по SMB (шаг 10.16a, контроль версий 1С).
//
// Интерфейс Reader содержит только читающие методы: списка, сведений о файле и открытия на чтение. Записи,
// переименования и удаления на обменке в сервисе нет, и тест следит, чтобы они не появились.
package smbshare

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	smb2 "github.com/hirochachacha/go-smb2"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Ошибки чтения обменки. Текст ошибок не содержит ни имени пользователя, ни пароля.
var (
	// ErrUnreachable — сервер не отвечает, соединение оборвано или истёк срок.
	ErrUnreachable = errors.New("обменка недоступна")
	// ErrAuth — учётная запись не принята или у неё нет доступа к ресурсу.
	ErrAuth = errors.New("учётная запись не принята обменкой")
	// ErrNotFound — путь или общий ресурс не найден.
	ErrNotFound = errors.New("путь на обменке не найден")
)

// Entry — запись каталога обменки.
type Entry struct {
	Name    string
	IsDir   bool
	Size    int64
	ModTime time.Time
}

// Reader — чтение обменки. Пути — относительно общего ресурса, разделитель «/».
type Reader interface {
	// List — записи каталога dir (пустая строка — корень ресурса), без «.» и «..».
	List(ctx context.Context, dir string) ([]Entry, error)
	// Stat — сведения о файле или каталоге.
	Stat(ctx context.Context, name string) (Entry, error)
	// Open — открыть файл на чтение.
	Open(ctx context.Context, name string) (io.ReadCloser, error)
	// Close — закрыть сеанс.
	Close() error
}

// Params — подключение к обменке.
type Params struct {
	// Host — имя или адрес сервера, можно с портом; без порта — 445.
	Host string
	// Share — имя общего ресурса.
	Share string
	User  domain.Secret
	// Password — Secret: в журнал и ошибки не попадает.
	Password domain.Secret
	// Domain — домен учётной записи; пусто — локальная учётная запись сервера.
	Domain string
	// Timeout — срок соединения и каждой операции.
	Timeout time.Duration
}

// Dialer открывает читателя обменки (в тестах подменяется).
type Dialer func(ctx context.Context, p Params) (Reader, error)

// Коды NTSTATUS, по которым ответ сервера считается отказом учётной записи или «не найдено».
const (
	stAccessDenied     = 0xC0000022
	stObjectNameNF     = 0xC0000034
	stObjectPathNF     = 0xC000003A
	stNoSuchFile       = 0xC000000F
	stLogonFailure     = 0xC000006D
	stWrongPassword    = 0xC000006A
	stAccountRestrict  = 0xC000006E
	stInvalidLogonHrs  = 0xC000006F
	stInvalidWorkstn   = 0xC0000070
	stPasswordExpired  = 0xC0000071
	stAccountDisabled  = 0xC0000072
	stPasswordMustChg  = 0xC0000224
	stAccountLockedOut = 0xC0000234
	stBadNetworkName   = 0xC00000CC
	stNoSuchUser       = 0xC0000064
)

// Dial — настоящая реализация на go-smb2: одно соединение, один сеанс, один общий ресурс.
func Dial(ctx context.Context, p Params) (Reader, error) {
	if p.Timeout <= 0 {
		return nil, errors.New("smbshare: не задан срок операций")
	}
	addr := p.Host
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(p.Host, "445")
	}
	dctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrUnreachable, netKind(err))
	}
	d := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: p.User.Reveal(), Password: p.Password.Reveal(), Domain: p.Domain}}
	sess, err := d.DialContext(dctx, conn)
	if err != nil {
		_ = conn.Close()
		return nil, classify(err)
	}
	share, err := sess.WithContext(dctx).Mount(p.Share)
	if err != nil {
		_ = sess.Logoff()
		return nil, classify(err)
	}
	return &reader{sess: sess, share: share, timeout: p.Timeout}, nil
}

type reader struct {
	sess    *smb2.Session
	share   *smb2.Share
	timeout time.Duration
}

// opCtx — контекст операции с общим сроком; share.WithContext привязывает к нему запросы к серверу.
func (r *reader) opCtx(ctx context.Context) (*smb2.Share, context.CancelFunc) {
	cctx, cancel := context.WithTimeout(ctx, r.timeout)
	return r.share.WithContext(cctx), cancel
}

func smbPath(p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	p = strings.Trim(p, "/")
	return strings.ReplaceAll(p, "/", `\`)
}

func (r *reader) List(ctx context.Context, dir string) ([]Entry, error) {
	sh, cancel := r.opCtx(ctx)
	defer cancel()
	infos, err := sh.ReadDir(smbPath(dir))
	if err != nil {
		return nil, classify(err)
	}
	out := make([]Entry, 0, len(infos))
	for _, fi := range infos {
		if n := fi.Name(); n == "." || n == ".." {
			continue
		}
		out = append(out, Entry{Name: fi.Name(), IsDir: fi.IsDir(), Size: fi.Size(), ModTime: fi.ModTime()})
	}
	return out, nil
}

func (r *reader) Stat(ctx context.Context, name string) (Entry, error) {
	sh, cancel := r.opCtx(ctx)
	defer cancel()
	fi, err := sh.Stat(smbPath(name))
	if err != nil {
		return Entry{}, classify(err)
	}
	return Entry{Name: fi.Name(), IsDir: fi.IsDir(), Size: fi.Size(), ModTime: fi.ModTime()}, nil
}

// Open открывает файл только на чтение (os.O_RDONLY). Файл привязан к ctx вызывающего и на всё время чтения: общий срок
// операции здесь не накладывается (большие файлы читаются дольше), срок ставит вызывающий. Отмена контекста при возврате
// из Open недопустима — все последующие чтения упали бы с «context canceled».
func (r *reader) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	f, err := r.share.WithContext(ctx).Open(smbPath(name))
	if err != nil {
		return nil, classify(err)
	}
	return f, nil
}

func (r *reader) Close() error {
	_ = r.share.Umount()
	return r.sess.Logoff()
}

// classify сводит ошибку go-smb2 к ErrAuth, ErrNotFound или ErrUnreachable; остальное — ErrUnreachable (повтор с паузой
// безопасен, а при отказе учётной записи повторять нельзя: он опознаётся по кодам NTSTATUS явно).
func classify(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrAuth) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnreachable) {
		return err
	}
	var re *smb2.ResponseError
	if errors.As(err, &re) {
		switch re.Code {
		case stLogonFailure, stWrongPassword, stAccountRestrict, stInvalidLogonHrs, stInvalidWorkstn, stPasswordExpired,
			stAccountDisabled, stPasswordMustChg, stAccountLockedOut, stNoSuchUser, stAccessDenied:
			return fmt.Errorf("%w: код 0x%08X", ErrAuth, re.Code)
		case stObjectNameNF, stObjectPathNF, stNoSuchFile, stBadNetworkName:
			return fmt.Errorf("%w: код 0x%08X", ErrNotFound, re.Code)
		}
		return fmt.Errorf("%w: код 0x%08X", ErrUnreachable, re.Code)
	}
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w", ErrNotFound)
	}
	return fmt.Errorf("%w: %s", ErrUnreachable, netKind(err))
}

// netKind — короткое описание сбоя сети без деталей ответа сервера.
func netKind(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "истёк срок"
	case errors.Is(err, context.Canceled):
		return "отменено"
	case errors.As(err, &ne) && ne.Timeout():
		return "истёк срок"
	}
	return "сбой соединения"
}
