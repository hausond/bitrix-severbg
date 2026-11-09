// Package onectest — поддельная обменка для тестов: читатель каталога без сети.
package onectest

import (
	"bytes"
	"context"
	"io"
	"sync"

	"bitrix-auto/services/pc-admin/internal/smbshare"
)

// Share — поддельная обменка: записи корня папки и ошибки, которые нужно вернуть.
type Share struct {
	mu      sync.Mutex
	entries []smbshare.Entry
	dialErr error
	listErr error
	dials   int
	lists   int
	last    smbshare.Params
	closed  int
	// DialGate — не nil: подключение ждёт закрытия канала.
	DialGate chan struct{}
}

// Set задаёт содержимое папки; ошибки сбрасываются.
func (s *Share) Set(entries ...smbshare.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries, s.dialErr, s.listErr = entries, nil, nil
}

// FailDial — подключение или вход завершаются ошибкой err.
func (s *Share) FailDial(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dialErr = err
}

// FailList — чтение каталога завершается ошибкой err.
func (s *Share) FailList(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listErr = err
}

// Dials — сколько раз открывали соединение.
func (s *Share) Dials() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dials
}

// Closed — сколько читателей закрыто.
func (s *Share) Closed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// LastParams — параметры последнего подключения.
func (s *Share) LastParams() smbshare.Params {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

// Dial — smbshare.Dialer.
func (s *Share) Dial(ctx context.Context, p smbshare.Params) (smbshare.Reader, error) {
	s.mu.Lock()
	gate := s.DialGate
	s.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dials++
	s.last = p
	if s.dialErr != nil {
		return nil, s.dialErr
	}
	return &reader{s: s}, nil
}

type reader struct{ s *Share }

func (r *reader) List(_ context.Context, _ string) ([]smbshare.Entry, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.lists++
	if r.s.listErr != nil {
		return nil, r.s.listErr
	}
	return append([]smbshare.Entry(nil), r.s.entries...), nil
}

func (r *reader) Stat(_ context.Context, name string) (smbshare.Entry, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	for _, e := range r.s.entries {
		if e.Name == name {
			return e, nil
		}
	}
	return smbshare.Entry{}, smbshare.ErrNotFound
}

func (r *reader) Open(_ context.Context, name string) (io.ReadCloser, error) {
	if _, err := r.Stat(context.Background(), name); err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(nil)), nil
}

func (r *reader) Close() error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.closed++
	return nil
}
