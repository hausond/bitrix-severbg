package httpapi

import (
	"context"
	"errors"
	"strconv"

	"bitrix-auto/services/billing/internal/domain"
	"bitrix-auto/services/billing/internal/httpapi/gen"
)

var errPagination = errors.New("некорректный курсор или размер страницы")

// ListAccounts читает страницу аккаунтов с балансами и сроками.
func (s *server) ListAccounts(ctx context.Context, r gen.ListAccountsRequestObject) (gen.ListAccountsResponseObject, error) {
	items, next, err := readPage(ctx, r.Params.Limit, r.Params.Cursor, s.reader.ListAccounts, mapAccount)
	if err != nil {
		return nil, err
	}
	return gen.ListAccounts200JSONResponse{Items: items, NextCursor: next}, nil
}

// ListInvoices читает страницу счетов.
func (s *server) ListInvoices(ctx context.Context, r gen.ListInvoicesRequestObject) (gen.ListInvoicesResponseObject, error) {
	items, next, err := readPage(ctx, r.Params.Limit, r.Params.Cursor, s.reader.ListInvoices, mapInvoice)
	if err != nil {
		return nil, err
	}
	return gen.ListInvoices200JSONResponse{Items: items, NextCursor: next}, nil
}

// ListOperations читает страницу денежных операций.
func (s *server) ListOperations(ctx context.Context, r gen.ListOperationsRequestObject) (gen.ListOperationsResponseObject, error) {
	items, next, err := readPage(ctx, r.Params.Limit, r.Params.Cursor, s.reader.ListOperations, mapOperation)
	if err != nil {
		return nil, err
	}
	return gen.ListOperations200JSONResponse{Items: items, NextCursor: next}, nil
}

// ListServices читает страницу услуг из последних успешных списков Рег.ру.
func (s *server) ListServices(ctx context.Context, r gen.ListServicesRequestObject) (gen.ListServicesResponseObject, error) {
	items, next, err := readPage(ctx, r.Params.Limit, r.Params.Cursor, s.reader.ListServices, mapService)
	if err != nil {
		return nil, err
	}
	return gen.ListServices200JSONResponse{Items: items, NextCursor: next}, nil
}

func mapService(s domain.Service) (gen.Service, int64, error) {
	return gen.Service{Id: s.ID, AccountId: s.AccountID, ServiceId: s.ServiceID, ServiceType: s.Type,
		DomainName: s.DomainName, ExpirationDate: s.ExpirationDate, Observation: mapObservation(s.Observation)}, s.ID, nil
}

func readPage[T, U any](ctx context.Context, limit *int, cursor *string,
	list func(context.Context, int64, int) ([]T, error), convert func(T) (U, int64, error),
) ([]U, *string, error) {
	size, after, err := pagination(limit, cursor)
	if err != nil {
		return nil, nil, err
	}
	items, err := list(ctx, after, size+1)
	if err != nil {
		return nil, nil, err
	}
	hasNext := len(items) > size
	if hasNext {
		items = items[:size]
	}
	page := make([]U, 0, len(items))
	var lastID int64
	for _, item := range items {
		result, id, err := convert(item)
		if err != nil {
			return nil, nil, err
		}
		page = append(page, result)
		lastID = id
	}
	if hasNext {
		next := strconv.FormatInt(lastID, 10)
		return page, &next, nil
	}
	return page, nil, nil
}

func pagination(limit *int, cursor *string) (int, int64, error) {
	size := 50
	if limit != nil {
		size = *limit
	}
	if size < 1 || size > 500 {
		return 0, 0, errPagination
	}
	var after int64
	if cursor != nil {
		var err error
		after, err = strconv.ParseInt(*cursor, 10, 64)
		if err != nil || after <= 0 || strconv.FormatInt(after, 10) != *cursor {
			return 0, 0, errPagination
		}
	}
	return size, after, nil
}

func (s *server) ListSubscriptions(ctx context.Context, r gen.ListSubscriptionsRequestObject) (gen.ListSubscriptionsResponseObject, error) {
	items, next, err := readPage(ctx, r.Params.Limit, r.Params.Cursor, s.reader.ListSubscriptions, mapSubscription)
	if err != nil {
		return nil, err
	}
	return gen.ListSubscriptions200JSONResponse{Items: items, NextCursor: next}, nil
}

func mapSubscription(s domain.Subscription) (gen.Subscription, int64, error) {
	return gen.Subscription{Id: s.ID, AccountId: s.AccountID, Name: s.Name, PaidThroughDate: s.PaidThroughDate,
		NextChargeDate: s.NextChargeDate, Observation: mapObservation(s.Observation)}, s.ID, nil
}

func mapAccount(a domain.Account) (gen.Account, int64, error) {
	result := gen.Account{Id: a.ID, ExternalId: a.ExternalID, Provider: gen.Provider(a.Provider),
		Name: a.Name, Observation: mapObservation(a.Observation)}
	if b := a.Balance; b != nil {
		balance, err := mapBalance(*b)
		if err != nil {
			return gen.Account{}, 0, err
		}
		result.Balance = &balance
	}
	if t := a.Terms; t != nil {
		result.Terms = &gen.Terms{PaidThroughDate: t.PaidThroughDate, NextChargeDate: t.NextChargeDate,
			Observation: mapObservation(t.Observation)}
	}
	return result, a.ID, nil
}

func mapBalance(b domain.Balance) (gen.Balance, error) {
	money, err := mapMoney(b.Money)
	return gen.Balance{Money: money, EffectiveAt: b.EffectiveAt, Observation: mapObservation(b.Observation)}, err
}

func mapInvoice(i domain.Invoice) (gen.Invoice, int64, error) {
	money, err := mapMoney(i.Money)
	return gen.Invoice{Id: i.ID, AccountId: i.AccountID, ExternalId: i.ExternalID, Money: money,
		IssuedOn: i.IssuedOn, DueOn: i.DueOn, Number: i.Number, Status: (*gen.InvoiceStatus)(i.Status), Observation: mapObservation(i.Observation)}, i.ID, err
}

func mapOperation(o domain.Operation) (gen.Operation, int64, error) {
	money, err := mapMoney(o.Money)
	return gen.Operation{Id: o.ID, AccountId: o.AccountID, ExternalId: o.ExternalID,
		Money: money, OccurredAt: o.OccurredAt, Kind: (*gen.OperationKind)(o.Kind), InvoiceId: o.InvoiceID, Observation: mapObservation(o.Observation)}, o.ID, err
}

func mapObservation(o domain.Observation) gen.Observation {
	return gen.Observation{Source: o.Source, ObservedAt: o.ObservedAt}
}

func mapMoney(m *domain.Money) (*gen.Money, error) {
	if m == nil {
		return nil, nil
	}
	amount, err := m.Decimal()
	if err != nil {
		return nil, err
	}
	return &gen.Money{Amount: amount, Currency: m.Currency}, nil
}
