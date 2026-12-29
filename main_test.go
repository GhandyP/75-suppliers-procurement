package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	"github.com/GhandyP/75-suppliers-procurement/adapters"
)

type stubTool struct {
	name string
}

func (s stubTool) Name() string        { return s.name }
func (s stubTool) Description() string { return "stub" }
func (s stubTool) IsLongRunning() bool { return false }

var _ tool.Tool = stubTool{}

type mockProcurementLLM struct {
	step int
	seen []string
}

func (m *mockProcurementLLM) Name() string { return "mock-procurement-llm" }

func (m *mockProcurementLLM) Capabilities() model.Capabilities {
	return model.Capabilities{AcceptsOutputSchemaAndTools: true}
}

func (m *mockProcurementLLM) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		for _, c := range req.Contents {
			if c == nil {
				continue
			}
			for _, p := range c.Parts {
				if p != nil && p.FunctionResponse != nil {
					raw, _ := json.Marshal(p.FunctionResponse.Response)
					m.seen = append(m.seen, string(raw))
				}
			}
		}

		m.step++
		switch m.step {
		case 1:
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role: genai.RoleModel,
					Parts: []*genai.Part{
						{FunctionCall: &genai.FunctionCall{Name: "compare_suppliers", Args: map[string]any{}}},
					},
				},
			}, nil)
		case 2:
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role: genai.RoleModel,
					Parts: []*genai.Part{
						{FunctionCall: &genai.FunctionCall{
							Name: "draft_renewal_alert",
							Args: map[string]any{"supplierId": "SUP-ALPHA", "channel": "procurement-alerts"},
						}},
					},
				},
			}, nil)
		default:
			summary := ComparisonSummary{
				ExecutiveSummary: "Four suppliers compared against 2026-12-29 in USD.",
				KeyDifferences:   []string{"COMPUTE-XL ranges from USD 1139.25 (SUP-BETA) to USD 1290.30 (SUP-GAMMA) [SRC-BETA-Q1, SRC-GAMMA-Q1]"},
				RenewalAlerts:    []string{"SUP-GAMMA expired 2026-12-20; SUP-ALPHA renews 2027-01-05 (notice breached)"},
				ProcurementRisks: []string{"Intra-supplier price conflict for SUP-ALPHA COMPUTE-XL", "SUP-DELTA missing renewalDate"},
				CitedSupplierIDs: []string{"SUP-ALPHA", "SUP-BETA", "SUP-GAMMA", "SUP-DELTA"},
				CitedSourceIDs:   []string{"SRC-ALPHA-Q1", "SRC-ALPHA-ADD2", "SRC-BETA-Q1", "SRC-GAMMA-Q1", "SRC-DELTA-Q1"},
				ApprovalRequired: true,
			}
			raw, _ := json.Marshal(summary)
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role:  genai.RoleModel,
					Parts: []*genai.Part{{Text: string(raw)}},
				},
			}, nil)
		}
	}
}

func TestReadOnlyToolGuardBlocksUnauthorizedTools(t *testing.T) {
	allowed := []string{
		"list_suppliers",
		"get_supplier",
		"compare_suppliers",
		"get_renewal_alerts",
		"draft_renewal_alert",
	}
	for _, name := range allowed {
		t.Run("allow/"+name, func(t *testing.T) {
			res, err := ReadOnlyToolGuard(nil, stubTool{name: name}, nil)
			if err != nil || res != nil {
				t.Fatalf("expected allow for %q, got res=%v err=%v", name, res, err)
			}
		})
	}

	blocked := []string{
		"purchase_order",
		"approve_purchase",
		"update_contract",
		"change_supplier_price",
		"send_notification",
	}
	for _, name := range blocked {
		t.Run("block/"+name, func(t *testing.T) {
			if _, err := ReadOnlyToolGuard(nil, stubTool{name: name}, nil); err == nil {
				t.Fatalf("expected tool %q to be blocked", name)
			}
		})
	}

	t.Run("block/nil", func(t *testing.T) {
		if _, err := ReadOnlyToolGuard(nil, nil, nil); err == nil {
			t.Fatal("expected nil tool to be blocked")
		}
	})
}

