package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/GhandyP/75-suppliers-procurement/adapters"
)

func main() {
	if err := runCLI(context.Background(), os.Args[1:], os.Stdout, os.Stderr, adapters.FileLoader{}, nil); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func runCLI(
	ctx context.Context,
	args []string,
	stdout io.Writer,
	_ io.Writer,
	loader adapters.RawDocumentLoader,
	notifier adapters.NotificationAdapter,
) error {
	fs := flag.NewFlagSet("suppliers-procurement", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	mode := fs.String("mode", "compare", "Execution mode: compare, alerts, or agent")
	filePath := fs.String("file", "testdata/suppliers.json", "Path to supplier catalog JSON fixture")
	baseCurrency := fs.String("base-currency", "", "Target ISO-4217 base currency (defaults to catalog value or USD)")
	asOfFlag := fs.String("as-of", "", "Reference evaluation date in ISO YYYY-MM-DD format")
	confidential := fs.Bool("confidential", false, "Authorize access to confidential supplier fields")
	role := fs.String("role", "procurement-analyst", "Caller role recorded in redaction audit messages")
	format := fs.String("format", "text", "Output format: text or json")
	prompt := fs.String("prompt", "Compare these suppliers, highlight price and renewal differences, and list procurement risks.", "Prompt for ADK agent mode")
	modelName := fs.String("model", "", "Gemini model override (or ADK_MODEL env var)")
	channel := fs.String("channel", "procurement-alerts", "Notification channel for alert proposals")
	approve := fs.Bool("approve", false, "Explicitly approve dispatching one alert proposal")
	proposalID := fs.String("proposal-id", "", "Proposal ID to approve when -approve is set")
	approver := fs.String("approver", "", "Approver ID required when -approve is set")
	reason := fs.String("reason", "", "Optional approval rationale")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if loader == nil {
		loader = adapters.FileLoader{}
	}
	raw, err := loader.Load(ctx, *filePath)
	if err != nil {
		return fmt.Errorf("load fixture %q: %w", *filePath, err)
	}
	var catalog SupplierCatalog
	if err := json.Unmarshal(raw, &catalog); err != nil {
		return fmt.Errorf("parse fixture %q: %w", *filePath, err)
	}

	asOf, err := defaultAsOfTime(catalog, *asOfFlag)
	if err != nil {
		return err
	}
	targetCurrency := strings.TrimSpace(*baseCurrency)
	if targetCurrency == "" {
		targetCurrency = catalog.BaseCurrency
	}
	opts := ComparisonOptions{
		AsOf:         asOf,
		BaseCurrency: targetCurrency,
		Access: AccessContext{
			Role:              *role,
			AllowConfidential: *confidential,
		},
		Converter: adapters.DefaultFXConverter(),
	}

	switch strings.ToLower(strings.TrimSpace(*mode)) {
	case "compare":
		comp, err := CompareSuppliers(catalog.Suppliers, opts)
		if err != nil {
			return err
		}
		return renderComparison(stdout, comp, *format)

	case "alerts":
		comp, err := CompareSuppliers(catalog.Suppliers, opts)
		if err != nil {
			return err
		}
		proposals := BuildAlertProposals(comp, asOf, *channel)
		if *approve {
			if notifier == nil {
				notifier = &adapters.InMemoryNotifier{Clock: adapters.FixedClock{Current: time.Now().UTC()}}
			}
			return dispatchApprovedProposal(ctx, stdout, notifier, proposals, *proposalID, *approver, *reason, *format)
		}
		return renderProposals(stdout, comp.AsOfDate, proposals, *format)

	case "agent":
		llm, err := NewGeminiModel(ctx, *modelName)
		if err != nil {
			return err
		}
		toolkit := NewProcurementToolkit(catalog.Suppliers, opts, *channel)
		report, err := RunRenewalAlertSession(ctx, llm, toolkit, "cli-user", "cli-renewal-session", *prompt)
		if err != nil {
			return err
		}
		return renderJSONOrText(stdout, report, report.FinalText, *format)

	default:
		return fmt.Errorf("unsupported mode %q (expected compare, alerts, or agent)", *mode)
	}
}

func dispatchApprovedProposal(
	ctx context.Context,
	w io.Writer,
	notifier adapters.NotificationAdapter,
	proposals []AlertProposal,
	proposalID, approver, reason, format string,
) error {
	targetID := strings.TrimSpace(proposalID)
	var selected *AlertProposal
	for i := range proposals {
		if proposals[i].ID == targetID {
			selected = &proposals[i]
			break
		}
	}
	if selected == nil {
		return fmt.Errorf("proposal %q not found", targetID)
	}
	req := adapters.DispatchRequest{
		ProposalID: selected.ID,
		ActionType: selected.ActionType,
		Status:     string(selected.Status),
		SupplierID: selected.SupplierID,
		Channel:    selected.Channel,
		Subject:    selected.Subject,
		Body:       selected.Body,
		SourceIDs:  selected.SourceIDs,
	}
	approval := &adapters.Approval{
		ProposalID: targetID,
		Approved:   true,
		ApproverID: approver,
		Reason:     reason,
		DecisionAt: time.Now().UTC(),
	}
	receipt, err := notifier.SendApproved(ctx, req, approval)
	if err != nil {
		return err
	}
	result := AlertDispatchResult{
		ProposalID:   receipt.ProposalID,
		Status:       ProposalApprovedSent,
		Channel:      receipt.Channel,
		ApproverID:   receipt.ApproverID,
		DispatchedAt: receipt.DispatchedAt,
		MessageID:    receipt.MessageID,
	}
	text := fmt.Sprintf("Approved alert dispatched: %s -> %s (approver=%s, message=%s)\n", result.ProposalID, result.Channel, result.ApproverID, result.MessageID)
	return renderJSONOrText(w, result, text, format)
}

func renderComparison(w io.Writer, comp Comparison, format string) error {
	if strings.EqualFold(format, "json") {
		return writeJSON(w, comp)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Suppliers & Procurement Comparison (as of %s, base %s)\n", comp.AsOfDate, comp.BaseCurrency)
	fmt.Fprintf(&b, "Suppliers: %s\n\n", strings.Join(comp.SupplierIDs, ", "))

	fmt.Fprintf(&b, "Price Conflicts (%d):\n", len(comp.PriceConflicts))
	for _, c := range comp.PriceConflicts {
		fmt.Fprintf(&b, "  - [%s] %s (%s): %s to %s (delta %s) | sources: %s\n",
			c.Scope, c.SKU, strings.Join(c.SupplierIDs, ", "),
			FormatMoney(c.MinAmountMinor, c.Currency), FormatMoney(c.MaxAmountMinor, c.Currency), FormatMoney(c.DeltaMinor, c.Currency),
			strings.Join(c.SourceIDs, ", "))
	}

	fmt.Fprintf(&b, "\nDifferences (%d):\n", len(comp.Differences))
	for _, d := range comp.Differences {
		fmt.Fprintf(&b, "  - [%s] %s: %s | sources: %s\n", d.Category, d.Field, d.Summary, strings.Join(d.SourceIDs, ", "))
	}

	fmt.Fprintf(&b, "\nRenewal Alerts (%d):\n", len(comp.Alerts))
	for _, a := range comp.Alerts {
		fmt.Fprintf(&b, "  - [%s/%s] %s: %s | sources: %s\n", a.Severity, a.Status, a.SupplierID, a.Message, strings.Join(a.SourceIDs, ", "))
	}

	fmt.Fprintf(&b, "\nRisks (%d):\n", len(comp.Risks))
	for _, r := range comp.Risks {
		fmt.Fprintf(&b, "  - [%s] %s (%s): %s\n", r.Severity, r.Code, strings.Join(r.SupplierIDs, ", "), r.Message)
	}

	fmt.Fprintf(&b, "\nSources (%d):\n", len(comp.Sources))
	for _, s := range comp.Sources {
		fmt.Fprintf(&b, "  - %s (%s): %s [%s]\n", s.ID, s.SupplierID, s.Title, s.DocumentRef)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func renderProposals(w io.Writer, asOf string, proposals []AlertProposal, format string) error {
	if strings.EqualFold(format, "json") {
		return writeJSON(w, proposals)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Pending Renewal Alert Proposals (as of %s) — NO alerts dispatched\n", asOf)
	for _, p := range proposals {
		fmt.Fprintf(&b, "  - %s [%s/%s] %s -> #%s (status=%s)\n", p.ID, p.Severity, p.ActionType, p.SupplierID, p.Channel, p.Status)
	}
	fmt.Fprintf(&b, "\nTo approve and dispatch one proposal, rerun with:\n  -mode alerts -approve -proposal-id <ID> -approver <USER>\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func renderJSONOrText(w io.Writer, payload any, text string, format string) error {
	if strings.EqualFold(format, "json") {
		return writeJSON(w, payload)
	}
	_, err := io.WriteString(w, text)
	return err
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
