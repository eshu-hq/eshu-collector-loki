// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

func normalizeSeries(raw map[string]string, target TargetConfig, observedAt time.Time) LogSignal {
	sig, _ := normalizeSeriesWithAllowed(raw, observedAt, target, effectiveAllowedLabels(target), observedAt)
	return sig
}

func normalizeSeriesWithAllowed(
	raw map[string]string,
	lastSeenAt time.Time,
	target TargetConfig,
	allowed map[string]struct{},
	observedAt time.Time,
) (LogSignal, int) {
	labelKeys := sortedKeys(raw)
	if len(labelKeys) == 0 {
		return LogSignal{}, 0
	}
	identityParts := make([]string, 0, len(labelKeys)*2)
	for _, key := range labelKeys {
		identityParts = append(identityParts, key, raw[key])
	}
	fp := fingerprintJoined(identityParts...)
	streamLabels, rejected := filterStreamLabels(raw, allowed)
	freshness := FreshnessCurrent
	outcome := OutcomeObserved
	if isStale(lastSeenAt, observedAt, target.StaleAfter) {
		freshness = FreshnessStale
		outcome = OutcomeStale
	}
	out := LogSignal{
		ProviderObjectID:   fp,
		SignalKind:         SignalKindSeries,
		LabelKeys:          labelKeys,
		StreamLabels:       streamLabels,
		SeriesFingerprint:  fp,
		LastSeenAt:         lastSeenAt,
		DeclaredMatchState: declaredMatchState(target, fp),
		FreshnessState:     freshness,
		Outcome:            outcome,
	}
	if target.ObservedOnlyHint && out.DeclaredMatchState != MatchStateMatchedDeclared {
		out.ManuallyCreated = true
	}
	return out, rejected
}

func normalizeRule(
	namespace string,
	group ruleGroupResource,
	raw ruleResource,
	target TargetConfig,
	allowed map[string]struct{},
	observedAt time.Time,
) Rule {
	namespace = strings.TrimSpace(namespace)
	groupName := strings.TrimSpace(group.Name)
	ruleName, ruleType := ruleNameAndType(raw)
	identity := ruleIdentity(namespace, groupName, ruleName, raw.Expr)
	sanitizedExpr, referencedLabels, exprRedacted := sanitizeLogQL(raw.Expr, allowed)
	labels, labelsRedacted := filterRuleLabels(raw.Labels, allowed)
	annotations, annotationsRedacted := filterRuleAnnotations(raw.Annotations)
	lastEval := parseOptionalTimestamp(firstNonBlank(raw.LastEvaluation, raw.LastEvalSnake, group.LastEvaluation, group.LastEvalSnake))
	freshness := FreshnessCurrent
	outcome := OutcomeObserved
	if isStale(lastEval, observedAt, target.StaleAfter) {
		freshness = FreshnessStale
		outcome = OutcomeStale
	}
	out := Rule{
		ProviderObjectID:   identity,
		Namespace:          namespace,
		GroupName:          groupName,
		RuleName:           ruleName,
		Title:              ruleName,
		RuleType:           ruleType,
		Expression:         sanitizedExpr,
		QueryRedacted:      exprRedacted || labelsRedacted || annotationsRedacted,
		For:                strings.TrimSpace(raw.For),
		State:              strings.TrimSpace(raw.State),
		LabelKeys:          sortedAnyKeys(raw.Labels),
		AnnotationKeys:     sortedAnyKeys(raw.Annotations),
		Labels:             labels,
		Annotations:        annotations,
		ReferencedLabels:   referencedLabels,
		LastEvaluationAt:   lastEval,
		DeclaredMatchState: declaredMatchState(target, identity),
		FreshnessState:     freshness,
		Outcome:            outcome,
	}
	if target.ObservedOnlyHint && out.DeclaredMatchState != MatchStateMatchedDeclared {
		out.ManuallyCreated = true
	}
	return out
}

