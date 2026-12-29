package main

import (
	"time"

	"github.com/GhandyP/75-suppliers-procurement/adapters"
)

// AccessContext governs what supplier and contract data a caller may view.
type AccessContext = adapters.AccessPolicy

// Money holds an integer minor-unit amount (for example cents) and an uppercase ISO-4217 currency code.
type Money struct {
	AmountMinor int64  `json:"amountMinor"`
	Currency    string `json:"currency"`
	Formatted   string `json:"formatted,omitempty"`
}

// Price captures a single quoted or contracted line item with source lineage.
type Price struct {
	SKU          string `json:"sku"`
	Description  string `json:"description,omitempty"`
	AmountMinor  int64  `json:"amountMinor"`
	Currency     string `json:"currency"`
	Unit         string `json:"unit,omitempty"`
	SourceID     string `json:"sourceId"`
	Confidential bool   `json:"confidential,omitempty"`
}

// NormalizedPrice pairs the original price with its deterministically converted value in the base currency.
type NormalizedPrice struct {
	SupplierID   string `json:"supplierId"`
	SKU          string `json:"sku"`
	Description  string `json:"description,omitempty"`
	Original     Money  `json:"original"`
	Converted    Money  `json:"converted"`
	Unit         string `json:"unit,omitempty"`
	FXRate       string `json:"fxRate"`
	SourceID     string `json:"sourceId"`
	Confidential bool   `json:"confidential,omitempty"`
}

// Term captures a structured contract term (for example payment_terms or sla_uptime).
type Term struct {
	Key          string `json:"key"`
	Value        string `json:"value"`
	SourceID     string `json:"sourceId"`
	Confidential bool   `json:"confidential,omitempty"`
}

// Evidence links a supplier fact back to a specific contract excerpt or quotation document.
type Evidence struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Excerpt      string `json:"excerpt"`
	DocumentRef  string `json:"documentRef,omitempty"`
	CapturedDate string `json:"capturedDate,omitempty"`
	Confidential bool   `json:"confidential,omitempty"`
}

// Supplier is the read-only input contract for procurement comparison.
type Supplier struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Prices           []Price    `json:"prices"`
	Terms            []Term     `json:"terms"`
	RenewalDate      string     `json:"renewalDate"`
	NoticePeriodDays int        `json:"noticePeriodDays,omitempty"`
	Evidence         []Evidence `json:"evidence"`
}

// SupplierCatalog wraps a JSON fixture of suppliers with optional metadata.
type SupplierCatalog struct {
	AsOfDate     string     `json:"asOfDate,omitempty"`
	BaseCurrency string     `json:"baseCurrency,omitempty"`
	Suppliers    []Supplier `json:"suppliers"`
}

// FieldDifference records a structured difference across suppliers with source lineage.
type FieldDifference struct {
	Field       string            `json:"field"`
	Category    string            `json:"category"` // price | term | renewal_date
	SupplierIDs []string          `json:"supplierIds"`
	Values      map[string]string `json:"values"`
	Summary     string            `json:"summary"`
	SourceIDs   []string          `json:"sourceIds"`
}

// PriceConflict records conflicting prices for the same SKU either within one supplier or across suppliers.
type PriceConflict struct {
	SKU            string            `json:"sku"`
	Scope          string            `json:"scope"` // intra_supplier | cross_supplier
	SupplierIDs    []string          `json:"supplierIds"`
	Currency       string            `json:"currency"`
	MinAmountMinor int64             `json:"minAmountMinor"`
	MaxAmountMinor int64             `json:"maxAmountMinor"`
	DeltaMinor     int64             `json:"deltaMinor"`
	Offers         []NormalizedPrice `json:"offers"`
	SourceIDs      []string          `json:"sourceIds"`
}

// RenewalSeverity orders alert and risk urgency levels.
type RenewalSeverity string

const (
	SeverityInfo     RenewalSeverity = "info"
	SeverityMedium   RenewalSeverity = "medium"
	SeverityHigh     RenewalSeverity = "high"
	SeverityCritical RenewalSeverity = "critical"
)

// RenewalStatus classifies a contract renewal date relative to the evaluation date.
type RenewalStatus string

const (
	RenewalHealthy          RenewalStatus = "healthy"
	RenewalExpiringUpcoming RenewalStatus = "expiring_upcoming" // 31..90 days
	RenewalExpiringWarning  RenewalStatus = "expiring_warning"  // 8..30 days
	RenewalExpiringCritical RenewalStatus = "expiring_critical" // 1..7 days
	RenewalDueToday         RenewalStatus = "due_today"         // 0 days
	RenewalExpired          RenewalStatus = "expired"           // < 0 days
	RenewalMissingDate      RenewalStatus = "missing_date"
	RenewalInvalidDate      RenewalStatus = "invalid_date"
)

