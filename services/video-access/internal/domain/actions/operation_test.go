package actions

import (
	"context"
	"testing"
)

func TestOperationAndDealLabels(t *testing.T) {
	ctx := context.Background()
	if _, ok := OperationFrom(ctx); ok {
		t.Error("метки операции нет")
	}
	if _, ok := DealFrom(ctx); ok {
		t.Error("метки сделки нет")
	}
	ctx = WithDeal(WithOperation(ctx, "set_password", 3), 9001)
	if op, ok := OperationFrom(ctx); !ok || op != "set_password.3" {
		t.Errorf("операция: %q %v", op, ok)
	}
	if id, ok := DealFrom(ctx); !ok || id != 9001 {
		t.Errorf("сделка: %d %v", id, ok)
	}
	if _, ok := DealFrom(WithDeal(context.Background(), 0)); ok {
		t.Error("сделка 0 — не метка")
	}
}
