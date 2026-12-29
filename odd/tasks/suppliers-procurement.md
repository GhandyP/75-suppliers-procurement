# Suppliers and Procurement (Standalone ADK Go Portfolio App)

Standalone Go application (`github.com/GhandyP/75-suppliers-procurement`) using `google.golang.org/adk/v2` (`v2.11.0`) to compare supplier facts and contract dates deterministically while keeping purchases, contract changes, and alert dispatches behind explicit human approval.
Branch: `feat/suppliers-procurement` | Delivery strategy: `ask-on-risk` (local work-unit commits only; no push/PR without explicit user request) | Test runner: `go test -race -cover ./...` | Forecast: ~1,200-1,600 authored lines.

## Specs

- **S1 (Standalone Portfolio Repository):** Build an independent application ready to publish on GitHub ("la idea es que sea una aplicacio independiente que se publique en mi github") with its own `go.mod` (`github.com/GhandyP/75-suppliers-procurement`), removing any dependency on `github.com/GhandyP/adk-go-enterprise-cookbook/internal/adkhelper`, preserving README target structure (`schema.go`, `comparison.go`, `adapters/procurement.go`, `testdata/suppliers.json`, `main_test.go`).
- **S2 (Domain Contract & Evidence Lineage):** Define `Supplier{ID, prices, terms, renewalDate, evidence[]}` -> `Comparison{differences[], alerts[], risks[], sources[]}` preserving supplier IDs and source/evidence IDs on every comparison difference, conflict, alert, and risk.
- **S3 (Deterministic Normalization & Comparison):** Normalize contract dates (ISO `YYYY-MM-DD`, UTC midnight) and currencies (exact rational FX conversion via `math/big.Rat` with explicit rate table and half-up rounding to minor units). Detect conflicting prices (same SKU across sources or suppliers), missing/differing terms, and missing/invalid renewal dates.
- **S4 (Renewal Alert Boundary Cases):** Emit deterministic renewal alerts covering boundary cases against an explicit `asOf` date: missing date, invalid date, expired (`< 0d`), due today (`0d`), critical (`<= 7d`), warning (`<= 30d`), upcoming (`<= 90d`), healthy (`> 90d`), plus notice-period window breach when `noticePeriodDays` is set.
- **S5 (Confidential Access & Human-Approval Gate):** Enforce caller access control (`AllowConfidential`) before comparison and before tools/LLM see data — confidential prices, terms, and evidence never leak when denied, and a redaction risk is recorded. Keep purchasing and contract-change actions completely absent; notification dispatch and renewal review requests require an explicit, matching `ApprovalDecision`.
- **S6 (ADK Go v2 Read-Only Layer & CLI):** Implement an ADK Go `v2.11.0` agent with read-only function tools (`list_suppliers`, `get_supplier`, `compare_suppliers`, `get_renewal_alerts`, `draft_renewal_alert`), `BeforeToolCallback` read-only allowlist guard, structured `OutputSchema`, and in-memory renewal-alert session runner. Provide CLI modes (`compare`, `alerts`, `agent`) supporting offline deterministic execution without `GOOGLE_API_KEY`.
- **S7 (Quality, Docs & CI):** Comprehensive table-driven tests (including offline mock `model.LLM` ADK runner tests, confidentiality non-leak tests, boundary matrix, approval gate tests), portfolio-grade English `README.md`, `Makefile`, `.gitignore`, and `.github/workflows/ci.yml`. Verify with `go vet ./...`, `go test -race -cover ./...`, `go build .`, and CLI smoke runs.

## Tasks

- [ ] **T1** (`S1, S2`) | route: inline | risk: none | status: in_progress | commit: pending — Initialize git repo (`main` + `feat/suppliers-procurement`), `go.mod` (`google.golang.org/adk/v2@v2.11.0`), `schema.go`, `adapters/procurement.go`, `testdata/suppliers.json`.
- [ ] **T2** (`S2, S3, S4, S5`) | route: inline | risk: item 2 (confidential access redaction & approval gate) | status: pending | commit: pending — TDD RED/GREEN for `comparison.go` and `comparison_test.go` (date/currency normalization, exact FX, price conflicts, renewal boundaries, notice windows, confidentiality non-leak, source ID lineage).
- [ ] **T3** (`S3, S4, S5, S6`) | route: inline | risk: item 2 (ADK read-only tool allowlist & approval gate) | status: pending | commit: pending — TDD RED/GREEN for `agent.go`, `main.go`, and `main_test.go` (ADK v2 tools, `BeforeToolCallback`, `OutputSchema`, session runner with mock `model.LLM`, CLI modes).
- [ ] **T4** (`S7`) | route: inline | risk: none | status: pending | commit: pending — Portfolio `README.md`, `Makefile`, `.gitignore`, `.github/workflows/ci.yml`, full checks, and final independent security/diff verification for item 2 risks.

## Log

- **L1 (2026-12-29):** Original user request verbatim: "mira vamos a hacer un odd para hacer este programa para mi portafolio de gtihub como siempre , con un x100 de velocidad y sin perder elementos , estructuras y calidad"
- **L2 (2026-12-29):** User clarification verbatim: "la idea es que sea una aplicacio independiente que se publique en mi github"
- **L3 (2026-12-29):** Environment inspection confirmed: directory contained only `README.md` and `main.go`, no `.git`, no `go.mod`, no `internal/adkhelper`. Local Go cache includes `toolchain@v0.0.1-go1.26.12.linux-amd64`, `google.golang.org/adk/v2@v2.11.0`, and `google.golang.org/genai@v1.82.0`. Chose `v2.11.0` for standalone build (offline-compatible with cached deps) and English for generated technical artifacts per language domain contract and existing README/code.
