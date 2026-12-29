package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/GhandyP/75-suppliers-procurement/adapters"
)

func loadFixtureSuppliers(t *testing.T) SupplierCatalog {
	t.Helper()
	data, err := os.ReadFile("testdata/suppliers.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var catalog SupplierCatalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	return catalog
}

func TestFormatMoney(t *testing.T) {
	tests := []struct {
		name        string
		amountMinor int64
		currency    string
		want        string
	}{
		{name: "positive dollars", amountMinor: 125000, currency: "USD", want: "USD 1250.00"},
		{name: "zero amount", amountMinor: 0, currency: "eur", want: "EUR 0.00"},
		{name: "sub-unit cents", amountMinor: 7, currency: "GBP", want: "GBP 0.07"},
		{name: "negative rebate", amountMinor: -150000, currency: "USD", want: "USD -1500.00"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatMoney(tc.amountMinor, tc.currency)
			if got != tc.want {
				t.Fatalf("FormatMoney(%d, %q) = %q, want %q", tc.amountMinor, tc.currency, got, tc.want)
			}
		})
	}
}

func TestStaticFXConverterDeterministic(t *testing.T) {
	conv := adapters.DefaultFXConverter()
	tests := []struct {
		name    string
		amount  int64
		from    string
		to      string
		want    int64
		wantErr error
	}{
		{name: "identity currency", amount: 12345, from: "usd", to: "USD", want: 12345},
		{name: "EUR to USD exact", amount: 105000, from: "EUR", to: "USD", want: 113925},
		{name: "GBP to USD exact", amount: 102000, from: "GBP", to: "USD", want: 129030},
		{name: "EUR half-up rounding", amount: 10001, from: "eur", to: "usd", want: 10851},
		{name: "half-away-from-zero tie", amount: 1, from: "EUR", to: "USD", want: 1},
		{name: "invalid currency code", amount: 100, from: "US", to: "USD", wantErr: adapters.ErrInvalidCurrency},
		{name: "unsupported pair", amount: 100, from: "JPY", to: "USD", wantErr: adapters.ErrUnsupportedFXPair},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, rate, err := conv.ConvertMinor(tc.amount, tc.from, tc.to)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got != tc.want {
				t.Fatalf("converted = %d, want %d (rate=%s)", got, tc.want, rate)
			}
			if rate == "" {
				t.Fatal("expected non-empty FX rate string")
			}
		})
	}
}

func TestParseISODateBoundaries(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "valid date", raw: "2027-01-05", want: "2027-01-05"},
		{name: "trimmed valid date", raw: " 2026-12-29 ", want: "2026-12-29"},
		{name: "invalid calendar date", raw: "2026-02-30", wantErr: true},
		{name: "slash format rejected", raw: "2026/12/29", wantErr: true},
		{name: "timestamp rejected", raw: "2026-12-29T10:00:00Z", wantErr: true},
		{name: "empty rejected", raw: "", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := adapters.ParseISODate(tc.raw)
			if tc.wantErr {
				if !errors.Is(err, adapters.ErrInvalidDate) {
					t.Fatalf("err = %v, want ErrInvalidDate", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got.Format("2006-01-02") != tc.want || got.Hour() != 0 || got.Location() != time.UTC {
				t.Fatalf("got %v, want midnight UTC %s", got, tc.want)
			}
		})
	}
}

