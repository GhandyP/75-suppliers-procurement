package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
	"google.golang.org/genai"

	"github.com/GhandyP/75-suppliers-procurement/adapters"
)

const (
	defaultModelName = "gemini-flash-latest"
	appName          = "case_75_suppliers_procurement"
)

// ErrMissingAPIKey is returned when Gemini agent mode is invoked without GOOGLE_API_KEY.
var ErrMissingAPIKey = errors.New("GOOGLE_API_KEY is required for live Gemini agent mode (use -mode compare or -mode alerts for offline execution)")

// allowedReadOnlyTools defines the immutable allowlist enforced by ReadOnlyToolGuard.
// Purchasing, price edits, contract updates, and alert dispatch tools are intentionally absent.
var allowedReadOnlyTools = map[string]bool{
	"list_suppliers":      true,
	"get_supplier":        true,
	"compare_suppliers":   true,
	"get_renewal_alerts":  true,
	"draft_renewal_alert": true,
}

// IsReadOnlyTool reports whether name is permitted by the procurement read-only boundary.
func IsReadOnlyTool(name string) bool {
	return allowedReadOnlyTools[name]
}

// ReadOnlyToolGuard blocks any tool outside allowedReadOnlyTools before execution.
func ReadOnlyToolGuard(_ agent.Context, t tool.Tool, _ map[string]any) (map[string]any, error) {
	if t == nil {
		return nil, errors.New("tool call blocked: nil tool")
	}
	if !IsReadOnlyTool(t.Name()) {
		return nil, fmt.Errorf("tool %q blocked by read-only procurement boundary", t.Name())
	}
	return nil, nil
}

// ComparisonOutputSchema returns the structured JSON schema required from the ADK agent.
func ComparisonOutputSchema() *genai.Schema {
	return &genai.Schema{
		Type: genai.TypeObject,
		Properties: map[string]*genai.Schema{
			"executiveSummary": {Type: genai.TypeString, Description: "Concise procurement comparison summary."},
			"keyDifferences":   {Type: genai.TypeArray, Items: &genai.Schema{Type: genai.TypeString}, Description: "Normalized price, term, and renewal differences with supplier and source IDs."},
			"renewalAlerts":    {Type: genai.TypeArray, Items: &genai.Schema{Type: genai.TypeString}, Description: "Contract renewal boundary alerts and notice-period warnings."},
			"procurementRisks": {Type: genai.TypeArray, Items: &genai.Schema{Type: genai.TypeString}, Description: "Conflicts, missing dates/terms, and confidentiality redactions."},
			"citedSupplierIds": {Type: genai.TypeArray, Items: &genai.Schema{Type: genai.TypeString}, Description: "Supplier IDs cited in the comparison."},
			"citedSourceIds":   {Type: genai.TypeArray, Items: &genai.Schema{Type: genai.TypeString}, Description: "Evidence source IDs supporting the summary."},
			"approvalRequired": {Type: genai.TypeBoolean, Description: "Always true before sending alerts or initiating renewal reviews."},
		},
		Required: []string{
			"executiveSummary",
			"keyDifferences",
			"renewalAlerts",
			"procurementRisks",
			"citedSupplierIds",
			"citedSourceIds",
			"approvalRequired",
		},
	}
}

// ProcurementToolkit backs the ADK read-only tools with pre-filtered supplier data.
type ProcurementToolkit struct {
	suppliers    []Supplier
	options      ComparisonOptions
	redactions   map[string]int
	channel      string
	mu           sync.Mutex
	draftedProps []AlertProposal
}

// NewProcurementToolkit filters confidential data strictly at construction time so
// unauthorized records never reach any tool response or LLM context.
func NewProcurementToolkit(suppliers []Supplier, opts ComparisonOptions, channel string) *ProcurementToolkit {
	filtered, redactions := FilterSuppliersByAccess(suppliers, opts.Access)
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].ID < filtered[j].ID
	})
	if strings.TrimSpace(channel) == "" {
		channel = "procurement-alerts"
	}
	return &ProcurementToolkit{
		suppliers:  filtered,
		options:    opts,
		redactions: redactions,
		channel:    channel,
	}
}

// DraftedProposals returns a snapshot of pending-approval alert proposals drafted during the session.
func (k *ProcurementToolkit) DraftedProposals() []AlertProposal {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]AlertProposal, len(k.draftedProps))
	copy(out, k.draftedProps)
	return out
}

type emptyArgs struct{}

type supplierSummaryItem struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	RenewalDate      string `json:"renewalDate"`
	NoticePeriodDays int    `json:"noticePeriodDays,omitempty"`
	PriceCount       int    `json:"priceCount"`
	TermCount        int    `json:"termCount"`
	EvidenceCount    int    `json:"evidenceCount"`
	RedactedFields   int    `json:"redactedFields,omitempty"`
}

type listSuppliersResult struct {
	Suppliers []supplierSummaryItem `json:"suppliers"`
}

type getSupplierArgs struct {
	SupplierID string `json:"supplierId"`
}

