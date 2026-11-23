package routeros

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"bitrix-auto/services/pc-admin/internal/domain"
)

// Минимальный клиент SCP (приёмник): забирает один файл с роутера по exec-каналу уже открытого SSH-соединения командой
// `scp -f <файл>`, без новых зависимостей и без SFTP. Протокол — классический SCP: приёмник подтверждает каждый шаг
// нулевым байтом, отправитель шлёт заголовок «C<режим> <размер> <имя>\n», затем ровно <размер> байт и нулевой байт.
// Серверная часть scp на RouterOS 6 и 7 и права, нужные для скачивания (ftp?), — проверить на тестовом роутере.

const scpMaxHeader = 512

// scpFetch забирает файл file (имя только из domain.OwnBackupFile) размером не больше max. Размер берётся из заголовка и
// сверяется до чтения тела: больше предела — отказ без скачивания.
func (c *Client) scpFetch(ctx context.Context, client *ssh.Client, file string, max int64) ([]byte, error) {
	if !domain.OwnBackupFile(file) {
		return nil, errors.New("имя файла не прошло проверку")
	}
	sess, err := client.NewSession()
	if err != nil {
		return nil, &FetchError{Unsupported: true, Err: err}
	}
	defer sess.Close()
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	stop := context.AfterFunc(fctx, func() { _ = sess.Close() })
	defer stop()

	in, err := sess.StdinPipe()
	if err != nil {
		return nil, &FetchError{Unsupported: true, Err: err}
	}
	outPipe, err := sess.StdoutPipe()
	if err != nil {
		return nil, &FetchError{Unsupported: true, Err: err}
	}
	if err := sess.Start("scp -f " + file); err != nil {
		return nil, &FetchError{Unsupported: true, Err: err}
	}
	out := bufio.NewReader(io.LimitReader(outPipe, max+scpMaxHeader+16))
	ack := func() error { _, err := in.Write([]byte{0}); return err }
	if err := ack(); err != nil {
		return nil, &FetchError{Unsupported: true, Err: err}
	}
	headerTimer := time.AfterFunc(c.cfg.ScpHeaderTimeout, func() { _ = sess.Close() })
	size, err := readSCPHeader(out)
	headerTimer.Stop()
	if err != nil {
		return nil, &FetchError{Unsupported: true, Err: err}
	}
	if size <= 0 || size > max {
		_, _ = in.Write(append([]byte{1}, "слишком большой файл\n"...))
		return nil, &FetchError{TooLarge: size > max, Unsupported: size <= 0}
	}
	if err := ack(); err != nil {
		return nil, &FetchError{Err: err}
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(out, body); err != nil {
		return nil, &FetchError{Err: err}
	}
	if status, err := out.ReadByte(); err != nil || status != 0 {
		return nil, &FetchError{Err: errors.New("завершение передачи не подтверждено")}
	}
	_ = ack()
	_ = in.Close()
	return body, nil
}

// readSCPHeader читает заголовок «C0644 <размер> <имя>». Байт 1 или 2 в начале — сообщение об ошибке отправителя.
func readSCPHeader(r *bufio.Reader) (int64, error) {
	b, err := r.ReadByte()
	if err != nil {
		return 0, err
	}
	if b == 1 || b == 2 {
		return 0, errors.New("scp: отправитель сообщил об ошибке")
	}
	if b != 'C' {
		return 0, errors.New("scp: неожиданный ответ")
	}
	line, err := r.ReadString('\n')
	if err != nil || len(line) > scpMaxHeader {
		return 0, errors.New("scp: заголовок не прочитан")
	}
	f := strings.Fields(line)
	if len(f) < 2 {
		return 0, errors.New("scp: заголовок не разобран")
	}
	n, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("scp: размер не разобран")
	}
	return n, nil
}