func normalizeActiveAlert(raw alertResource, allowed map[string]struct{}) (ActiveAlert, bool) {
	labels, labelsRedacted := filterStringRuleLabels(raw.Labels, allowed)
	annotations, annotationsRedacted := filterStringAnnotations(raw.Annotations)
	ruleName := labels["alertname"]
	severity := labels["severity"]
	state, stateOK := sanitizePlaintextLabelValue(raw.State)
	groupName, groupOK := sanitizePlaintextLabelValue(raw.GroupName)
	genURL := sanitizeURI(raw.GeneratorURL)
	genRedacted := strings.TrimSpace(raw.GeneratorURL) != "" && genURL != strings.TrimSpace(raw.GeneratorURL)
	fp := strings.TrimSpace(raw.Fingerprint)
	if fp == "" {
		fp = fingerprintAlert(raw.Labels, strings.TrimSpace(raw.State))
	}
	if fp == "" {
		return ActiveAlert{}, false
	}
	return ActiveAlert{
		AlertUID:              fp,
		Fingerprint:           fp,
		RuleName:              ruleName,
		GroupName:             groupName,
		State:                 state,
		Severity:              severity,
		Labels:                labels,
		Annotations:           annotations,
		ActiveAt:              parseOptionalTimestamp(raw.ActiveAt),
		UpdatedAt:             parseOptionalTimestamp(raw.UpdatedAt),
		SanitizedGeneratorURL: genURL,
		Value:                 formatScalarAlertValue(raw.Value),
	}, labelsRedacted || annotationsRedacted || genRedacted || !stateOK || !groupOK
}

func fingerprintAlert(labels map[string]string, state string) string {
	keys := sortedKeys(labels)
	if len(keys) == 0 && strings.TrimSpace(state) == "" {
		return ""
	}
	parts := make([]string, 0, len(keys)*2+2)
	parts = append(parts, "alert", strings.TrimSpace(state))
	for _, k := range keys {
		parts = append(parts, k, labels[k])
	}
	return fingerprintJoined(parts...)
}

func parseOptionalTimestamp(raw string) time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}
	}
	if parsed, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return parsed.UTC()
	}
	if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return parsed.UTC()
	}
	return time.Time{}
}

func ruleNameAndType(raw ruleResource) (string, string) {
	if alert := strings.TrimSpace(raw.Alert); alert != "" {
		return alert, RuleTypeAlerting
	}
	if record := strings.TrimSpace(raw.Record); record != "" {
		return record, RuleTypeRecording
	}
	return "", ""
}

func ruleIdentity(namespace string, groupName string, ruleName string, query string) string {
	switch {
	case namespace != "" && groupName != "" && ruleName != "":
		return namespace + "/" + groupName + ":" + ruleName
	case groupName != "" && ruleName != "":
		return groupName + ":" + ruleName
	case ruleName != "":
		return "rule:" + ruleName
	case strings.TrimSpace(query) != "":
		return fingerprint(query)
	default:
		return ""
	}
}

// selectLabelValueTargets picks the allowlisted label names to query via
// /loki/api/v1/label/{name}/values and returns any explicitly requested
// non-allowlisted or denied labels so the caller can emit high-cardinality
// rejection warnings.
func selectLabelValueTargets(requested []string, available []string, allowed map[string]struct{}) ([]string, []string) {
	availableSet := map[string]struct{}{}
	for _, label := range available {
		if trimmed := strings.TrimSpace(label); trimmed != "" {
			availableSet[trimmed] = struct{}{}
		}
	}
	if len(requested) == 0 {
		out := make([]string, 0, len(allowed))
		for label := range availableSet {
			if _, ok := allowed[label]; ok && !isDeniedLabel(label) {
				out = append(out, label)
			}
		}
		sort.Strings(out)
		return out, nil
	}
	var query []string
	var rejected []string
	seen := map[string]struct{}{}
	for _, label := range requested {
		trimmed := strings.TrimSpace(label)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		if _, ok := availableSet[trimmed]; !ok {
			continue
		}
		if isDeniedLabel(trimmed) {
			rejected = append(rejected, trimmed)
			continue
		}
		if _, ok := allowed[trimmed]; !ok {
			rejected = append(rejected, trimmed)
			continue
		}
		query = append(query, trimmed)
	}
	sort.Strings(query)
	sort.Strings(rejected)
	return query, rejected
}