func TestRenewalAlertBoundaryMatrix(t *testing.T) {
	asOf := time.Date(2026, 12, 29, 15, 30, 0, 0, time.UTC)
	tests := []struct {
		name           string
		renewalDate    string
		noticeDays     int
		wantAlert      bool
		wantStatus     RenewalStatus
		wantSeverity   RenewalSeverity
		wantDays       int
		wantBreached   bool
	}{
		{name: "missing date", renewalDate: "", wantAlert: true, wantStatus: RenewalMissingDate, wantSeverity: SeverityHigh},
		{name: "invalid date", renewalDate: "2026-02-30", wantAlert: true, wantStatus: RenewalInvalidDate, wantSeverity: SeverityHigh},
		{name: "expired yesterday", renewalDate: "2026-12-28", wantAlert: true, wantStatus: RenewalExpired, wantSeverity: SeverityCritical, wantDays: -1},
		{name: "due today", renewalDate: "2026-12-29", wantAlert: true, wantStatus: RenewalDueToday, wantSeverity: SeverityCritical, wantDays: 0},
		{name: "critical 7 days", renewalDate: "2027-01-05", wantAlert: true, wantStatus: RenewalExpiringCritical, wantSeverity: SeverityCritical, wantDays: 7},
		{name: "warning 8 days", renewalDate: "2027-01-06", wantAlert: true, wantStatus: RenewalExpiringWarning, wantSeverity: SeverityHigh, wantDays: 8},
		{name: "warning 30 days", renewalDate: "2027-01-28", wantAlert: true, wantStatus: RenewalExpiringWarning, wantSeverity: SeverityHigh, wantDays: 30},
		{name: "upcoming 31 days", renewalDate: "2027-01-29", wantAlert: true, wantStatus: RenewalExpiringUpcoming, wantSeverity: SeverityMedium, wantDays: 31},
		{name: "upcoming 90 days", renewalDate: "2027-03-29", wantAlert: true, wantStatus: RenewalExpiringUpcoming, wantSeverity: SeverityMedium, wantDays: 90},
		{name: "healthy 91 days", renewalDate: "2027-03-30", wantAlert: false},
		{name: "notice window breached escalates severity", renewalDate: "2027-01-28", noticeDays: 45, wantAlert: true, wantStatus: RenewalExpiringWarning, wantSeverity: SeverityCritical, wantDays: 30, wantBreached: true},
		{name: "notice window breached past 90d still alerts", renewalDate: "2027-04-08", noticeDays: 120, wantAlert: true, wantStatus: RenewalHealthy, wantSeverity: SeverityHigh, wantDays: 100, wantBreached: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			suppliers := []Supplier{
				{
					ID:               "SUP-TEST",
					Name:             "Test Supplier",
					RenewalDate:      tc.renewalDate,
					NoticePeriodDays: tc.noticeDays,
					Evidence:         []Evidence{{ID: "SRC-1", Title: "MSA", Excerpt: "Renewal clause"}},
				},
			}
			comp, err := CompareSuppliers(suppliers, ComparisonOptions{
				AsOf:         asOf,
				BaseCurrency: "USD",
				Access:       AccessContext{Role: "analyst", AllowConfidential: false},
			})
			if err != nil {
				t.Fatalf("CompareSuppliers error: %v", err)
			}
			if !tc.wantAlert {
				if len(comp.Alerts) != 0 {
					t.Fatalf("expected no alerts, got %+v", comp.Alerts)
				}
				return
			}
			if len(comp.Alerts) != 1 {
				t.Fatalf("expected 1 alert, got %+v", comp.Alerts)
			}
			got := comp.Alerts[0]
			if got.Status != tc.wantStatus || got.Severity != tc.wantSeverity || got.DaysUntil != tc.wantDays || got.NoticeWindowBreached != tc.wantBreached {
				t.Fatalf("got alert %+v, want status=%s severity=%s days=%d breached=%v",
					got, tc.wantStatus, tc.wantSeverity, tc.wantDays, tc.wantBreached)
			}
			if got.SupplierID != "SUP-TEST" || len(got.SourceIDs) == 0 {
				t.Fatalf("alert lost supplier/source lineage: %+v", got)
			}
		})
	}
}

