package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/GhandyP/75-suppliers-procurement/adapters"
)

// FormatMoney renders an integer minor-unit amount deterministically (2 decimal places).
func FormatMoney(amountMinor int64, currency string) string {
	code := strings.ToUpper(strings.TrimSpace(currency))
	neg := amountMinor < 0
	var mag uint64
	if neg {
		mag = uint64(-(amountMinor + 1)) + 1
	} else {
		mag = uint64(amountMinor)
	}
	whole := mag / 100
	frac := mag % 100
	if neg {
		return fmt.Sprintf("%s -%d.%02d", code, whole, frac)
	}
	return fmt.Sprintf("%s %d.%02d", code, whole, frac)
}

// FilterSuppliersByAccess returns deep-copied suppliers with confidential fields removed
// whenever access.AllowConfidential is false, along with per-supplier redaction counts.
// Any non-confidential Price or Term referencing a confidential Evidence ID has that
// sourceId scrubbed so restricted identifiers never leak into downstream outputs or tools.
func FilterSuppliersByAccess(suppliers []Supplier, access AccessContext) ([]Supplier, map[string]int) {
	filtered := make([]Supplier, 0, len(suppliers))
	redactions := make(map[string]int)
	confidentialSourceIDs := make(map[string]struct{})
	if !access.AllowConfidential {
		for _, s := range suppliers {
			for _, ev := range s.Evidence {
				if ev.Confidential {
					if id := strings.TrimSpace(ev.ID); id != "" {
						confidentialSourceIDs[id] = struct{}{}
					}
				}
			}
		}
	}

	for _, s := range suppliers {
		cp := Supplier{
			ID:               strings.TrimSpace(s.ID),
			Name:             strings.TrimSpace(s.Name),
			RenewalDate:      strings.TrimSpace(s.RenewalDate),
			NoticePeriodDays: s.NoticePeriodDays,
		}
		for _, ev := range s.Evidence {
			if ev.Confidential && !access.AllowConfidential {
				redactions[cp.ID]++
				continue
			}
			cp.Evidence = append(cp.Evidence, ev)
		}
		for _, p := range s.Prices {
			if p.Confidential && !access.AllowConfidential {
				redactions[cp.ID]++
				continue
			}
			if _, secretRef := confidentialSourceIDs[strings.TrimSpace(p.SourceID)]; secretRef && !access.AllowConfidential {
				p.SourceID = ""
				redactions[cp.ID]++
			}
			cp.Prices = append(cp.Prices, p)
		}
		for _, tm := range s.Terms {
			if tm.Confidential && !access.AllowConfidential {
				redactions[cp.ID]++
				continue
			}
			if _, secretRef := confidentialSourceIDs[strings.TrimSpace(tm.SourceID)]; secretRef && !access.AllowConfidential {
				tm.SourceID = ""
				redactions[cp.ID]++
			}
			cp.Terms = append(cp.Terms, tm)
		}
		filtered = append(filtered, cp)
	}
	return filtered, redactions
}

