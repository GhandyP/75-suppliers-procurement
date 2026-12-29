package adapters

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Domain boundary sentinel errors.
var (
	ErrApprovalRequired       = errors.New("explicit human approval is required before dispatch")
	ErrInvalidActionType      = errors.New("action type is not permitted; purchasing and contract changes are forbidden")
	ErrProposalMismatch       = errors.New("approval proposal ID does not match the dispatch request")
	ErrEmptyApprover          = errors.New("approver ID is required for human-approved actions")
	ErrInvalidProposalState   = errors.New("proposal must be in pending_approval state")
	ErrDuplicateDispatch      = errors.New("proposal has already been dispatched")
	ErrInvalidCurrency        = errors.New("currency must be a 3-letter ISO-4217 code")
	ErrUnsupportedFXPair      = errors.New("unsupported currency conversion pair")
	ErrInvalidDate            = errors.New("date must use ISO YYYY-MM-DD format")
	ErrConfidentialDenied     = errors.New("confidential supplier data access is denied")
	ErrFileTooLarge           = errors.New("input file exceeds maximum allowed size")
	ErrInvalidDecisionTime    = errors.New("approval decision timestamp is required")
	ErrEmptyProposalID        = errors.New("proposal ID is required")
	ErrEmptyChannel           = errors.New("notification channel is required")
	ErrEmptyFXRate            = errors.New("FX rate must be strictly positive")
	ErrReadOnlyBoundary       = errors.New("procurement adapter is read-only")
	defaultMaxFixtureBytes    = int64(5 << 20) // 5 MiB
	allowedActionTypes        = map[ActionType]bool{ActionRenewalAlert: true, ActionRenewalReviewRequest: true}
	utcLocation               = time.UTC
)

// AccessPolicy declares whether a caller may access confidential procurement fields.
type AccessPolicy struct {
	Role              string `json:"role"`
	AllowConfidential bool   `json:"allowConfidential"`
}

// ActionType restricts outbound notifications to read-only review/alert workflows.
// Purchasing and contract modification actions do not exist by design.
type ActionType string

const (
	ActionRenewalAlert         ActionType = "renewal_alert"
	ActionRenewalReviewRequest ActionType = "renewal_review_request"
)

// Clock supplies deterministic UTC timestamps across adapters and tests.
type Clock interface {
	Now() time.Time
}

// SystemClock returns the current wall-clock time in UTC.
type SystemClock struct{}

// Now returns time.Now().UTC().
func (SystemClock) Now() time.Time { return time.Now().UTC() }

// FixedClock returns a fixed UTC timestamp for reproducible comparisons and tests.
type FixedClock struct {
	Current time.Time
}

// Now returns the configured fixed timestamp normalized to UTC.
func (c FixedClock) Now() time.Time { return c.Current.UTC() }

// ParseISODate validates and parses a strict YYYY-MM-DD date at midnight UTC.
func ParseISODate(raw string) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) != 10 {
		return time.Time{}, fmt.Errorf("%w: got %q", ErrInvalidDate, raw)
	}
	parsed, err := time.ParseInLocation("2006-01-02", trimmed, utcLocation)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: got %q: %v", ErrInvalidDate, raw, err)
	}
	// Reject rollover/non-canonical representations.
	if parsed.Format("2006-01-02") != trimmed {
		return time.Time{}, fmt.Errorf("%w: got %q", ErrInvalidDate, raw)
	}
	return parsed.UTC(), nil
}

// NormalizeDateOnly truncates a timestamp to UTC midnight.
func NormalizeDateOnly(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, utcLocation)
}

// NormalizeCurrency validates and uppercases a 3-letter ASCII ISO-4217 code.
func NormalizeCurrency(code string) (string, error) {
	trimmed := strings.ToUpper(strings.TrimSpace(code))
	if len(trimmed) != 3 {
		return "", fmt.Errorf("%w: got %q", ErrInvalidCurrency, code)
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 'A' || trimmed[i] > 'Z' {
			return "", fmt.Errorf("%w: got %q", ErrInvalidCurrency, code)
		}
	}
	return trimmed, nil
}

// CurrencyConverter converts minor-unit integer amounts deterministically between ISO currencies.
type CurrencyConverter interface {
	ConvertMinor(amountMinor int64, fromCurrency, toCurrency string) (convertedMinor int64, rate string, err error)
	SupportedCurrencies() []string
}

