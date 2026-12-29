# 75 — Suppliers and procurement

## Goal

Compare supplier facts and contract dates while keeping purchases and renewals as human-approved actions.

## Run the current prototype

From this case directory:

```bash
export GOOGLE_API_KEY="your-key"
go run .
```

The shared `internal/adkhelper.Run` uses ADK Go v2.2.0, Gemini, and `gemini-flash-latest`; set `ADK_MODEL` to override the model.

Sample prompt:

```text
Compare these suppliers, highlight price and renewal differences, and list procurement risks.
```

## What exists now

- `main.go (exists)` sends supplier text to one focused Gemini ADK agent. It has no supplier schema, contract-date validation, evidence links, or procurement system connection. This is intentionally text-only: it does not change suppliers, prices, or renewals.

## Missing elements

- **Contract:** Define `Supplier{ID, prices, terms, renewalDate, evidence[]}` -> `Comparison{differences[], alerts[], risks[], sources[]}`.
- **ADK layer:** Add read-only supplier/contract tools, output schema, and a renewal-alert session; keep purchase actions absent.
- **Domain boundary:** Add procurement, contract, currency/date, and notification adapters.
- **Fixtures and safety:** Test currency, missing dates, price conflicts, expiring contracts, and confidential access.

## Target structure

```text
75-suppliers-procurement/
├── main.go (exists)
├── README.md (exists)
├── schema.go (next)
├── comparison.go (next)
├── adapters/procurement.go (next)
├── testdata/suppliers.json (next)
└── main_test.go (next)
```

## Implementation order

1. Define supplier, term, price, alert, risk, and evidence types.
2. Normalize dates/currencies and compare structured fields in Go.
3. Use ADK to summarize differences with citations.
4. Test missing terms, renewal boundaries, and conflicting prices.
5. Send alerts or start a renewal only after procurement approval.

## Done when

- [ ] Every comparison preserves supplier/source IDs.
- [ ] Dates and currencies are normalized deterministically.
- [ ] Renewal alerts cover tested boundary cases.
- [ ] No purchasing or contract change occurs automatically.

## Next improvement

Create supplier schemas and a three-supplier fixture with different renewal dates.