// CompareSuppliers normalizes currencies and dates deterministically, detects price conflicts
// and term differences, evaluates renewal boundary alerts, enforces confidential access control,
// and preserves supplier/source lineage on every output item.
func CompareSuppliers(suppliers []Supplier, opts ComparisonOptions) (Comparison, error) {
	baseCurrency := opts.BaseCurrency
	if strings.TrimSpace(baseCurrency) == "" {
		baseCurrency = "USD"
	}
	baseCurrency, err := adapters.NormalizeCurrency(baseCurrency)
	if err != nil {
		return Comparison{}, err
	}

	converter := opts.Converter
	if converter == nil {
		converter = adapters.DefaultFXConverter()
	}

	asOf := opts.AsOf
	if asOf.IsZero() {
		asOf = adapters.SystemClock{}.Now()
	}
	asOf = adapters.NormalizeDateOnly(asOf)
	asOfStr := asOf.Format("2006-01-02")

	// Validate unique, non-empty supplier IDs before filtering.
	seenIDs := make(map[string]struct{}, len(suppliers))
	for _, s := range suppliers {
		id := strings.TrimSpace(s.ID)
		if id == "" {
			return Comparison{}, fmt.Errorf("supplier ID must not be empty (name=%q)", s.Name)
		}
		if _, exists := seenIDs[id]; exists {
			return Comparison{}, fmt.Errorf("duplicate supplier ID %q", id)
		}
		seenIDs[id] = struct{}{}
	}

	// Filter confidential records strictly BEFORE normalization, comparison, or output generation.
	visibleSuppliers, redactions := FilterSuppliersByAccess(suppliers, opts.Access)
	sort.Slice(visibleSuppliers, func(i, j int) bool {
		return visibleSuppliers[i].ID < visibleSuppliers[j].ID
	})

	comp := Comparison{
		AsOfDate:       asOfStr,
		BaseCurrency:   baseCurrency,
		SupplierIDs:    make([]string, 0, len(visibleSuppliers)),
		Differences:    []FieldDifference{},
		PriceConflicts: []PriceConflict{},
		Alerts:         []RenewalAlert{},
		Risks:          []Risk{},
		Sources:        []SourceRef{},
	}

	evidenceBySupplier := make(map[string]map[string]SourceRef, len(visibleSuppliers))
	referencedSources := make(map[string]struct{})
	supplierEvidenceIDs := make(map[string][]string)

	for _, s := range visibleSuppliers {
		comp.SupplierIDs = append(comp.SupplierIDs, s.ID)
		supplierRefs := make(map[string]SourceRef, len(s.Evidence))
		for _, ev := range s.Evidence {
			id := strings.TrimSpace(ev.ID)
			if id == "" {
				continue
			}
			supplierRefs[id] = SourceRef{
				ID:           id,
				SupplierID:   s.ID,
				Title:        ev.Title,
				DocumentRef:  ev.DocumentRef,
				CapturedDate: ev.CapturedDate,
			}
			supplierEvidenceIDs[s.ID] = append(supplierEvidenceIDs[s.ID], id)
		}
		evidenceBySupplier[s.ID] = supplierRefs
		sort.Strings(supplierEvidenceIDs[s.ID])

		if count := redactions[s.ID]; count > 0 {
			comp.Risks = append(comp.Risks, newRedactionRisk(s.ID, count, opts.Access.Role))
		}
	}

	// 1. Normalize prices and detect intra-/cross-supplier conflicts.
	offersBySKU := make(map[string][]NormalizedPrice)
	for _, s := range visibleSuppliers {
		for _, p := range s.Prices {
			sku := strings.ToUpper(strings.TrimSpace(p.SKU))
			origCur, err := adapters.NormalizeCurrency(p.Currency)
			if err != nil {
				return Comparison{}, fmt.Errorf("supplier %s sku %s: %w", s.ID, sku, err)
			}
			convertedMinor, rate, err := converter.ConvertMinor(p.AmountMinor, origCur, baseCurrency)
			if err != nil {
				return Comparison{}, fmt.Errorf("supplier %s sku %s: %w", s.ID, sku, err)
			}
			trimmedSourceID := strings.TrimSpace(p.SourceID)
			srcID := resolveSourceID(trimmedSourceID, s.ID, supplierEvidenceIDs[s.ID])
			referencedSources[srcID] = struct{}{}
			if trimmedSourceID != "" {
				if _, ok := evidenceBySupplier[s.ID][trimmedSourceID]; !ok {
					comp.Risks = append(comp.Risks, Risk{
						Code:        "unverified_source_reference",
						Severity:    SeverityMedium,
						SupplierIDs: []string{s.ID},
						Message:     fmt.Sprintf("Price %s references source ID %q not present in visible evidence for %s", sku, trimmedSourceID, s.ID),
						SourceIDs:   []string{srcID},
					})
				}
			}
			np := NormalizedPrice{
				SupplierID: s.ID,
				SKU:        sku,
				Description: p.Description,
				Original: Money{
					AmountMinor: p.AmountMinor,
					Currency:    origCur,
					Formatted:   FormatMoney(p.AmountMinor, origCur),
				},
				Converted: Money{
					AmountMinor: convertedMinor,
					Currency:    baseCurrency,
					Formatted:   FormatMoney(convertedMinor, baseCurrency),
				},
				Unit:         p.Unit,
				FXRate:       rate,
				SourceID:     srcID,
				Confidential: p.Confidential,
			}
			offersBySKU[sku] = append(offersBySKU[sku], np)
		}
	}

	skuKeys := sortedKeys(offersBySKU)
	for _, sku := range skuKeys {
		offers := offersBySKU[sku]
		// Group offers by supplier to detect intra-supplier conflicts.
		bySupplier := make(map[string][]NormalizedPrice)
		for _, off := range offers {
			bySupplier[off.SupplierID] = append(bySupplier[off.SupplierID], off)
		}
		for _, sid := range sortedKeys(bySupplier) {
			sOffers := bySupplier[sid]
			if len(sOffers) < 2 {
				continue
			}
			minVal, maxVal := minMaxMinor(sOffers)
			if minVal != maxVal {
				srcIDs := collectOfferSources(sOffers)
				comp.PriceConflicts = append(comp.PriceConflicts, PriceConflict{
					SKU:            sku,
					Scope:          "intra_supplier",
					SupplierIDs:    []string{sid},
					Currency:       baseCurrency,
					MinAmountMinor: minVal,
					MaxAmountMinor: maxVal,
					DeltaMinor:     maxVal - minVal,
					Offers:         sOffers,
					SourceIDs:      srcIDs,
				})
				comp.Risks = append(comp.Risks, Risk{
					Code:        "intra_supplier_price_conflict",
					Severity:    SeverityHigh,
					SupplierIDs: []string{sid},
					Message:     fmt.Sprintf("Supplier %s has conflicting quotes for %s (%s to %s, delta %s)", sid, sku, FormatMoney(minVal, baseCurrency), FormatMoney(maxVal, baseCurrency), FormatMoney(maxVal-minVal, baseCurrency)),
					SourceIDs:   srcIDs,
				})
			}
		}

		// Cross-supplier conflicts and price differences.
		if len(bySupplier) >= 2 {
			minVal, maxVal := minMaxMinor(offers)
			sIDs := sortedKeys(bySupplier)
			srcIDs := collectOfferSources(offers)
			values := make(map[string]string, len(sIDs))
			for _, sid := range sIDs {
				sMin, sMax := minMaxMinor(bySupplier[sid])
				if sMin == sMax {
					values[sid] = FormatMoney(sMin, baseCurrency)
				} else {
					values[sid] = fmt.Sprintf("%s..%s", FormatMoney(sMin, baseCurrency), FormatMoney(sMax, baseCurrency))
				}
			}
			if minVal != maxVal {
				comp.PriceConflicts = append(comp.PriceConflicts, PriceConflict{
					SKU:            sku,
					Scope:          "cross_supplier",
					SupplierIDs:    sIDs,
					Currency:       baseCurrency,
					MinAmountMinor: minVal,
					MaxAmountMinor: maxVal,
					DeltaMinor:     maxVal - minVal,
					Offers:         offers,
					SourceIDs:      srcIDs,
				})
				comp.Differences = append(comp.Differences, FieldDifference{
					Field:       "sku:" + sku,
					Category:    "price",
					SupplierIDs: sIDs,
					Values:      values,
					Summary:     fmt.Sprintf("Price spread for %s: %s to %s (delta %s)", sku, FormatMoney(minVal, baseCurrency), FormatMoney(maxVal, baseCurrency), FormatMoney(maxVal-minVal, baseCurrency)),
					SourceIDs:   srcIDs,
				})
				comp.Risks = append(comp.Risks, Risk{
					Code:        "cross_supplier_price_conflict",
					Severity:    SeverityMedium,
					SupplierIDs: sIDs,
					Message:     fmt.Sprintf("Cross-supplier price variance on %s of %s", sku, FormatMoney(maxVal-minVal, baseCurrency)),
					SourceIDs:   srcIDs,
				})
			}
		}
	}

	// 2. Compare structured contract terms.
	termKeysSet := make(map[string]struct{})
	termsBySupplier := make(map[string]map[string]Term, len(visibleSuppliers))
	for _, s := range visibleSuppliers {
		if len(s.Terms) == 0 {
			srcIDs := fallbackSources(s.ID, supplierEvidenceIDs[s.ID])
			for _, id := range srcIDs {
				referencedSources[id] = struct{}{}
			}
			comp.Risks = append(comp.Risks, Risk{
				Code:        "missing_contract_terms",
				Severity:    SeverityMedium,
				SupplierIDs: []string{s.ID},
				Message:     fmt.Sprintf("Supplier %s has no visible contract terms", s.ID),
				SourceIDs:   srcIDs,
			})
		}
		tm := make(map[string]Term, len(s.Terms))
		for _, item := range s.Terms {
			key := strings.ToLower(strings.TrimSpace(item.Key))
			if key == "" {
				continue
			}
			item.Key = key
			item.SourceID = resolveSourceID(item.SourceID, s.ID, supplierEvidenceIDs[s.ID])
			tm[key] = item
			termKeysSet[key] = struct{}{}
		}
		termsBySupplier[s.ID] = tm
	}

	termKeys := make([]string, 0, len(termKeysSet))
	for k := range termKeysSet {
		termKeys = append(termKeys, k)
	}
	sort.Strings(termKeys)

	for _, key := range termKeys {
		values := make(map[string]string, len(visibleSuppliers))
		uniqueVals := make(map[string]struct{})
		sIDs := make([]string, 0, len(visibleSuppliers))
		srcSet := make(map[string]struct{})

		for _, s := range visibleSuppliers {
			sIDs = append(sIDs, s.ID)
			if item, ok := termsBySupplier[s.ID][key]; ok {
				values[s.ID] = item.Value
				uniqueVals[item.Value] = struct{}{}
				srcSet[item.SourceID] = struct{}{}
				referencedSources[item.SourceID] = struct{}{}
			} else {
				values[s.ID] = "MISSING"
				uniqueVals["MISSING"] = struct{}{}
				for _, id := range fallbackSources(s.ID, supplierEvidenceIDs[s.ID]) {
					srcSet[id] = struct{}{}
					referencedSources[id] = struct{}{}
				}
			}
		}

		if len(uniqueVals) > 1 {
			comp.Differences = append(comp.Differences, FieldDifference{
				Field:       key,
				Category:    "term",
				SupplierIDs: sIDs,
				Values:      values,
				Summary:     fmt.Sprintf("Term %q differs across suppliers", key),
				SourceIDs:   sortedKeys(srcSet),
			})
		}
	}

	// 3. Evaluate renewal dates, notice-period windows, and boundary alerts.
	renewalValues := make(map[string]string, len(visibleSuppliers))
	uniqueRenewals := make(map[string]struct{})
	renewalSources := make(map[string]struct{})

	for _, s := range visibleSuppliers {
		srcIDs := fallbackSources(s.ID, supplierEvidenceIDs[s.ID])
		for _, id := range srcIDs {
			referencedSources[id] = struct{}{}
			renewalSources[id] = struct{}{}
		}

		if s.RenewalDate == "" {
			renewalValues[s.ID] = "MISSING"
			uniqueRenewals["MISSING"] = struct{}{}
			comp.Alerts = append(comp.Alerts, RenewalAlert{
				ID:               fmt.Sprintf("ALERT-%s-missing_date", s.ID),
				SupplierID:       s.ID,
				SupplierName:     s.Name,
				RenewalDate:      "",
				AsOfDate:         asOfStr,
				NoticePeriodDays: s.NoticePeriodDays,
				Status:           RenewalMissingDate,
				Severity:         SeverityHigh,
				Message:          fmt.Sprintf("Supplier %s is missing a contract renewal date", s.ID),
				SourceIDs:        srcIDs,
			})
			comp.Risks = append(comp.Risks, Risk{
				Code:        "contract_date_missing",
				Severity:    SeverityHigh,
				SupplierIDs: []string{s.ID},
				Message:     fmt.Sprintf("Cannot verify renewal deadline for %s because renewalDate is missing", s.ID),
				SourceIDs:   srcIDs,
			})
			continue
		}

		parsedDate, err := adapters.ParseISODate(s.RenewalDate)
		if err != nil {
			renewalValues[s.ID] = "INVALID:" + s.RenewalDate
			uniqueRenewals["INVALID:"+s.RenewalDate] = struct{}{}
			comp.Alerts = append(comp.Alerts, RenewalAlert{
				ID:               fmt.Sprintf("ALERT-%s-invalid_date", s.ID),
				SupplierID:       s.ID,
				SupplierName:     s.Name,
				RenewalDate:      s.RenewalDate,
				AsOfDate:         asOfStr,
				NoticePeriodDays: s.NoticePeriodDays,
				Status:           RenewalInvalidDate,
				Severity:         SeverityHigh,
				Message:          fmt.Sprintf("Supplier %s has invalid ISO renewal date %q", s.ID, s.RenewalDate),
				SourceIDs:        srcIDs,
			})
			comp.Risks = append(comp.Risks, Risk{
				Code:        "contract_date_invalid",
				Severity:    SeverityHigh,
				SupplierIDs: []string{s.ID},
				Message:     fmt.Sprintf("Invalid renewalDate %q for supplier %s", s.RenewalDate, s.ID),
				SourceIDs:   srcIDs,
			})
			continue
		}

		normDate := parsedDate.Format("2006-01-02")
		renewalValues[s.ID] = normDate
		uniqueRenewals[normDate] = struct{}{}
		daysUntil := int(parsedDate.Sub(asOf) / (24 * time.Hour))

		status, severity, emitAlert, msg := classifyRenewal(s.ID, normDate, daysUntil)
		breached := false
		if s.NoticePeriodDays > 0 && daysUntil >= 0 && daysUntil <= s.NoticePeriodDays {
			breached = true
			emitAlert = true
			severity = escalateSeverity(severity)
			msg = fmt.Sprintf("%s; notice period (%dd) window is active or breached", msg, s.NoticePeriodDays)
			comp.Risks = append(comp.Risks, Risk{
				Code:        "notice_window_breached",
				Severity:    severity,
				SupplierIDs: []string{s.ID},
				Message:     fmt.Sprintf("Supplier %s is within its %d-day cancellation notice window (%dd until %s)", s.ID, s.NoticePeriodDays, daysUntil, normDate),
				SourceIDs:   srcIDs,
			})
		}

		if emitAlert {
			comp.Alerts = append(comp.Alerts, RenewalAlert{
				ID:                   fmt.Sprintf("ALERT-%s-%s", s.ID, status),
				SupplierID:           s.ID,
				SupplierName:         s.Name,
				RenewalDate:          normDate,
				AsOfDate:             asOfStr,
				DaysUntil:            daysUntil,
				NoticePeriodDays:     s.NoticePeriodDays,
				NoticeWindowBreached: breached,
				Status:               status,
				Severity:             severity,
				Message:              msg,
				SourceIDs:            srcIDs,
			})
		}
		if status == RenewalExpired {
			comp.Risks = append(comp.Risks, Risk{
				Code:        "contract_expired",
				Severity:    SeverityCritical,
				SupplierIDs: []string{s.ID},
				Message:     fmt.Sprintf("Supplier %s contract expired %d day(s) ago (%s)", s.ID, -daysUntil, normDate),
				SourceIDs:   srcIDs,
			})
		}
	}

	if len(visibleSuppliers) >= 2 && len(uniqueRenewals) > 1 {
		comp.Differences = append(comp.Differences, FieldDifference{
			Field:       "renewalDate",
			Category:    "renewal_date",
			SupplierIDs: append([]string(nil), comp.SupplierIDs...),
			Values:      renewalValues,
			Summary:     "Contract renewal dates differ across suppliers",
			SourceIDs:   sortedKeys(renewalSources),
		})
	}

	// 4. Populate deduplicated, sorted Sources list for every referenced visible Evidence record.
	evidenceByID := make(map[string]SourceRef)
	for _, s := range visibleSuppliers {
		for id, ref := range evidenceBySupplier[s.ID] {
			evidenceByID[id] = ref
		}
	}
	for _, srcID := range sortedKeys(referencedSources) {
		if ref, ok := evidenceByID[srcID]; ok {
			comp.Sources = append(comp.Sources, ref)
		}
	}

	return comp, nil
}

