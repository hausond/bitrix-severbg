package app

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/config"
	"bitrix-auto/services/billing/internal/domain"
	"bitrix-auto/services/billing/internal/provider"
	"bitrix-auto/services/billing/internal/store"
)

type integration struct {
	account  domain.Account
	balance  func(context.Context) (domain.Balance, error)
	services func(context.Context) ([]domain.Service, error)
}

func integrations(cfg config.Sync, client *http.Client) []integration {
	var result []integration
	if c := cfg.Regru; c != nil {
		api := provider.Regru{HTTP: client, BaseURL: c.URL, Username: c.Username, Password: c.Password}
		result = append(result, integration{
			account: domain.Account{Provider: "regru", ExternalID: c.ID, Name: "Рег.ру"},
			balance: api.FetchBalance, services: api.FetchServices,
		})
	}
	if c := cfg.Mango; c != nil {
		api := provider.Mango{HTTP: client, BaseURL: c.URL, APIKey: c.APIKey, APISalt: c.APISalt, Location: c.Location}
		result = append(result, integration{
			account: domain.Account{Provider: "mango_office", ExternalID: c.ID, Name: "MANGO OFFICE"},
			balance: api.FetchBalance,
		})
	}
	if c := cfg.UIS; c != nil {
		api := provider.UIS{HTTP: client, URL: c.URL, Token: c.Token, AccountID: c.ID, Currency: c.Currency}
		fetch := api.FetchBalance
		if c.SnapshotDir != "" {
			fetch = (provider.UISSnapshot{Dir: c.SnapshotDir, AccountID: c.ID}).FetchBalance
		}
		result = append(result, integration{
			account: domain.Account{Provider: "uis", ExternalID: c.ID, Name: "UIS"},
			balance: fetch,
		})
	}
	if c := cfg.IPEYE; c != nil {
		api := provider.IPEYE{HTTP: client, URL: c.URL, Token: c.Token}
		result = append(result, integration{
			account: domain.Account{Provider: "ipeye", ExternalID: c.ID, Name: "IPEYE"},
			balance: api.FetchBalance,
		})
	}
	return result
}

func startSync(ctx context.Context, cfg config.Sync, db *store.Store, log *slog.Logger) func() {
	ctx, cancel := context.WithCancel(ctx)
	client := &http.Client{Timeout: cfg.HTTPTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	var workers sync.WaitGroup
	for _, p := range integrations(cfg, client) {
		workers.Add(1)
		go func(p integration) {
			defer workers.Done()
			p.run(ctx, cfg.Interval, db, log)
		}(p)
	}
	return func() {
		cancel()
		workers.Wait()
	}
}

func (p integration) run(ctx context.Context, interval time.Duration, db *store.Store, log *slog.Logger) {
	for ctx.Err() == nil {
		p.refresh(ctx, db, log)
		timer := time.NewTimer(interval)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
	}
}

func (p integration) refresh(ctx context.Context, db *store.Store, log *slog.Logger) {
	ctx = reqid.WithID(ctx, reqid.New())
	if err := p.refreshBalance(ctx, db); err != nil && ctx.Err() == nil {
		p.logFailure(ctx, log, "balance", err)
	}
	if p.services != nil && ctx.Err() == nil {
		if err := p.refreshServices(ctx, db); err != nil && ctx.Err() == nil {
			p.logFailure(ctx, log, "services", err)
		}
	}
}

func (p integration) refreshBalance(ctx context.Context, db *store.Store) error {
	balance, err := p.balance(ctx)
	if err != nil {
		return err
	}
	if p.account.Provider == "ipeye" {
		account := p.account
		account.Observation = balance.Observation
		account.Balance = &balance
		return db.SaveIPEYEBalance(ctx, account)
	}
	account := p.observedAccount()
	if balance.Observation.ObservedAt.IsZero() {
		balance.Observation = account.Observation
	} else {
		account.Observation = balance.Observation
	}
	account.Balance = &balance
	return db.Save(ctx, []store.AccountData{{Account: account}})
}

func (p integration) refreshServices(ctx context.Context, db *store.Store) error {
	services, err := p.services(ctx)
	if err != nil {
		return err
	}
	return db.Save(ctx, []store.AccountData{{Account: p.observedAccount(), Services: services}})
}

func (p integration) observedAccount() domain.Account {
	account := p.account
	account.Observation = domain.Observation{Source: store.ProviderSource, ObservedAt: time.Now().UTC()}
	return account
}

func (p integration) logFailure(ctx context.Context, log *slog.Logger, operation string, err error) {
	log.WarnContext(ctx, "не удалось обновить данные биллинга", "request_id", reqid.FromContext(ctx),
		"provider", p.account.Provider, "operation", operation, "error", err.Error())
}
