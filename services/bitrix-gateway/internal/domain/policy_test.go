package domain

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func videoSpec() PolicySpec {
	return PolicySpec{
		Operations:   []string{"listDeals", "getDeal", "updateDealStage", "sendDealEmail"},
		Categories:   []int64{5},
		TargetStages: []string{"C5:UC_10SFAP", "C5:FINAL_INVOICE"},
		Email:        EmailSender{Address: "sender@example.com", Name: "УК Пример", ResponsibleID: 89},
	}
}

func mustPolicy(t *testing.T, s PolicySpec) Policy {
	t.Helper()
	p, err := NewPolicy("video-access", s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewPolicy_Validation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caller string
		edit   func(*PolicySpec)
	}{
		{"bad_caller", "Video_Access", func(*PolicySpec) {}},
		{"unknown_operation", "video-access", func(s *PolicySpec) { s.Operations = append(s.Operations, "dropDeals") }},
		{"negative_category", "video-access", func(s *PolicySpec) { s.Categories = []int64{-1} }},
		{"negative_read_category", "video-access", func(s *PolicySpec) { s.ReadCategories = []int64{-1} }},
		{"bad_stage", "video-access", func(s *PolicySpec) { s.TargetStages = []string{"C5 NEW"} }},
		{"bad_mode", "video-access", func(s *PolicySpec) { s.WriteMode = "everything" }},
		{"zero_deal_id", "video-access", func(s *PolicySpec) { s.DealIDs = []int64{9001, 0} }},
		{"negative_deal_id", "video-access", func(s *PolicySpec) { s.DealIDs = []int64{-9001} }},
		{"negative_assignee", "video-access", func(s *PolicySpec) { s.TodoAssigneeID = -5 }},
		{"email_without_sender", "video-access", func(s *PolicySpec) { s.Email.Address = "" }},
		{"email_two_addresses", "video-access", func(s *PolicySpec) { s.Email.Address = "a@example.com,b@example.com" }},
		{"email_without_name", "video-access", func(s *PolicySpec) { s.Email.Name = " " }},
		{"email_name_with_brackets", "video-access", func(s *PolicySpec) { s.Email.Name = "A <b>" }},
		{"email_without_responsible", "video-access", func(s *PolicySpec) { s.Email.ResponsibleID = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := videoSpec()
			tc.edit(&s)
			if _, err := NewPolicy(tc.caller, s); err == nil {
				t.Fatal("ожидалась ошибка")
			}
		})
	}
}

func TestNewPolicy_DefaultsToWriteOff(t *testing.T) {
	p := mustPolicy(t, videoSpec())
	if p.WriteMode() != WriteOff {
		t.Errorf("режим по умолчанию %q, ожидался off", p.WriteMode())
	}
	var zero Policy
	if zero.WriteMode() != WriteOff {
		t.Errorf("нулевая политика: режим %q, ожидался off", zero.WriteMode())
	}
	if err := zero.AllowOperation(OpListDeals); !errors.Is(err, ErrForbidden) {
		t.Errorf("нулевая политика должна всё запрещать, получено %v", err)
	}
}

func TestNewPolicy_EmailNotRequiredWithoutSendEmail(t *testing.T) {
	s := videoSpec()
	s.Operations = []string{"listDeals"}
	s.Email = EmailSender{}
	if _, err := NewPolicy("parking", s); err != nil {
		t.Fatalf("без sendDealEmail отправитель не нужен: %v", err)
	}
}

func TestPolicy_AllowOperation(t *testing.T) {
	p := mustPolicy(t, videoSpec())
	if err := p.AllowOperation(OpListDeals); err != nil {
		t.Errorf("listDeals разрешён: %v", err)
	}
	err := p.AllowOperation(OpListDealProductRows)
	var ge *GuardError
	if !errors.Is(err, ErrForbidden) || !errors.As(err, &ge) || ge.Reason == "" {
		t.Errorf("listDealProductRows не разрешён — ожидался GuardError, получено %v", err)
	}
}