func newRedactionRisk(supplierID string, count int, role string) Risk {
	return Risk{
		Code:        "confidential_data_redacted",
		Severity:    SeverityInfo,
		SupplierIDs: []string{supplierID},
		Message:     fmt.Sprintf("%d confidential field(s) redacted for role %q", count, roleLabel(role)),
		SourceIDs:   []string{},
	}
}

// BuildAlertProposals turns comparison renewal alerts into pending-approval notification proposals.
// No alert is dispatched here; human approval is required via adapters.NotificationAdapter.SendApproved.
func BuildAlertProposals(comp Comparison, createdAt time.Time, channel string) []AlertProposal {
	if strings.TrimSpace(channel) == "" {
		channel = "procurement-alerts"
	}
	ts := createdAt.UTC()
	proposals := make([]AlertProposal, 0, len(comp.Alerts))
	for _, alert := range comp.Alerts {
		action := adapters.ActionRenewalReviewRequest
		if alert.Severity == SeverityCritical || alert.Severity == SeverityHigh {
			action = adapters.ActionRenewalAlert
		}
		proposals = append(proposals, AlertProposal{
			ID:         fmt.Sprintf("PROP-%s-%s", alert.SupplierID, alert.Status),
			ActionType: action,
			Status:     ProposalPendingApproval,
			SupplierID: alert.SupplierID,
			AlertID:    alert.ID,
			Severity:   alert.Severity,
			Channel:    channel,
			Subject:    fmt.Sprintf("[%s] %s renewal status: %s", strings.ToUpper(string(alert.Severity)), alert.SupplierID, alert.Status),
			Body:       fmt.Sprintf("%s (sources: %s). Human approval is required before notifying stakeholders or initiating renewal review.", alert.Message, strings.Join(alert.SourceIDs, ", ")),
			SourceIDs:  append([]string(nil), alert.SourceIDs...),
			CreatedAt:  ts,
		})
	}
	return proposals
}

