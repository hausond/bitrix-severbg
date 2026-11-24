package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"bitrix-auto/libs/go/bearer"
	"bitrix-auto/libs/go/problem"
	"bitrix-auto/libs/go/reqid"
	"bitrix-auto/services/billing/internal/domain"
	"bitrix-auto/services/billing/internal/httpapi/gen"
)

const maxManualBody = 16 << 10

var manualKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

func protectBillingWrites(next http.Handler, routes *http.ServeMux, writers []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := routes.Handler(r)
		if pattern == "" || r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		caller, ok := bearer.CallerFromContext(r.Context())
		if !ok || !slices.Contains(writers, caller) {
			problem.ForbiddenByGuard(w, r, "вызывающему не разрешён ручной ввод")
			return
		}

		limited := http.MaxBytesReader(w, r.Body, maxManualBody)
		defer limited.Close()
		body, err := io.ReadAll(limited)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			problem.PayloadTooLarge(w, r, "тело ручной записи больше 16 КиБ")
			return
		}
		body = bytes.TrimSpace(body)
		if err != nil || len(body) == 0 || body[0] != '{' || !json.Valid(body) {
			badRequest(w, r, err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

func manualKey(ctx context.Context, value string) (*domain.ManualKey, error) {
	if !manualKeyPattern.MatchString(value) {
		return nil, domain.ErrManualValidation
	}
	caller, ok := bearer.CallerFromContext(ctx)
	if !ok {
		return nil, domain.ErrManualForbidden
	}
	if actor, ok := ctx.Value(actorKey{}).(string); ok {
		// NUL не входит в алфавит ключей Bearer API и в проверенное имя пользователя.
		value = "browser\x00" + actor + "\x00" + value
	}
	return &domain.ManualKey{Caller: caller, Key: value}, nil
}

func (s *server) auditManual(ctx context.Context, action string, id int64, replayed bool) {
	if replayed {
		return
	}
	caller, _ := bearer.CallerFromContext(ctx)
	log := s.log
	if actor, ok := ctx.Value(actorKey{}).(string); ok {
		log = log.With("actor", actor)
	}
	log.InfoContext(ctx, "ручное изменение биллинга", "action", action, "caller", caller,
		"record_id", id, "request_id", reqid.FromContext(ctx))
}

func (s *server) CreateManualAccount(ctx context.Context, r gen.CreateManualAccountRequestObject) (gen.CreateManualAccountResponseObject, error) {
	key, err := manualKey(ctx, r.Params.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	input := domain.Account{Provider: string(r.Body.Provider), Name: strings.TrimSpace(r.Body.Name)}
	result, err := s.reader.CreateManualAccount(ctx, *key, input)
	if err != nil {
		return nil, err
	}
	s.auditManual(ctx, "create_account", result.ID, result.Replayed)
	result.Value.ID = result.ID
	out, _, err := mapAccount(result.Value)
	return gen.CreateManualAccount201JSONResponse(out), err
}

func (s *server) SetManualBalance(ctx context.Context, r gen.SetManualBalanceRequestObject) (gen.SetManualBalanceResponseObject, error) {
	if r.AccountId < 1 {
		return nil, domain.ErrManualValidation
	}
	money, err := parseManualMoney(r.Body.Money)
	if err != nil {
		return nil, err
	}
	result, err := s.reader.SetManualBalance(ctx, r.AccountId, domain.Balance{Money: money, EffectiveAt: r.Body.EffectiveAt})
	if err != nil {
		return nil, err
	}
	s.auditManual(ctx, "set_balance", result.ID, result.Replayed)
	out, err := mapBalance(result.Value)
	return gen.SetManualBalance200JSONResponse(out), err
}

func (s *server) CreateManualSubscription(ctx context.Context, r gen.CreateManualSubscriptionRequestObject) (gen.CreateManualSubscriptionResponseObject, error) {
	key, err := manualKey(ctx, r.Params.IdempotencyKey)
	if err != nil || r.Body.AccountId < 1 {
		return nil, domain.ErrManualValidation
	}
	input := domain.Subscription{Name: strings.TrimSpace(r.Body.Name), PaidThroughDate: r.Body.PaidThroughDate,
		NextChargeDate: r.Body.NextChargeDate}
	result, err := s.reader.SaveManualSubscription(ctx, key, r.Body.AccountId, 0, input)
	if err != nil {
		return nil, err
	}
	s.auditManual(ctx, "create_subscription", result.ID, result.Replayed)
	out, _, err := mapSubscription(result.Value)
	return gen.CreateManualSubscription201JSONResponse(out), err
}

func (s *server) UpdateManualSubscription(ctx context.Context, r gen.UpdateManualSubscriptionRequestObject) (gen.UpdateManualSubscriptionResponseObject, error) {
	if r.SubscriptionId < 1 {
		return nil, domain.ErrManualValidation
	}
	input := domain.Subscription{Name: strings.TrimSpace(r.Body.Name), PaidThroughDate: r.Body.PaidThroughDate,
		NextChargeDate: r.Body.NextChargeDate}
	result, err := s.reader.SaveManualSubscription(ctx, nil, 0, r.SubscriptionId, input)
	if err != nil {
		return nil, err
	}
	s.auditManual(ctx, "update_subscription", result.ID, false)
	out, _, err := mapSubscription(result.Value)
	return gen.UpdateManualSubscription200JSONResponse(out), err
}

func (s *server) CreateManualInvoice(ctx context.Context, r gen.CreateManualInvoiceRequestObject) (gen.CreateManualInvoiceResponseObject, error) {
	key, err := manualKey(ctx, r.Params.IdempotencyKey)
	if err != nil || r.Body.AccountId < 1 {
		return nil, domain.ErrManualValidation
	}
	b := r.Body
	input, err := invoiceInput(b.Number, b.Status, b.Money, b.IssuedOn, b.DueOn)
	if err != nil {
		return nil, err
	}
	out, err := s.saveInvoice(ctx, key, r.Body.AccountId, 0, input, "create_invoice")
	return gen.CreateManualInvoice201JSONResponse(out), err
}

func (s *server) UpdateManualInvoice(ctx context.Context, r gen.UpdateManualInvoiceRequestObject) (gen.UpdateManualInvoiceResponseObject, error) {
	if r.InvoiceId < 1 {
		return nil, domain.ErrManualValidation
	}
	b := r.Body
	input, err := invoiceInput(b.Number, b.Status, b.Money, b.IssuedOn, b.DueOn)
	if err != nil {
		return nil, err
	}
	out, err := s.saveInvoice(ctx, nil, 0, r.InvoiceId, input, "update_invoice")
	return gen.UpdateManualInvoice200JSONResponse(out), err
}

func (s *server) saveInvoice(ctx context.Context, key *domain.ManualKey, accountID, id int64, input domain.Invoice, action string) (gen.Invoice, error) {
	result, err := s.reader.SaveManualInvoice(ctx, key, accountID, id, input)
	if err != nil {
		return gen.Invoice{}, err
	}
	s.auditManual(ctx, action, result.ID, result.Replayed)
	result.Value.ID, result.Value.AccountID = result.ID, result.AccountID
	out, _, err := mapInvoice(result.Value)
	return out, err
}

func (s *server) CreateManualOperation(ctx context.Context, r gen.CreateManualOperationRequestObject) (gen.CreateManualOperationResponseObject, error) {
	key, err := manualKey(ctx, r.Params.IdempotencyKey)
	if err != nil || r.Body.AccountId < 1 {
		return nil, domain.ErrManualValidation
	}
	b := r.Body
	input, err := operationInput(b.Kind, b.Money, b.OccurredAt, b.InvoiceId)
	if err != nil {
		return nil, err
	}
	out, err := s.saveOperation(ctx, key, r.Body.AccountId, 0, input, "create_operation")
	return gen.CreateManualOperation201JSONResponse(out), err
}

func (s *server) UpdateManualOperation(ctx context.Context, r gen.UpdateManualOperationRequestObject) (gen.UpdateManualOperationResponseObject, error) {
	if r.OperationId < 1 {
		return nil, domain.ErrManualValidation
	}
	b := r.Body
	input, err := operationInput(b.Kind, b.Money, b.OccurredAt, b.InvoiceId)
	if err != nil {
		return nil, err
	}
	out, err := s.saveOperation(ctx, nil, 0, r.OperationId, input, "update_operation")
	return gen.UpdateManualOperation200JSONResponse(out), err
}

func (s *server) saveOperation(ctx context.Context, key *domain.ManualKey, accountID, id int64, input domain.Operation, action string) (gen.Operation, error) {
	result, err := s.reader.SaveManualOperation(ctx, key, accountID, id, input)
	if err != nil {
		return gen.Operation{}, err
	}
	s.auditManual(ctx, action, result.ID, result.Replayed)
	result.Value.ID, result.Value.AccountID = result.ID, result.AccountID
	out, _, err := mapOperation(result.Value)
	return out, err
}

func invoiceInput(number string, status gen.InvoiceStatus, amount gen.Money, issuedOn, dueOn *string) (domain.Invoice, error) {
	money, err := parseManualMoney(&amount)
	number, st := strings.TrimSpace(number), string(status)
	return domain.Invoice{Number: &number, Status: &st, Money: money, IssuedOn: issuedOn, DueOn: dueOn}, err
}

func operationInput(kind gen.OperationKind, amount gen.Money, occurredAt *time.Time, invoiceID *int64) (domain.Operation, error) {
	money, err := parseManualMoney(&amount)
	k := string(kind)
	return domain.Operation{Kind: &k, Money: money, OccurredAt: occurredAt, InvoiceID: invoiceID}, err
}

func parseManualMoney(value *gen.Money) (*domain.Money, error) {
	if value == nil {
		return nil, nil
	}
	money, err := domain.ParseMoney(value.Amount, value.Currency)
	if err != nil || strings.ContainsAny(value.Amount, "eE") {
		return nil, domain.ErrManualValidation
	}
	return &money, nil
}