func TestCompareSuppliersFixtureLineageAndConflicts(t *testing.T) {
	catalog := loadFixtureSuppliers(t)
	asOf, err := adapters.ParseISODate(catalog.AsOfDate)
	if err != nil {
		t.Fatalf("parse fixture asOfDate: %v", err)
	}

	comp, err := CompareSuppliers(catalog.Suppliers, ComparisonOptions{
		AsOf:         asOf,
		BaseCurrency: catalog.BaseCurrency,
		Access:       AccessContext{Role: "buyer", AllowConfidential: false},
	})
	if err != nil {
		t.Fatalf("CompareSuppliers failed: %v", err)
	}

	if comp.AsOfDate != "2026-12-29" || comp.BaseCurrency != "USD" {
		t.Fatalf("unexpected header: asOf=%s base=%s", comp.AsOfDate, comp.BaseCurrency)
	}
	if len(comp.SupplierIDs) != 4 {
		t.Fatalf("expected 4 supplier IDs, got %v", comp.SupplierIDs)
	}

	// Verify intra- and cross-supplier price conflicts for COMPUTE-XL.
	var sawIntra, sawCross bool
	for _, conflict := range comp.PriceConflicts {
		if conflict.SKU == "COMPUTE-XL" && conflict.Scope == "intra_supplier" {
			sawIntra = true
			if conflict.MinAmountMinor != 120000 || conflict.MaxAmountMinor != 128500 || conflict.DeltaMinor != 8500 {
				t.Fatalf("unexpected intra conflict: %+v", conflict)
			}
		}
		if conflict.SKU == "COMPUTE-XL" && conflict.Scope == "cross_supplier" {
			sawCross = true
			// EUR 1050.00 -> USD 1139.25 (min), GBP 1020.00 -> USD 1290.30 (max).
			if conflict.MinAmountMinor != 113925 || conflict.MaxAmountMinor != 129030 || conflict.DeltaMinor != 15105 {
				t.Fatalf("unexpected cross conflict: %+v", conflict)
			}
		}
		if len(conflict.SupplierIDs) == 0 || len(conflict.SourceIDs) == 0 {
			t.Fatalf("price conflict missing lineage: %+v", conflict)
		}
	}
	if !sawIntra || !sawCross {
		t.Fatalf("expected both intra and cross COMPUTE-XL conflicts, got %+v", comp.PriceConflicts)
	}

	// Every difference, alert, and risk must preserve supplier IDs and source IDs.
	for _, diff := range comp.Differences {
		if len(diff.SupplierIDs) == 0 || len(diff.SourceIDs) == 0 {
			t.Fatalf("difference missing lineage: %+v", diff)
		}
	}
	for _, alert := range comp.Alerts {
		if alert.SupplierID == "" || len(alert.SourceIDs) == 0 {
			t.Fatalf("alert missing lineage: %+v", alert)
		}
	}
	for _, risk := range comp.Risks {
		if len(risk.SupplierIDs) == 0 {
			t.Fatalf("risk missing supplier IDs: %+v", risk)
		}
		if risk.Code != "confidential_data_redacted" && len(risk.SourceIDs) == 0 {
			t.Fatalf("risk missing source IDs: %+v", risk)
		}
	}

	// Confidential values MUST NOT leak when AllowConfidential is false.
	raw, err := json.Marshal(comp)
	if err != nil {
		t.Fatalf("marshal comparison: %v", err)
	}
	out := string(raw)
	for _, secret := range []string{"REBATE-EXEC", "CONFIDENTIAL-CAP-3PCT", "SECRET-REBATE-SIDELETTER-ALPHA", "SRC-ALPHA-CONF"} {
		if strings.Contains(out, secret) {
			t.Fatalf("confidential sentinel %q leaked into comparison output: %s", secret, out)
		}
	}

	// Confidential access must allow authorized callers to see the restricted source/term.
	compPriv, err := CompareSuppliers(catalog.Suppliers, ComparisonOptions{
		AsOf:         asOf,
		BaseCurrency: catalog.BaseCurrency,
		Access:       AccessContext{Role: "procurement_director", AllowConfidential: true},
	})
	if err != nil {
		t.Fatalf("privileged CompareSuppliers failed: %v", err)
	}
	rawPriv, err := json.Marshal(compPriv)
	if err != nil {
		t.Fatalf("marshal privileged comparison: %v", err)
	}
	if !strings.Contains(string(rawPriv), "SRC-ALPHA-CONF") || !strings.Contains(string(rawPriv), "CONFIDENTIAL-CAP-3PCT") {
		t.Fatalf("expected authorized caller to see confidential fields")
	}
}