// StaticFXConverter converts amounts via exact rational arithmetic (math/big.Rat)
// anchored to a base currency map (1 unit of currency == rate units of USD).
// Rounding is deterministic half-away-from-zero to integer minor units.
type StaticFXConverter struct {
	usdRates map[string]*big.Rat
}

// DefaultFXConverter returns a deterministic reference FX table anchored to USD.
// Rates are illustrative offline reference values for reproducible portfolio demos and tests.
func DefaultFXConverter() *StaticFXConverter {
	conv, _ := NewStaticFXConverter(map[string]string{
		"USD": "1",
		"EUR": "1.0850",
		"GBP": "1.2650",
		"CAD": "0.7350",
		"MXN": "0.0580",
	})
	return conv
}

// NewStaticFXConverter constructs a StaticFXConverter from exact decimal rate strings (1 currency = rate USD).
func NewStaticFXConverter(ratesToUSD map[string]string) (*StaticFXConverter, error) {
	parsed := make(map[string]*big.Rat, len(ratesToUSD))
	for rawCode, rawRate := range ratesToUSD {
		code, err := NormalizeCurrency(rawCode)
		if err != nil {
			return nil, err
		}
		r, ok := new(big.Rat).SetString(strings.TrimSpace(rawRate))
		if !ok || r.Sign() <= 0 {
			return nil, fmt.Errorf("%w: %s=%q", ErrEmptyFXRate, code, rawRate)
		}
		parsed[code] = r
	}
	return &StaticFXConverter{usdRates: parsed}, nil
}

// SupportedCurrencies returns the sorted list of configured ISO-4217 currency codes.
func (c *StaticFXConverter) SupportedCurrencies() []string {
	out := make([]string, 0, len(c.usdRates))
	for code := range c.usdRates {
		out = append(out, code)
	}
	sort.Strings(out)
	return out
}

// ConvertMinor converts an integer minor-unit amount using exact rational math and half-away-from-zero rounding.
func (c *StaticFXConverter) ConvertMinor(amountMinor int64, fromCurrency, toCurrency string) (int64, string, error) {
	from, err := NormalizeCurrency(fromCurrency)
	if err != nil {
		return 0, "", err
	}
	to, err := NormalizeCurrency(toCurrency)
	if err != nil {
		return 0, "", err
	}
	if from == to {
		return amountMinor, "1.000000", nil
	}
	fromRate, ok := c.usdRates[from]
	if !ok {
		return 0, "", fmt.Errorf("%w: %s -> %s (missing %s)", ErrUnsupportedFXPair, from, to, from)
	}
	toRate, ok := c.usdRates[to]
	if !ok {
		return 0, "", fmt.Errorf("%w: %s -> %s (missing %s)", ErrUnsupportedFXPair, from, to, to)
	}

	pairRate := new(big.Rat).Quo(fromRate, toRate)
	converted := new(big.Rat).Mul(big.NewRat(amountMinor, 1), pairRate)
	rounded, err := roundHalfAwayFromZero(converted)
	if err != nil {
		return 0, "", err
	}
	return rounded, pairRate.FloatString(6), nil
}

func roundHalfAwayFromZero(r *big.Rat) (int64, error) {
	neg := r.Sign() < 0
	abs := new(big.Rat).Abs(r)
	num := abs.Num()
	den := abs.Denom()

	quot, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	// Check if 2*rem >= den for half-away-from-zero rounding.
	twiceRem := new(big.Int).Lsh(rem, 1)
	if twiceRem.Cmp(den) >= 0 {
		quot.Add(quot, big.NewInt(1))
	}
	if neg {
		quot.Neg(quot)
	}
	if !quot.IsInt64() {
		return 0, errors.New("converted minor-unit amount overflows int64")
	}
	return quot.Int64(), nil
}

// RawDocumentLoader reads procurement fixture bytes from a read-only source.
type RawDocumentLoader interface {
	Load(ctx context.Context, path string) ([]byte, error)
}

// FileLoader reads local procurement JSON files with a bounded size limit.
type FileLoader struct {
	MaxBytes int64
}

// Load reads the file at path cleanly without mutating anything on disk.
func (l FileLoader) Load(ctx context.Context, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	maxBytes := l.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxFixtureBytes
	}
	cleanPath := filepath.Clean(path)
	f, err := os.Open(cleanPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	limited := io.LimitReader(f, maxBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: limit %d bytes", ErrFileTooLarge, maxBytes)
	}
	return data, nil
}