func classifyRenewal(supplierID, normDate string, daysUntil int) (RenewalStatus, RenewalSeverity, bool, string) {
	switch {
	case daysUntil < 0:
		return RenewalExpired, SeverityCritical, true, fmt.Sprintf("Supplier %s contract expired %d day(s) ago (%s)", supplierID, -daysUntil, normDate)
	case daysUntil == 0:
		return RenewalDueToday, SeverityCritical, true, fmt.Sprintf("Supplier %s contract renews today (%s)", supplierID, normDate)
	case daysUntil <= 7:
		return RenewalExpiringCritical, SeverityCritical, true, fmt.Sprintf("Supplier %s contract renews in %d day(s) (%s)", supplierID, daysUntil, normDate)
	case daysUntil <= 30:
		return RenewalExpiringWarning, SeverityHigh, true, fmt.Sprintf("Supplier %s contract renews in %d day(s) (%s)", supplierID, daysUntil, normDate)
	case daysUntil <= 90:
		return RenewalExpiringUpcoming, SeverityMedium, true, fmt.Sprintf("Supplier %s contract renews in %d day(s) (%s)", supplierID, daysUntil, normDate)
	default:
		return RenewalHealthy, SeverityInfo, false, fmt.Sprintf("Supplier %s contract renews in %d day(s) (%s)", supplierID, daysUntil, normDate)
	}
}