func timeQuery(observedAt time.Time) url.Values {
	query := url.Values{}
	if observedAt.IsZero() {
		return query
	}
	query.Set("end", fmt.Sprintf("%d", observedAt.UnixNano()))
	return query
}

func seriesQuery(target TargetConfig, observedAt time.Time) url.Values {
	return seriesQueryWithLabels(target, nil, observedAt)
}

func seriesQueryWithLabels(target TargetConfig, discoveredKeys []string, observedAt time.Time) url.Values {
	query := timeQuery(observedAt)
	if !observedAt.IsZero() {
		start := observedAt.Add(-normalizedSeriesLookback(target))
		if start.Before(observedAt) {
			query.Set("start", fmt.Sprintf("%d", start.UnixNano()))
		}
	}
	for _, matcher := range resolveSeriesMatchers(target, discoveredKeys) {
		query.Add("match[]", matcher)
	}
	return query
}

// resolveSeriesMatchers honors explicit SeriesMatchers; when none are
// configured, it derives structural matchers from allowlisted labels observed
// in /labels (or the full allowlist fallback), capturing streams even when
// the job label is absent.
func resolveSeriesMatchers(target TargetConfig, discoveredKeys []string) []string {
	matchers := cleanUniqueStringSlice(target.SeriesMatchers)
	if len(matchers) > 0 {
		return matchers
	}
	allowed := effectiveAllowedLabels(target)
	var candidateLabels []string
	for _, key := range discoveredKeys {
		trimmed := strings.TrimSpace(key)
		if _, ok := allowed[trimmed]; ok && !isDeniedLabel(trimmed) {
			candidateLabels = append(candidateLabels, trimmed)
		}
	}
	if len(candidateLabels) == 0 {
		candidateLabels = sortedAllowedLabels(allowed)
	}
	sort.Strings(candidateLabels)
	out := make([]string, 0, len(candidateLabels))
	for _, label := range candidateLabels {
		out = append(out, fmt.Sprintf(`{%s=~".+"}`, label))
	}
	return out
}

func buildVolumeQuery(target TargetConfig, matcher string, observedAt time.Time) url.Values {
	query := timeQuery(observedAt)
	if !observedAt.IsZero() {
		start := observedAt.Add(-normalizedSeriesLookback(target))
		if start.Before(observedAt) {
			query.Set("start", fmt.Sprintf("%d", start.UnixNano()))
		}
	}
	if trimmed := strings.TrimSpace(matcher); trimmed != "" {
		query.Set("query", trimmed)
	}
	query.Set("limit", fmt.Sprintf("%d", normalizedResourceLimit(target.ResourceLimit)))
	if targetLabels := sortedAllowedLabels(effectiveAllowedLabels(target)); len(targetLabels) > 0 {
		query.Set("targetLabels", strings.Join(targetLabels, ","))
	}
	return query
}

func normalizedSeriesLookback(target TargetConfig) time.Duration {
	if target.SeriesLookback > 0 {
		return target.SeriesLookback
	}
	return defaultSeriesLookback
}

func declaredMatchState(target TargetConfig, id string) string {
	if _, ok := target.DeclaredIDs[strings.TrimSpace(id)]; ok {
		return MatchStateMatchedDeclared
	}
	return MatchStateNotCompared
}

func normalizedResourceLimit(value int) int {
	switch {
	case value <= 0:
		return defaultResourceLimit
	case value > maxResourceLimit:
		return maxResourceLimit
	default:
		return value
	}
}

func normalizedLabelValueLimit(value int) int {
	switch {
	case value <= 0:
		return defaultLabelValueLimit
	case value > maxLabelValueLimit:
		return maxLabelValueLimit
	default:
		return value
	}
}

func isStale(updatedAt time.Time, observedAt time.Time, staleAfter time.Duration) bool {
	if staleAfter <= 0 || updatedAt.IsZero() || observedAt.IsZero() {
		return false
	}
	return updatedAt.UTC().Before(observedAt.UTC().Add(-staleAfter))
}