func TestRunRenewalAlertSessionWithMockLLM(t *testing.T) {
	catalog := loadFixtureSuppliers(t)
	asOf, err := adapters.ParseISODate(catalog.AsOfDate)
	if err != nil {
		t.Fatalf("parse asOf: %v", err)
	}

	toolkit := NewProcurementToolkit(catalog.Suppliers, ComparisonOptions{
		AsOf:         asOf,
		BaseCurrency: "USD",
		Access:       AccessContext{Role: "analyst", AllowConfidential: false},
	}, "procurement-alerts")

	mockLLM := &mockProcurementLLM{}
	report, err := RunRenewalAlertSession(
		context.Background(),
		mockLLM,
		toolkit,
		"test-user",
		"test-renewal-session",
		"Compare suppliers and draft renewal alert for SUP-ALPHA.",
	)
	if err != nil {
		t.Fatalf("RunRenewalAlertSession failed: %v", err)
	}

	if !report.ApprovalRequired {
		t.Fatal("expected approvalRequired=true")
	}
	if report.AlertCount != 4 {
		t.Fatalf("expected 4 renewal alerts from fixture, got %d", report.AlertCount)
	}
	if len(report.PendingProposals) != 1 || report.PendingProposals[0].Status != ProposalPendingApproval {
		t.Fatalf("expected 1 pending_approval drafted proposal, got %+v", report.PendingProposals)
	}
	if len(report.Summary) == 0 {
		t.Fatalf("expected valid JSON summary, got finalText=%q", report.FinalText)
	}

	var summary ComparisonSummary
	if err := json.Unmarshal(report.Summary, &summary); err != nil {
		t.Fatalf("unmarshal ComparisonSummary: %v", err)
	}
	if !summary.ApprovalRequired || len(summary.CitedSupplierIDs) != 4 || len(summary.CitedSourceIDs) == 0 {
		t.Fatalf("unexpected summary: %+v", summary)
	}

	// Ensure confidential sentinels never reached the LLM via any tool response.
	joinedSeen := strings.Join(mockLLM.seen, "\n")
	if joinedSeen == "" {
		t.Fatal("expected mock LLM to observe tool responses")
	}
	for _, secret := range []string{"REBATE-EXEC", "CONFIDENTIAL-CAP-3PCT", "SECRET-REBATE-SIDELETTER-ALPHA", "SRC-ALPHA-CONF"} {
		if strings.Contains(joinedSeen, secret) {
			t.Fatalf("confidential sentinel %q leaked into tool response: %s", secret, joinedSeen)
		}
	}

	// Confirm compare_suppliers tool output preserved confidential_data_redacted risk.
	if !strings.Contains(joinedSeen, "confidential_data_redacted") {
		t.Fatalf("expected confidential_data_redacted risk in tool response seen by LLM, got: %s", joinedSeen)
	}

	// Confirm the toolkit only exposes allowlisted read-only tools.
	tools, err := toolkit.buildTools()
	if err != nil {
		t.Fatalf("buildTools: %v", err)
	}
	for _, tl := range tools {
		if !IsReadOnlyTool(tl.Name()) {
			t.Fatalf("unexpected tool outside allowlist: %q", tl.Name())
		}
	}
}

