# 75 — Suppliers and Procurement

A standalone Go application built with **Google ADK Go v2** (`google.golang.org/adk/v2` `v2.11.0`) that compares supplier facts, normalizes currencies and contract renewal dates deterministically, enforces confidentiality and evidence lineage, and keeps every outbound alert or renewal review action strictly behind **explicit human approval**.

> **Safety boundary:** Purchasing, price updates, and contract modifications do not exist in the domain API or agent toolset. Outbound notifications require a matching, timestamped human approval decision.

## Architecture

```mermaid
flowchart LR
    CLI["CLI (main.go)"] --> Loader["adapters.FileLoader (read-only)"]
    Loader --> Compare["CompareSuppliers (comparison.go)"]
    Compare --> FX["adapters.StaticFXConverter (math/big.Rat)"]
    Compare --> Access["Confidentiality Filter (AccessPolicy)"]
    Compare --> Lineage["Source & Supplier ID Lineage"]
    CLI --> Agent["ADK Go v2 Agent (agent.go)"]
    Agent --> Guard["BeforeToolCallback (read-only allowlist)"]
    Guard --> Tools["Read-only Function Tools"]
    Tools --> Compare
    Agent --> Session["InMemory Session Service (renewal alerts)"]
    CLI --> Gate["adapters.ValidateApproval"]
    Gate --> Notifier["adapters.InMemoryNotifier (approved only)"]
```

## Features

- **Deterministic currency normalization:** Integer minor-unit amounts (`amountMinor`) converted via exact rational arithmetic (`math/big.Rat`) with deterministic half-away-from-zero rounding and explicit FX rates (`adapters.StaticFXConverter`).
- **Strict ISO-4217 & ISO date validation:** Rejects malformed currencies, unsupported FX pairs, non-ISO dates, and calendar rollovers (such as `2026-02-30`).
- **Intra- and cross-supplier price conflict detection:** Groups normalized offers by SKU and flags conflicting quotes across addenda or suppliers with min, max, delta, supplier IDs, and source IDs.
- **Renewal boundary alerts & notice windows:** Evaluates contract dates against an explicit UTC `asOf` date across `missing_date`, `invalid_date`, `expired` (`<0d`), `due_today` (`0d`), `expiring_critical` (`1..7d`), `expiring_warning` (`8..30d`), `expiring_upcoming` (`31..90d`), and `healthy` (`>90d`), escalating when `noticePeriodDays` is breached.
- **Evidence lineage:** Every difference, price conflict, renewal alert, and risk preserves supplier IDs and source/evidence IDs.
- **Confidential access enforcement:** Fields marked `confidential: true` (prices, terms, and evidence excerpts) are filtered before comparison and before any ADK tool response reaches the model when `AllowConfidential` is false, emitting a `confidential_data_redacted` risk.
- **ADK Go v2 read-only agent:** Exposes only `list_suppliers`, `get_supplier`, `compare_suppliers`, `get_renewal_alerts`, and `draft_renewal_alert`, guarded by a `BeforeToolCallback` allowlist, structured `OutputSchema` (`ComparisonSummary`), and an in-memory renewal-alert session runner.
- **Human-approved dispatch gate:** Notification proposals start as `pending_approval` and can only be dispatched with an explicit `adapters.Approval` matching the proposal ID, non-empty approver ID, valid timestamp, and permitted action type (`renewal_alert` or `renewal_review_request`).

## Project Structure

```text
75-suppliers-procurement/
├── main.go                    # Standalone CLI entrypoint (compare, alerts, agent)
├── schema.go                  # Supplier, Comparison, RenewalAlert, Risk, SourceRef, Proposal types
├── comparison.go              # Deterministic normalization, conflict/alert detection, confidentiality filter
├── agent.go                   # ADK Go v2 read-only agent, tools, safety callback, session runner
├── adapters/
│   └── procurement.go         # FX converter, clock, file loader, approval gate, recording notifier
├── testdata/
│   └── suppliers.json         # 4-supplier fixture (USD/EUR/GBP, conflicts, expired, missing date, confidential)
├── comparison_test.go         # Unit, boundary matrix, FX, lineage, redaction, and approval gate tests
├── main_test.go               # ADK mock-LLM runner, safety allowlist, and CLI tests
├── Makefile                   # Common test, vet, race, build, and run shortcuts
├── .github/workflows/ci.yml   # GitHub Actions CI (vet, test -race -cover, build)
└── go.mod                     # Standalone module (zero cookbook monorepo dependency)
```

## Quick Start

### 1. Offline deterministic comparison (no API key required)

```bash
go run . -mode compare -file testdata/suppliers.json -base-currency USD -as-of 2026-12-29
```

For machine-readable JSON output:

```bash
go run . -mode compare -file testdata/suppliers.json -base-currency USD -as-of 2026-12-29 -format json
```

To inspect confidential fields as an authorized caller:

```bash
go run . -mode compare -file testdata/suppliers.json -base-currency USD -as-of 2026-12-29 -confidential
```

### 2. Renewal alert proposals (human-approved gate)

Generate pending-approval alert proposals (nothing is dispatched):

```bash
go run . -mode alerts -file testdata/suppliers.json -as-of 2026-12-29
```

Dispatch a specific proposal with explicit human approval:

```bash
go run . -mode alerts -file testdata/suppliers.json -as-of 2026-12-29 \
  -approve -proposal-id PROP-SUP-ALPHA-expiring_critical -approver procurement-lead \
  -channel procurement-alerts -reason "Escalated to legal review"
```

### 3. ADK Go v2 agent with Gemini (optional)

```bash
export GOOGLE_API_KEY="your-key"
go run . -mode agent -file testdata/suppliers.json -base-currency USD -as-of 2026-12-29 \
  -prompt "Compare these suppliers, highlight price and renewal differences, and list procurement risks."
```

Set `ADK_MODEL` (or `-model`) to override the default model (`gemini-flash-latest`).

## Verification

```bash
make vet     # go vet ./...
make race    # go test -race -cover ./...
make build   # go build -o bin/suppliers-procurement .
```

All tests—including the ADK Go v2 runner, tool allowlist callback, output schema, and session-state checks—run 100% offline using an injectable mock `model.LLM`.

## Done Criteria

- [x] Standalone module ready to publish independently on GitHub.
- [x] Every comparison difference, conflict, alert, and risk preserves supplier/source IDs.
- [x] Dates and currencies are normalized deterministically (UTC midnight ISO dates + exact rational FX).
- [x] Renewal alerts cover tested boundary cases and notice-period breaches.
- [x] Confidential fields are redacted before comparison and tool/LLM exposure when unauthorized.
- [x] No purchasing or contract change occurs automatically; alert dispatch requires explicit human approval.