// Approval represents an explicit human decision required before dispatching a renewal alert or review request.
type Approval struct {
	ProposalID string    `json:"proposalId"`
	Approved   bool      `json:"approved"`
	ApproverID string    `json:"approverId"`
	Reason     string    `json:"reason,omitempty"`
	DecisionAt time.Time `json:"decisionAt"`
}

// DispatchRequest carries a pending renewal alert or review notification to a NotificationAdapter.
type DispatchRequest struct {
	ProposalID string     `json:"proposalId"`
	ActionType ActionType `json:"actionType"`
	Status     string     `json:"status"`
	SupplierID string     `json:"supplierId"`
	Channel    string     `json:"channel"`
	Subject    string     `json:"subject"`
	Body       string     `json:"body"`
	SourceIDs  []string   `json:"sourceIds"`
}

// DispatchReceipt proves a notification was recorded only after human approval passed validation.
type DispatchReceipt struct {
	ProposalID   string    `json:"proposalId"`
	Channel      string    `json:"channel"`
	ApproverID   string    `json:"approverId"`
	DispatchedAt time.Time `json:"dispatchedAt"`
	MessageID    string    `json:"messageId"`
}

// NotificationAdapter only supports explicitly human-approved renewal notifications.
type NotificationAdapter interface {
	SendApproved(ctx context.Context, req DispatchRequest, approval *Approval) (DispatchReceipt, error)
}

// ValidateApproval enforces the human-in-the-loop gate before any outbound notification.
func ValidateApproval(req DispatchRequest, approval *Approval) error {
	if strings.TrimSpace(req.ProposalID) == "" {
		return ErrEmptyProposalID
	}
	if !allowedActionTypes[req.ActionType] {
		return fmt.Errorf("%w: %q", ErrInvalidActionType, req.ActionType)
	}
	if req.Status != "pending_approval" {
		return fmt.Errorf("%w: got %q", ErrInvalidProposalState, req.Status)
	}
	if strings.TrimSpace(req.Channel) == "" {
		return ErrEmptyChannel
	}
	if approval == nil || !approval.Approved {
		return ErrApprovalRequired
	}
	if approval.ProposalID != req.ProposalID {
		return fmt.Errorf("%w: request=%q approval=%q", ErrProposalMismatch, req.ProposalID, approval.ProposalID)
	}
	if strings.TrimSpace(approval.ApproverID) == "" {
		return ErrEmptyApprover
	}
	if approval.DecisionAt.IsZero() {
		return ErrInvalidDecisionTime
	}
	return nil
}

// InMemoryNotifier is a thread-safe recording NotificationAdapter for demos, CLI dry runs, and tests.
type InMemoryNotifier struct {
	Clock Clock

	mu      sync.Mutex
	seen    map[string]bool
	records []DispatchReceipt
}

// SendApproved validates explicit approval and records the outbound alert receipt once per proposal ID.
func (n *InMemoryNotifier) SendApproved(ctx context.Context, req DispatchRequest, approval *Approval) (DispatchReceipt, error) {
	if err := ctx.Err(); err != nil {
		return DispatchReceipt{}, err
	}
	if err := ValidateApproval(req, approval); err != nil {
		return DispatchReceipt{}, err
	}
	clock := n.Clock
	if clock == nil {
		clock = SystemClock{}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.seen == nil {
		n.seen = make(map[string]bool)
	}
	if n.seen[req.ProposalID] {
		return DispatchReceipt{}, fmt.Errorf("%w: %q", ErrDuplicateDispatch, req.ProposalID)
	}
	n.seen[req.ProposalID] = true
	receipt := DispatchReceipt{
		ProposalID:   req.ProposalID,
		Channel:      req.Channel,
		ApproverID:   strings.TrimSpace(approval.ApproverID),
		DispatchedAt: clock.Now().UTC(),
		MessageID:    fmt.Sprintf("msg-%04d", len(n.records)+1),
	}
	n.records = append(n.records, receipt)
	return receipt, nil
}

// Receipts returns a copy of all dispatched receipts.
func (n *InMemoryNotifier) Receipts() []DispatchReceipt {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]DispatchReceipt, len(n.records))
	copy(out, n.records)
	return out
}