func TestHumanApprovalGateOnNotificationAdapter(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	notifier := &adapters.InMemoryNotifier{Clock: adapters.FixedClock{Current: now}}
	baseReq := adapters.DispatchRequest{
		ProposalID: "PROP-001",
		ActionType: adapters.ActionRenewalAlert,
		Status:     string(ProposalPendingApproval),
		SupplierID: "SUP-ALPHA",
		Channel:    "procurement-alerts",
		Subject:    "Renewal due in 7 days",
		Body:       "Review SUP-ALPHA renewal before 2027-01-05.",
		SourceIDs:  []string{"SRC-ALPHA-MSA"},
	}

	tests := []struct {
		name     string
		req      adapters.DispatchRequest
		approval *adapters.Approval
		wantErr  error
	}{
		{name: "nil approval rejected", req: baseReq, approval: nil, wantErr: adapters.ErrApprovalRequired},
		{name: "unapproved decision rejected", req: baseReq, approval: &adapters.Approval{ProposalID: "PROP-001", Approved: false, ApproverID: "mgr-1", DecisionAt: now}, wantErr: adapters.ErrApprovalRequired},
		{name: "mismatched proposal rejected", req: baseReq, approval: &adapters.Approval{ProposalID: "PROP-999", Approved: true, ApproverID: "mgr-1", DecisionAt: now}, wantErr: adapters.ErrProposalMismatch},
		{name: "missing approver rejected", req: baseReq, approval: &adapters.Approval{ProposalID: "PROP-001", Approved: true, ApproverID: "   ", DecisionAt: now}, wantErr: adapters.ErrEmptyApprover},
		{name: "missing decision time rejected", req: baseReq, approval: &adapters.Approval{ProposalID: "PROP-001", Approved: true, ApproverID: "mgr-1"}, wantErr: adapters.ErrInvalidDecisionTime},
		{
			name: "purchase action forbidden even with approval",
			req: func() adapters.DispatchRequest {
				r := baseReq
				r.ActionType = adapters.ActionType("purchase_order")
				return r
			}(),
			approval: &adapters.Approval{ProposalID: "PROP-001", Approved: true, ApproverID: "mgr-1", DecisionAt: now},
			wantErr:  adapters.ErrInvalidActionType,
		},
		{
			name:     "already sent proposal rejected",
			req:      func() adapters.DispatchRequest { r := baseReq; r.Status = string(ProposalApprovedSent); return r }(),
			approval: &adapters.Approval{ProposalID: "PROP-001", Approved: true, ApproverID: "mgr-1", DecisionAt: now},
			wantErr:  adapters.ErrInvalidProposalState,
		},
		{
			name:     "valid explicit approval succeeds",
			req:      baseReq,
			approval: &adapters.Approval{ProposalID: "PROP-001", Approved: true, ApproverID: "mgr-1", Reason: "Escalate to legal", DecisionAt: now},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			receipt, err := notifier.SendApproved(context.Background(), tc.req, tc.approval)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if receipt.ProposalID != "PROP-001" || receipt.ApproverID != "mgr-1" || receipt.MessageID == "" {
				t.Fatalf("unexpected receipt: %+v", receipt)
			}
		})
	}

	if got := len(notifier.Receipts()); got != 1 {
		t.Fatalf("expected exactly 1 dispatched receipt, got %d", got)
	}
}

func TestCompareSuppliersRejectsInvalidCurrencyAndEmptyID(t *testing.T) {
	asOf := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	_, err := CompareSuppliers([]Supplier{{ID: "", Name: "NoID"}}, ComparisonOptions{AsOf: asOf, BaseCurrency: "USD"})
	if err == nil {
		t.Fatal("expected error for empty supplier ID")
	}

	_, err = CompareSuppliers([]Supplier{{
		ID:          "SUP-X",
		Name:        "BadFX",
		RenewalDate: "2027-06-01",
		Prices:      []Price{{SKU: "A", AmountMinor: 100, Currency: "ZZZ", SourceID: "S1"}},
	}}, ComparisonOptions{AsOf: asOf, BaseCurrency: "USD"})
	if !errors.Is(err, adapters.ErrUnsupportedFXPair) {
		t.Fatalf("expected ErrUnsupportedFXPair, got %v", err)
	}
}