func TestCLIModeCompareAlertsAndApprovalGate(t *testing.T) {
	t.Run("compare json redacts confidential by default", func(t *testing.T) {
		var out bytes.Buffer
		err := runCLI(context.Background(), []string{
			"-mode", "compare",
			"-file", "testdata/suppliers.json",
			"-base-currency", "USD",
			"-as-of", "2026-12-29",
			"-format", "json",
		}, &out, nil, adapters.FileLoader{}, nil)
		if err != nil {
			t.Fatalf("runCLI compare failed: %v", err)
		}
		if strings.Contains(out.String(), "CONFIDENTIAL-CAP-3PCT") {
			t.Fatalf("confidential value leaked in CLI compare output")
		}
		var comp Comparison
		if err := json.Unmarshal(out.Bytes(), &comp); err != nil {
			t.Fatalf("parse compare JSON: %v", err)
		}
		if len(comp.Alerts) != 4 || len(comp.PriceConflicts) != 2 {
			t.Fatalf("unexpected alerts=%d conflicts=%d", len(comp.Alerts), len(comp.PriceConflicts))
		}
	})

	t.Run("alerts without approve dispatches nothing", func(t *testing.T) {
		notifier := &adapters.InMemoryNotifier{Clock: adapters.FixedClock{Current: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)}}
		var out bytes.Buffer
		err := runCLI(context.Background(), []string{
			"-mode", "alerts",
			"-file", "testdata/suppliers.json",
			"-as-of", "2026-12-29",
		}, &out, nil, adapters.FileLoader{}, notifier)
		if err != nil {
			t.Fatalf("runCLI alerts failed: %v", err)
		}
		if len(notifier.Receipts()) != 0 {
			t.Fatalf("expected 0 dispatched alerts without approval, got %d", len(notifier.Receipts()))
		}
		if !strings.Contains(out.String(), "PROP-SUP-ALPHA-expiring_critical") {
			t.Fatalf("expected proposal ID in output, got: %s", out.String())
		}
	})

	t.Run("alerts approve without approver fails", func(t *testing.T) {
		notifier := &adapters.InMemoryNotifier{}
		var out bytes.Buffer
		err := runCLI(context.Background(), []string{
			"-mode", "alerts",
			"-file", "testdata/suppliers.json",
			"-as-of", "2026-12-29",
			"-approve",
			"-proposal-id", "PROP-SUP-ALPHA-expiring_critical",
		}, &out, nil, adapters.FileLoader{}, notifier)
		if !errors.Is(err, adapters.ErrEmptyApprover) {
			t.Fatalf("expected ErrEmptyApprover, got %v", err)
		}
		if len(notifier.Receipts()) != 0 {
			t.Fatal("expected no dispatch when approver missing")
		}
	})

	t.Run("alerts approve with valid approver dispatches once", func(t *testing.T) {
		notifier := &adapters.InMemoryNotifier{Clock: adapters.FixedClock{Current: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)}}
		var out bytes.Buffer
		err := runCLI(context.Background(), []string{
			"-mode", "alerts",
			"-file", "testdata/suppliers.json",
			"-as-of", "2026-12-29",
			"-approve",
			"-proposal-id", "PROP-SUP-ALPHA-expiring_critical",
			"-approver", "lead-buyer",
			"-reason", "Escalated for legal review",
			"-format", "json",
		}, &out, nil, adapters.FileLoader{}, notifier)
		if err != nil {
			t.Fatalf("runCLI approved dispatch failed: %v", err)
		}
		if len(notifier.Receipts()) != 1 {
			t.Fatalf("expected 1 receipt, got %d", len(notifier.Receipts()))
		}
	})

	t.Run("agent mode without API key fails cleanly", func(t *testing.T) {
		t.Setenv("GOOGLE_API_KEY", "")
		var out bytes.Buffer
		err := runCLI(context.Background(), []string{
			"-mode", "agent",
			"-file", "testdata/suppliers.json",
		}, &out, nil, adapters.FileLoader{}, nil)
		if !errors.Is(err, ErrMissingAPIKey) {
			t.Fatalf("expected ErrMissingAPIKey, got %v", err)
		}
	})

	t.Run("unsupported mode returns error", func(t *testing.T) {
		var out bytes.Buffer
		err := runCLI(context.Background(), []string{
			"-mode", "purchase",
			"-file", "testdata/suppliers.json",
		}, &out, nil, adapters.FileLoader{}, nil)
		if err == nil {
			t.Fatal("expected error for unsupported mode")
		}
	})
}

func TestFileLoaderMaxBytesAndMissingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.json")
	if err := os.WriteFile(path, []byte("0123456789ABCDEF"), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	loader := adapters.FileLoader{MaxBytes: 8}
	if _, err := loader.Load(context.Background(), path); !errors.Is(err, adapters.ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge, got %v", err)
	}
	if _, err := loader.Load(context.Background(), filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("expected error for missing file")
	}
}