func escalateSeverity(s RenewalSeverity) RenewalSeverity {
	switch s {
	case SeverityInfo, SeverityMedium:
		return SeverityHigh
	case SeverityHigh:
		return SeverityCritical
	default:
		return s
	}
}

func minMaxMinor(offers []NormalizedPrice) (int64, int64) {
	minVal := offers[0].Converted.AmountMinor
	maxVal := offers[0].Converted.AmountMinor
	for _, off := range offers[1:] {
		if off.Converted.AmountMinor < minVal {
			minVal = off.Converted.AmountMinor
		}
		if off.Converted.AmountMinor > maxVal {
			maxVal = off.Converted.AmountMinor
		}
	}
	return minVal, maxVal
}

func collectOfferSources(offers []NormalizedPrice) []string {
	set := make(map[string]struct{}, len(offers))
	for _, off := range offers {
		set[off.SourceID] = struct{}{}
	}
	return sortedKeys(set)
}

func resolveSourceID(explicit, supplierID string, fallback []string) string {
	trimmed := strings.TrimSpace(explicit)
	if trimmed != "" {
		return trimmed
	}
	if len(fallback) > 0 {
		return fallback[0]
	}
	return "supplier:" + supplierID
}

func fallbackSources(supplierID string, evidenceIDs []string) []string {
	if len(evidenceIDs) > 0 {
		out := make([]string, len(evidenceIDs))
		copy(out, evidenceIDs)
		return out
	}
	return []string{"supplier:" + supplierID}
}

func roleLabel(role string) string {
	trimmed := strings.TrimSpace(role)
	if trimmed == "" {
		return "standard"
	}
	return trimmed
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
