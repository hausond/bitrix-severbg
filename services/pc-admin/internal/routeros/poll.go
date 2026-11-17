package routeros

import (
	"context"
	"errors"
	"time"

	"golang.org/x/crypto/ssh"
)

// Опрос по расписанию (шаг 10.18c): один SSH-сеанс выполняет все профили, которым подошло время. Лёгкий профиль — то же,
// что Collect (сведения о роутере, DHCP, ARP, хосты моста, соседи); тяжёлый добавляет разделы данных (как Refresh);
// профиль конфигурации — экспорт `/export hide-sensitive`. Команды те же, что у ручного сбора, и только читают.

// PollRequest — какие профили выполнить в сеансе. Лёгкий профиль входит всегда.
type PollRequest struct {
	Sections bool
	Config   bool
}

// ConfigResult — итог снятия конфигурации в сеансе опроса. ErrorCode не пуст — экспорт не удался (роутер при этом
// отвечает и вход состоялся); Text пуст.
type ConfigResult struct {
	Text      string
	ErrorCode string
}

// PollResult — итог сеанса опроса.
type PollResult struct {
	CollectResult
	// Config — итог снятия конфигурации; nil — профиль не запрашивался (или сеанс до него не дошёл).
	Config *ConfigResult
}

// Poller выполняет сеанс опроса. Реализация — Client. Ошибка подключения, входа или сведений о роутере — error, как у
// Collect; отказ экспорта конфигурации — в PollResult.Config, а не error.
type Poller interface {
	Poll(ctx context.Context, t Target, req PollRequest) (PollResult, error)
}

var _ Poller = (*Client)(nil)

// Poll — один вход и все запрошенные профили в одном сеансе. Срок — как у сбора (с разделами — как у обновления), плюс
// срок экспорта, если запрошена конфигурация.
func (c *Client) Poll(ctx context.Context, t Target, req PollRequest) (PollResult, error) {
	var (
		cfg   *ConfigResult
		extra time.Duration
	)
	if req.Config {
		extra = c.cfg.ExportTimeout + c.cfg.DialTimeout
	}
	res, err := c.collectWith(ctx, t, req.Sections, extra, func(ctx context.Context, client *ssh.Client, out *CollectResult) {
		if !req.Config {
			return
		}
		cfg = &ConfigResult{}
		text, err := c.exportText(ctx, client, out.Info.Version)
		if err == nil {
			cfg.Text = text
			return
		}
		var re *Error
		if errors.As(err, &re) {
			cfg.ErrorCode = string(re.Code)
		} else {
			cfg.ErrorCode = string(CodeCommandFailed)
		}
	})
	return PollResult{CollectResult: res, Config: cfg}, err
}