type draftAlertArgs struct {
	SupplierID string `json:"supplierId"`
	Channel    string `json:"channel,omitempty"`
}

type alertsResult struct {
	AsOfDate string         `json:"asOfDate"`
	Alerts   []RenewalAlert `json:"alerts"`
}

// compare runs CompareSuppliers on pre-filtered suppliers and re-attaches
// confidential_data_redacted risks preserved from toolkit construction.
func (k *ProcurementToolkit) compare() (Comparison, error) {
	comp, err := CompareSuppliers(k.suppliers, k.options)
	if err != nil {
		return Comparison{}, err
	}
	for _, s := range k.suppliers {
		if count := k.redactions[s.ID]; count > 0 {
			comp.Risks = append(comp.Risks, newRedactionRisk(s.ID, count, k.options.Access.Role))
		}
	}
	return comp, nil
}

func (k *ProcurementToolkit) buildTools() ([]tool.Tool, error) {
	listTool, err := functiontool.New(functiontool.Config{
		Name:        "list_suppliers",
		Description: "List visible suppliers (IDs, renewal dates, and field counts). Confidential fields are already excluded when unauthorized.",
	}, func(_ agent.Context, _ emptyArgs) (listSuppliersResult, error) {
		items := make([]supplierSummaryItem, 0, len(k.suppliers))
		for _, s := range k.suppliers {
			items = append(items, supplierSummaryItem{
				ID:               s.ID,
				Name:             s.Name,
				RenewalDate:      s.RenewalDate,
				NoticePeriodDays: s.NoticePeriodDays,
				PriceCount:       len(s.Prices),
				TermCount:        len(s.Terms),
				EvidenceCount:    len(s.Evidence),
				RedactedFields:   k.redactions[s.ID],
			})
		}
		return listSuppliersResult{Suppliers: items}, nil
	})
	if err != nil {
		return nil, err
	}

	getTool, err := functiontool.New(functiontool.Config{
		Name:        "get_supplier",
		Description: "Retrieve read-only details and evidence excerpts for one supplier by ID.",
	}, func(_ agent.Context, args getSupplierArgs) (Supplier, error) {
		target := strings.TrimSpace(args.SupplierID)
		for _, s := range k.suppliers {
			if s.ID == target {
				return s, nil
			}
		}
		return Supplier{}, fmt.Errorf("supplier %q not found", target)
	})
	if err != nil {
		return nil, err
	}

	compareTool, err := functiontool.New(functiontool.Config{
		Name:        "compare_suppliers",
		Description: "Run deterministic currency/date normalization and compare all visible suppliers, returning differences, price conflicts, renewal alerts, risks, and source IDs.",
	}, func(_ agent.Context, _ emptyArgs) (Comparison, error) {
		return k.compare()
	})
	if err != nil {
		return nil, err
	}

	alertsTool, err := functiontool.New(functiontool.Config{
		Name:        "get_renewal_alerts",
		Description: "Return deterministic contract renewal boundary alerts and notice-period window breaches.",
	}, func(_ agent.Context, _ emptyArgs) (alertsResult, error) {
		comp, err := k.compare()
		if err != nil {
			return alertsResult{}, err
		}
		return alertsResult{AsOfDate: comp.AsOfDate, Alerts: comp.Alerts}, nil
	})
	if err != nil {
		return nil, err
	}

	draftTool, err := functiontool.New(functiontool.Config{
		Name:        "draft_renewal_alert",
		Description: "Create a non-binding pending_approval renewal alert proposal for human review. Does NOT send notifications, purchase, or modify contracts.",
	}, func(_ agent.Context, args draftAlertArgs) (AlertProposal, error) {
		comp, err := k.compare()
		if err != nil {
			return AlertProposal{}, err
		}
		createdAt := k.options.AsOf
		if createdAt.IsZero() {
			if parsed, parseErr := adapters.ParseISODate(comp.AsOfDate); parseErr == nil {
				createdAt = parsed
			}
		}
		channel := strings.TrimSpace(args.Channel)
		if channel == "" {
			channel = k.channel
		}
		target := strings.TrimSpace(args.SupplierID)
		for _, prop := range BuildAlertProposals(comp, createdAt, channel) {
			if prop.SupplierID == target {
				k.mu.Lock()
				k.draftedProps = append(k.draftedProps, prop)
				k.mu.Unlock()
				return prop, nil
			}
		}
		return AlertProposal{}, fmt.Errorf("no renewal alert available for supplier %q", target)
	})
	if err != nil {
		return nil, err
	}

	return []tool.Tool{listTool, getTool, compareTool, alertsTool, draftTool}, nil
}