// RenewalAlert reports a contract renewal boundary condition requiring human review.
type RenewalAlert struct {
	ID                   string          `json:"id"`
	SupplierID           string          `json:"supplierId"`
	SupplierName         string          `json:"supplierName"`
	RenewalDate          string          `json:"renewalDate"`
	AsOfDate             string          `json:"asOfDate"`
	DaysUntil            int             `json:"daysUntil"`
	NoticePeriodDays     int             `json:"noticePeriodDays,omitempty"`
	NoticeWindowBreached bool            `json:"noticeWindowBreached,omitempty"`
	Status               RenewalStatus   `json:"status"`
	Severity             RenewalSeverity `json:"severity"`
	Message              string          `json:"message"`
	SourceIDs            []string        `json:"sourceIds"`
}

// Risk captures a procurement, data-quality, compliance, or confidentiality risk.
type Risk struct {
	Code        string          `json:"code"`
	Severity    RenewalSeverity `json:"severity"`
	SupplierIDs []string        `json:"supplierIds"`
	Message     string          `json:"message"`
	SourceIDs   []string        `json:"sourceIds"`
}

// SourceRef is the deduplicated evidence citation returned in Comparison.Sources.
type SourceRef struct {
	ID           string `json:"id"`
	SupplierID   string `json:"supplierId"`
	Title        string `json:"title"`
	DocumentRef  string `json:"documentRef,omitempty"`
	CapturedDate string `json:"capturedDate,omitempty"`
}

// Comparison is the deterministic output contract produced by CompareSuppliers.
type Comparison struct {
	AsOfDate       string            `json:"asOfDate"`
	BaseCurrency   string            `json:"baseCurrency"`
	SupplierIDs    []string          `json:"supplierIds"`
	Differences    []FieldDifference `json:"differences"`
	PriceConflicts []PriceConflict   `json:"priceConflicts"`
	Alerts         []RenewalAlert    `json:"alerts"`
	Risks          []Risk            `json:"risks"`
	Sources        []SourceRef       `json:"sources"`
}

// ProposalStatus tracks the human-approval lifecycle of an alert or renewal review proposal.
type ProposalStatus string

const (
	ProposalPendingApproval ProposalStatus = "pending_approval"
	ProposalApprovedSent    ProposalStatus = "approved_sent"
	ProposalRejected        ProposalStatus = "rejected"
)

// AlertProposal is a non-binding draft notification awaiting explicit procurement approval.
// Purchasing and contract modification actions are intentionally absent from this domain.
type AlertProposal struct {
	ID         string              `json:"id"`
	ActionType adapters.ActionType `json:"actionType"`
	Status     ProposalStatus      `json:"status"`
	SupplierID string              `json:"supplierId"`
	AlertID    string              `json:"alertId"`
	Severity   RenewalSeverity     `json:"severity"`
	Channel    string              `json:"channel"`
	Subject    string              `json:"subject"`
	Body       string              `json:"body"`
	SourceIDs  []string            `json:"sourceIds"`
	CreatedAt  time.Time           `json:"createdAt"`
}

// ApprovalDecision captures an explicit human sign-off required before any alert dispatch.
type ApprovalDecision = adapters.Approval

// AlertDispatchResult reports the outcome of dispatching an approved proposal.
type AlertDispatchResult struct {
	ProposalID   string         `json:"proposalId"`
	Status       ProposalStatus `json:"status"`
	Channel      string         `json:"channel"`
	ApproverID   string         `json:"approverId"`
	DispatchedAt time.Time      `json:"dispatchedAt"`
	MessageID    string         `json:"messageId"`
}

// ComparisonOptions configures deterministic comparison execution.
type ComparisonOptions struct {
	AsOf         time.Time
	BaseCurrency string
	Access       AccessContext
	Converter    adapters.CurrencyConverter
}

// ComparisonSummary is the structured output schema for the ADK Gemini agent.
type ComparisonSummary struct {
	ExecutiveSummary string   `json:"executiveSummary"`
	KeyDifferences   []string `json:"keyDifferences"`
	RenewalAlerts    []string `json:"renewalAlerts"`
	ProcurementRisks []string `json:"procurementRisks"`
	CitedSupplierIDs []string `json:"citedSupplierIds"`
	CitedSourceIDs   []string `json:"citedSourceIds"`
	ApprovalRequired bool     `json:"approvalRequired"`
}