func TestPolicy_CategoriesFor(t *testing.T) {
	s := videoSpec()
	s.Categories = []int64{7, 5}
	p := mustPolicy(t, s)
	t.Run("all_allowed_sorted", func(t *testing.T) {
		got, err := p.CategoriesFor(nil)
		if err != nil || !reflect.DeepEqual(got, []int64{5, 7}) {
			t.Errorf("получено %v, %v", got, err)
		}
	})
	t.Run("requested_allowed", func(t *testing.T) {
		id := int64(7)
		got, err := p.CategoriesFor(&id)
		if err != nil || !reflect.DeepEqual(got, []int64{7}) {
			t.Errorf("получено %v, %v", got, err)
		}
	})
	t.Run("requested_forbidden", func(t *testing.T) {
		id := int64(1)
		if _, err := p.CategoriesFor(&id); !errors.Is(err, ErrForbidden) {
			t.Errorf("воронка 1 не разрешена, получено %v", err)
		}
	})
	t.Run("none_allowed", func(t *testing.T) {
		s := videoSpec()
		s.Categories = nil
		if _, err := mustPolicy(t, s).CategoriesFor(nil); !errors.Is(err, ErrForbidden) {
			t.Errorf("без воронок — отказ, получено %v", err)
		}
	})
}

func TestPolicy_ReadCategories(t *testing.T) {
	s := videoSpec()
	s.ReadCategories = []int64{0, 1, 5}
	s.WriteMode = "all"
	p := mustPolicy(t, s)
	t.Run("list_union_sorted", func(t *testing.T) {
		got, err := p.CategoriesFor(nil)
		if err != nil || !reflect.DeepEqual(got, []int64{0, 1, 5}) {
			t.Errorf("получено %v, %v", got, err)
		}
	})
	t.Run("read_only_category_readable", func(t *testing.T) {
		id := int64(1)
		if got, err := p.CategoriesFor(&id); err != nil || !reflect.DeepEqual(got, []int64{1}) {
			t.Errorf("получено %v, %v", got, err)
		}
		if err := p.AllowReadCategory(0); err != nil {
			t.Errorf("воронка 0 в read_categories: %v", err)
		}
		if err := p.AllowReadCategory(7); !errors.Is(err, ErrForbidden) {
			t.Errorf("воронка 7 вне политики: %v", err)
		}
	})
	t.Run("write_not_widened", func(t *testing.T) {
		if err := p.AllowCategory(1); !errors.Is(err, ErrForbidden) {
			t.Errorf("AllowCategory для воронки только для чтения: %v", err)
		}
		if err := p.AllowWrite(WriteTarget{DealID: 9001, CategoryID: 1}); !errors.Is(err, ErrForbidden) {
			t.Errorf("запись в воронку только для чтения: %v", err)
		}
		if err := p.AllowWrite(WriteTarget{DealID: 9001, CategoryID: 5}); err != nil {
			t.Errorf("запись в воронку categories: %v", err)
		}
	})
	t.Run("only_read_categories", func(t *testing.T) {
		s := videoSpec()
		s.Categories = nil
		s.ReadCategories = []int64{3}
		got, err := mustPolicy(t, s).CategoriesFor(nil)
		if err != nil || !reflect.DeepEqual(got, []int64{3}) {
			t.Errorf("получено %v, %v", got, err)
		}
	})
}

func TestPolicy_AllowTargetStage(t *testing.T) {
	p := mustPolicy(t, videoSpec())
	if err := p.AllowTargetStage("C5:FINAL_INVOICE"); err != nil {
		t.Error(err)
	}
	if err := p.AllowTargetStage("C5:WON"); !errors.Is(err, ErrForbidden) {
		t.Errorf("C5:WON не разрешена, получено %v", err)
	}
}

func TestPolicy_AllowWrite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mode   string
		target WriteTarget
		ok     bool
	}{
		{"off_denies_everything", "off", WriteTarget{CategoryID: 5, IsTestDeal: true}, false},
		{"default_mode_denies", "", WriteTarget{CategoryID: 5, IsTestDeal: true}, false},
		{"test_objects_test_deal", "test_objects", WriteTarget{CategoryID: 5, IsTestDeal: true}, true},
		{"test_objects_real_deal", "test_objects", WriteTarget{CategoryID: 5}, false},
		{"test_objects_email_test_contact", "test_objects",
			WriteTarget{CategoryID: 5, IsTestDeal: true, ContactID: 3, IsTestContact: true}, true},
		{"test_objects_email_real_contact", "test_objects",
			WriteTarget{CategoryID: 5, IsTestDeal: true, ContactID: 3}, false},
		{"all_real_deal", "all", WriteTarget{CategoryID: 5}, true},
		{"all_other_category", "all", WriteTarget{CategoryID: 1}, false},
		{"test_objects_other_category", "test_objects", WriteTarget{CategoryID: 1, IsTestDeal: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := videoSpec()
			s.WriteMode = tc.mode
			err := mustPolicy(t, s).AllowWrite(tc.target)
			if tc.ok && err != nil {
				t.Errorf("ожидалось разрешение, получено %v", err)
			}
			if !tc.ok && !errors.Is(err, ErrForbidden) {
				t.Errorf("ожидался отказ, получено %v", err)
			}
		})
	}
}