// NewProcurementAgent builds an ADK Go v2 LLMAgent restricted strictly to read-only procurement tools.
func NewProcurementAgent(llm model.LLM, toolkit *ProcurementToolkit) (agent.Agent, error) {
	if llm == nil {
		return nil, errors.New("LLM model is required")
	}
	if toolkit == nil {
		return nil, errors.New("procurement toolkit is required")
	}
	tools, err := toolkit.buildTools()
	if err != nil {
		return nil, fmt.Errorf("build procurement tools: %w", err)
	}
	return llmagent.New(llmagent.Config{
		Name:        appName,
		Description: "Read-only suppliers and procurement comparison agent with renewal alerting and source lineage.",
		Model:       llm,
		Instruction: "Compare supplier facts and contract excerpts using the read-only tools. Preserve every supplier ID and source ID. Never propose automatic purchases or contract changes; always set approvalRequired to true.",
		Tools:       tools,
		BeforeToolCallbacks: []llmagent.BeforeToolCallback{
			ReadOnlyToolGuard,
		},
		OutputSchema:             ComparisonOutputSchema(),
		OutputKey:                "comparison_summary",
		DisallowTransferToParent: true,
		DisallowTransferToPeers:  true,
	})
}

// SessionReport captures the output and renewal-alert session metadata from one ADK run.
type SessionReport struct {
	SessionID        string          `json:"sessionId"`
	FinalText        string          `json:"finalText"`
	Summary          json.RawMessage `json:"summary,omitempty"`
	AlertCount       int             `json:"alertCount"`
	SupplierIDs      []string        `json:"supplierIds"`
	PendingProposals []AlertProposal `json:"pendingProposals,omitempty"`
	ApprovalRequired bool            `json:"approvalRequired"`
}

// RunRenewalAlertSession runs the ADK agent inside an in-memory session pre-seeded with renewal alert state.
func RunRenewalAlertSession(ctx context.Context, llm model.LLM, toolkit *ProcurementToolkit, userID, sessionID, prompt string) (SessionReport, error) {
	if strings.TrimSpace(userID) == "" {
		userID = "procurement-user"
	}
	if strings.TrimSpace(prompt) == "" {
		prompt = "Compare these suppliers, highlight price and renewal differences, and list procurement risks."
	}

	comp, err := toolkit.compare()
	if err != nil {
		return SessionReport{}, err
	}
	ag, err := NewProcurementAgent(llm, toolkit)
	if err != nil {
		return SessionReport{}, err
	}

	sessionSvc := session.InMemoryService()
	r, err := runner.New(runner.Config{
		AppName:           appName,
		Agent:             ag,
		SessionService:    sessionSvc,
		AutoCreateSession: true,
	})
	if err != nil {
		return SessionReport{}, fmt.Errorf("create ADK runner: %w", err)
	}

	userMsg := genai.NewContentFromText(prompt, genai.RoleUser)
	stateDelta := map[string]any{
		"as_of_date":        comp.AsOfDate,
		"base_currency":     comp.BaseCurrency,
		"supplier_count":    len(comp.SupplierIDs),
		"renewal_alerts":    len(comp.Alerts),
		"approval_required": true,
	}

	var finalText strings.Builder
	for event, runErr := range r.Run(ctx, userID, sessionID, userMsg, agent.RunConfig{}, runner.WithStateDelta(stateDelta)) {
		if runErr != nil {
			return SessionReport{}, runErr
		}
		if event == nil {
			continue
		}
		if event.Content != nil && event.IsFinalResponse() {
			for _, part := range event.Content.Parts {
				if part != nil && part.Text != "" {
					finalText.WriteString(part.Text)
				}
			}
		}
	}

	report := SessionReport{
		SessionID:        sessionID,
		FinalText:        finalText.String(),
		AlertCount:       len(comp.Alerts),
		SupplierIDs:      comp.SupplierIDs,
		PendingProposals: toolkit.DraftedProposals(),
		ApprovalRequired: true,
	}
	if json.Valid([]byte(report.FinalText)) {
		report.Summary = json.RawMessage(report.FinalText)
	}
	return report, nil
}

// NewGeminiModel initializes a Gemini model using GOOGLE_API_KEY from the environment.
func NewGeminiModel(ctx context.Context, modelName string) (model.LLM, error) {
	apiKey := strings.TrimSpace(os.Getenv("GOOGLE_API_KEY"))
	if apiKey == "" {
		return nil, ErrMissingAPIKey
	}
	if strings.TrimSpace(modelName) == "" {
		modelName = strings.TrimSpace(os.Getenv("ADK_MODEL"))
	}
	if modelName == "" {
		modelName = defaultModelName
	}
	return gemini.NewModel(ctx, modelName, &genai.ClientConfig{
		APIKey:  apiKey,
		Backend: genai.BackendGeminiAPI,
	})
}

func defaultAsOfTime(catalog SupplierCatalog, flagValue string) (time.Time, error) {
	if trimmed := strings.TrimSpace(flagValue); trimmed != "" {
		return adapters.ParseISODate(trimmed)
	}
	if trimmed := strings.TrimSpace(catalog.AsOfDate); trimmed != "" {
		return adapters.ParseISODate(trimmed)
	}
	return adapters.NormalizeDateOnly(adapters.SystemClock{}.Now()), nil
}