func TestConfidentialSourceIDScrubbedFromPublicItems(t *testing.T) {
	asOf := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	suppliers := []Supplier{
		{
			ID:          "SUP-SECRET-REF",
			Name:        "Secret Ref Supplier",
			RenewalDate: "2027-01-10",
			Prices: []Price{
				{SKU: "NODE", AmountMinor: 50000, Currency: "USD", SourceID: "SRC-SECRET-ONLY"},
			},
			Terms: []Term{
				{Key: "payment_terms", Value: "Net 30", SourceID: " SRC-SECRET-ONLY "},
			},
			Evidence: []Evidence{
				{ID: "SRC-PUBLIC", Title: "Public Sheet", Excerpt: "Public excerpt"},
				{ID: "SRC-SECRET-ONLY", Title: "Restricted", Excerpt: "TOP-SECRET", Confidential: true},
			},
		},
		{
			ID:          "SUP-OTHER",
			Name:        "Other Supplier",
			RenewalDate: "2027-06-01",
			Prices: []Price{
				{SKU: "CROSS", AmountMinor: 25000, Currency: "USD", SourceID: "SRC-SECRET-ONLY"},
			},
			Evidence: []Evidence{
				{ID: "SRC-OTHER", Title: "Other Sheet", Excerpt: "Public"},
			},
		},
	}

	comp, err := CompareSuppliers(suppliers, ComparisonOptions{
		AsOf:         asOf,
		BaseCurrency: "USD",
		Access:       AccessContext{Role: "analyst", AllowConfidential: false},
	})
	if err != nil {
		t.Fatalf("CompareSuppliers failed: %v", err)
	}
	raw, _ := json.Marshal(comp)
	if strings.Contains(string(raw), "SRC-SECRET-ONLY") || strings.Contains(string(raw), "TOP-SECRET") {
		t.Fatalf("confidential source ID leaked into comparison output: %s", string(raw))
	}

	toolkit := NewProcurementToolkit(suppliers, ComparisonOptions{
		AsOf:         asOf,
		BaseCurrency: "USD",
		Access:       AccessContext{Role: "analyst", AllowConfidential: false},
	}, "procurement-alerts")
	tkComp, err := toolkit.compare()
	if err != nil {
		t.Fatalf("toolkit.compare failed: %v", err)
	}
	var sawRedacted bool
	for _, r := range tkComp.Risks {
		if r.Code == "confidential_data_redacted" {
			sawRedacted = true
		}
	}
	if !sawRedacted {
		t.Fatalf("expected confidential_data_redacted risk from toolkit.compare, got %+v", tkComp.Risks)
	}
	tkRaw, _ := json.Marshal(toolkit.suppliers)
	if strings.Contains(string(tkRaw), "SRC-SECRET-ONLY") {
		t.Fatalf("confidential source ID leaked into toolkit suppliers: %s", string(tkRaw))
	}
}

func TestPriceSourceVerificationTrimmedAndSupplierScoped(t *testing.T) {
	asOf := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	suppliers := []Supplier{
		{
			ID:          "SUP-A",
			Name:        "Supplier A",
			RenewalDate: "2027-06-01",
			Prices:      []Price{{SKU: "ITEM", AmountMinor: 1000, Currency: "USD", SourceID: " SRC-A "}},
			Evidence:    []Evidence{{ID: "SRC-A", Title: "A Quote", Excerpt: "ok"}},
		},
		{
			ID:          "SUP-B",
			Name:        "Supplier B",
			RenewalDate: "2027-06-01",
			Prices:      []Price{{SKU: "ITEM", AmountMinor: 1200, Currency: "USD", SourceID: "SRC-A"}},
			Evidence:    []Evidence{{ID: "SRC-B", Title: "B Quote", Excerpt: "ok"}},
		},
	}

	comp, err := CompareSuppliers(suppliers, ComparisonOptions{AsOf: asOf, BaseCurrency: "USD"})
	if err != nil {
		t.Fatalf("CompareSuppliers failed: %v", err)
	}
	var unverifiedForA, unverifiedForB bool
	for _, r := range comp.Risks {
		if r.Code == "unverified_source_reference" {
			for _, id := range r.SupplierIDs {
				if id == "SUP-A" {
					unverifiedForA = true
				}
				if id == "SUP-B" {
					unverifiedForB = true
				}
			}
		}
	}
	if unverifiedForA {
		t.Fatalf("padded SRC-A should not trigger false warning for SUP-A: %+v", comp.Risks)
	}
	if !unverifiedForB {
		t.Fatalf("SUP-B referencing SUP-A evidence should trigger unverified_source_reference: %+v", comp.Risks)
	}
}

func TestInMemoryNotifierRejectsDuplicateDispatch(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	notifier := &adapters.InMemoryNotifier{Clock: adapters.FixedClock{Current: now}}
	req := adapters.DispatchRequest{
		ProposalID: "PROP-DUP",
		ActionType: adapters.ActionRenewalAlert,
		Status:     string(ProposalPendingApproval),
		SupplierID: "SUP-ALPHA",
		Channel:    "procurement-alerts",
		Subject:    "Renewal alert",
		Body:       "Review",
		SourceIDs:  []string{"SRC-1"},
	}
	approval := &adapters.Approval{ProposalID: "PROP-DUP", Approved: true, ApproverID: "mgr-1", DecisionAt: now}
	if _, err := notifier.SendApproved(context.Background(), req, approval); err != nil {
		t.Fatalf("first dispatch failed: %v", err)
	}
	if _, err := notifier.SendApproved(context.Background(), req, approval); !errors.Is(err, adapters.ErrDuplicateDispatch) {
		t.Fatalf("expected ErrDuplicateDispatch, got %v", err)
	}
}