func TestPolicy_AllowDeal(t *testing.T) {
	open := mustPolicy(t, videoSpec())
	if err := open.AllowDeal(9001); err != nil {
		t.Errorf("без deal_ids — любая сделка: %v", err)
	}
	s := videoSpec()
	s.DealIDs = []int64{9001, 9002}
	p := mustPolicy(t, s)
	if err := p.AllowDeal(9002); err != nil {
		t.Errorf("сделка из списка: %v", err)
	}
	err := p.AllowDeal(9003)
	if !errors.Is(err, ErrForbidden) {
		t.Errorf("сделка вне списка: ожидался отказ, получено %v", err)
	} else if !strings.Contains(err.Error(), "9003") || !strings.Contains(err.Error(), "deal_ids") {
		t.Errorf("причина отказа: %q", err.Error())
	}
	if err := (Policy{}).AllowDeal(9001); err != nil {
		t.Errorf("нулевая политика: deal_ids не задан, отказ даёт режим записи: %v", err)
	}
}

func TestPolicy_AllowWrite_DealIDs(t *testing.T) {
	s := videoSpec()
	s.WriteMode = "all"
	s.DealIDs = []int64{9001}
	p := mustPolicy(t, s)
	if err := p.AllowWrite(WriteTarget{DealID: 9001, CategoryID: 5}); err != nil {
		t.Errorf("сделка из списка: %v", err)
	}
	if err := p.AllowWrite(WriteTarget{DealID: 9002, CategoryID: 5}); !errors.Is(err, ErrForbidden) {
		t.Errorf("сделка вне списка в режиме all: ожидался отказ, получено %v", err)
	}
}

func TestPolicy_AllowTestObjects(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string
		enabled    bool
		registered bool
		ok         bool
	}{
		{"disabled_in_gateway", "all", false, true, false},
		{"mode_off", "off", true, true, false},
		{"not_registered", "test_objects", true, false, false},
		{"registered", "test_objects", true, true, true},
		{"all_registered", "all", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := videoSpec()
			s.WriteMode = tc.mode
			err := mustPolicy(t, s).AllowTestObjects(tc.enabled, tc.registered)
			if tc.ok != (err == nil) {
				t.Errorf("ok=%v, получено %v", tc.ok, err)
			}
		})
	}
}

func TestPolicy_EmailAndTodoAssignee(t *testing.T) {
	s := videoSpec()
	s.TodoAssigneeID = 12
	p := mustPolicy(t, s)
	if got := p.Email().From(); got != "УК Пример <sender@example.com>" {
		t.Errorf("From() = %q", got)
	}
	if got := p.TodoAssignee(0); got != 12 {
		t.Errorf("TodoAssignee(0) = %d, ожидалось 12", got)
	}
	if got := p.TodoAssignee(7); got != 7 {
		t.Errorf("TodoAssignee(7) = %d, ожидалось 7", got)
	}
}

func TestOperation_Kinds(t *testing.T) {
	for _, tc := range []struct {
		op           Operation
		known, write bool
		test         bool
	}{
		{OpListDeals, true, false, false},
		{OpUpdateDealStage, true, true, false},
		{OpCreateTestDeal, true, true, true},
		{Operation("getHealthz"), false, false, false},
	} {
		t.Run(string(tc.op), func(t *testing.T) {
			if tc.op.IsKnown() != tc.known || tc.op.IsWrite() != tc.write || tc.op.IsTestObjects() != tc.test {
				t.Errorf("known=%v write=%v test=%v", tc.op.IsKnown(), tc.op.IsWrite(), tc.op.IsTestObjects())
			}
		})
	}
}
