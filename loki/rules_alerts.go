// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	alertsEndpoint            = "/prometheus/api/v1/alerts"
	volumeEndpoint            = "/loki/api/v1/index/volume"
	alertsResourceClass       = ResourceClassActiveAlert
	volumeResourceClass       = ResourceClassLogSignal
	volumeWarningID           = "index_volume"
	maxAlertValueLen          = 64
	float64Int64OverflowBound = 9223372036854775808.0 // 2^63
)

type alertsData struct {
	Alerts []alertResource `json:"alerts"`
}

type alertResource struct {
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	State        string            `json:"state"`
	ActiveAt     string            `json:"activeAt"`
	UpdatedAt    string            `json:"updatedAt"`
	Value        string            `json:"value"`
	Fingerprint  string            `json:"fingerprint"`
	GeneratorURL string            `json:"generatorURL"`
	GroupName    string            `json:"group"`
}

type volumeData struct {
	ResultType string         `json:"resultType"`
	Result     []volumeSample `json:"result"`
}

type volumeSample struct {
	Metric  map[string]string `json:"metric"`
	Value   []any             `json:"value"`
	Bytes   *int64            `json:"bytes,omitempty"`
	Streams *int64            `json:"streams,omitempty"`
	Entries *int64            `json:"entries,omitempty"`
}

type volumeTotals struct {
	bytes      int64
	streams    int64
	entries    int64
	hasBytes   bool
	hasStreams bool
	hasEntries bool
}

func (c HTTPClient) collectRules(ctx context.Context, target TargetConfig, result *CollectionResult) error {
	var response rulesNamespace
	ok, err := c.doYAML(ctx, target, rulesEndpoint, nil, &response, result, rulesResourceClass)
	if err != nil || !ok {
		return err
	}
	result.Stats.PagesFetched++
	allowed := effectiveAllowedLabels(target)

	namespaces := make([]string, 0, len(response))
	for namespace := range response {
		namespaces = append(namespaces, namespace)
	}
	sort.Strings(namespaces)

	seen := map[string]struct{}{}
	candidates := make([]Rule, 0)
	for _, namespace := range namespaces {
		groups := slices.Clone(response[namespace])
		slices.SortFunc(groups, func(a, b ruleGroupResource) int {
			return cmp.Compare(strings.TrimSpace(a.Name), strings.TrimSpace(b.Name))
		})
		for _, group := range groups {
			for _, raw := range group.Rules {
				normalized := normalizeRule(namespace, group, raw, target, allowed, result.ObservedAt)
				if normalized.ProviderObjectID == "" {
					continue
				}
				if _, exists := seen[normalized.ProviderObjectID]; exists {
					continue
				}
				seen[normalized.ProviderObjectID] = struct{}{}
				candidates = append(candidates, normalized)
			}
		}
	}

	slices.SortFunc(candidates, func(a, b Rule) int {
		if c := cmp.Compare(a.Namespace, b.Namespace); c != 0 {
			return c
		}
		if c := cmp.Compare(a.GroupName, b.GroupName); c != 0 {
			return c
		}
		if c := cmp.Compare(a.RuleName, b.RuleName); c != 0 {
			return c
		}
		return cmp.Compare(a.ProviderObjectID, b.ProviderObjectID)
	})

	limit := normalizedResourceLimit(target.ResourceLimit)
	truncated := false
	for _, normalized := range candidates {
		if len(result.Rules) >= limit {
			truncated = true
			break
		}
		result.Rules = append(result.Rules, normalized)
		recordObservationStats(normalized.FreshnessState, normalized.QueryRedacted, result)
	}
	if truncated {
		result.Stats.Truncated = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: rulesResourceClass,
			Reason:        WarningTruncated,
		})
	}
	return nil
}

func (c HTTPClient) collectActiveAlerts(ctx context.Context, target TargetConfig, result *CollectionResult) error {
	if !shouldCollectActiveAlerts(target) {
		return nil
	}
	var response apiResponse[alertsData]
	ok, err := c.doJSON(ctx, target, alertsEndpoint, nil, &response, result, alertsResourceClass)
	if err != nil || !ok {
		return err
	}
	result.Stats.PagesFetched++
	allowed := effectiveAllowedLabels(target)

	seen := map[string]struct{}{}
	candidates := make([]ActiveAlert, 0, len(response.Data.Alerts))
	for _, raw := range response.Data.Alerts {
		normalized, redacted := normalizeActiveAlert(raw, allowed)
		if normalized.AlertUID == "" {
			continue
		}
		if _, exists := seen[normalized.AlertUID]; exists {
			continue
		}
		seen[normalized.AlertUID] = struct{}{}
		if redacted {
			result.Stats.Redactions++
		}
		candidates = append(candidates, normalized)
	}

	slices.SortFunc(candidates, func(a, b ActiveAlert) int {
		if c := cmp.Compare(a.RuleName, b.RuleName); c != 0 {
			return c
		}
		if c := cmp.Compare(a.State, b.State); c != 0 {
			return c
		}
		return cmp.Compare(a.AlertUID, b.AlertUID)
	})

	limit := normalizedResourceLimit(target.ResourceLimit)
	truncated := false
	for _, alert := range candidates {
		if len(result.ActiveAlerts) >= limit {
			truncated = true
			break
		}
		result.ActiveAlerts = append(result.ActiveAlerts, alert)
	}
	if truncated {
		result.Stats.Truncated = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: alertsResourceClass,
			Reason:        WarningTruncated,
		})
	}
	correlateAlertsAndRules(result)
	return nil
}

type groupRuleKey struct {
	groupName string
	ruleName  string
}

func correlateAlertsAndRules(result *CollectionResult) {
	if len(result.ActiveAlerts) == 0 || len(result.Rules) == 0 {
		return
	}
	byNameIdx := map[string]int{}
	byNameCount := map[string]int{}
	byGroupIdx := map[groupRuleKey]int{}
	byGroupCount := map[groupRuleKey]int{}
	for i := range result.Rules {
		rule := &result.Rules[i]
		if rule.RuleName == "" || rule.RuleType == RuleTypeRecording {
			continue
		}
		byNameIdx[rule.RuleName] = i
		byNameCount[rule.RuleName]++
		if rule.GroupName != "" {
			gk := groupRuleKey{groupName: rule.GroupName, ruleName: rule.RuleName}
			byGroupIdx[gk] = i
			byGroupCount[gk]++
		}
	}
	ruleAlertCounts := map[int]int{}
	ruleAlertState := map[int]string{}
	for i := range result.ActiveAlerts {
		alert := &result.ActiveAlerts[i]
		if alert.RuleName == "" {
			continue
		}
		matchedIdx := -1
		if alert.GroupName != "" {
			gk := groupRuleKey{groupName: alert.GroupName, ruleName: alert.RuleName}
			if byGroupCount[gk] == 1 {
				matchedIdx = byGroupIdx[gk]
			}
		} else if byNameCount[alert.RuleName] == 1 {
			matchedIdx = byNameIdx[alert.RuleName]
		}
		if matchedIdx < 0 {
			continue
		}
		ruleAlertCounts[matchedIdx]++
		if alert.State == "firing" || ruleAlertState[matchedIdx] == "" {
			ruleAlertState[matchedIdx] = alert.State
		}
		matched := result.Rules[matchedIdx]
		if alert.RuleUID == "" {
			alert.RuleUID = matched.ProviderObjectID
		}
		if alert.GroupName == "" {
			alert.GroupName = matched.GroupName
		}
	}
	for idx, count := range ruleAlertCounts {
		rule := &result.Rules[idx]
		c := count
		rule.ActiveAlertCount = &c
		if rule.State == "" && ruleAlertState[idx] != "" {
			rule.State = ruleAlertState[idx]
		}
	}
}

func (c HTTPClient) collectVolume(ctx context.Context, target TargetConfig, discoveredKeys []string, result *CollectionResult) error {
	if !target.CollectVolume {
		return nil
	}
	matchers := resolveSeriesMatchers(target, discoveredKeys)
	if len(matchers) == 0 {
		matchers = []string{""}
	}
	allowed := effectiveAllowedLabels(target)
	byStream := map[string]*volumeTotals{}
	seenMetrics := map[string]struct{}{}
	var overall volumeTotals

	for _, matcher := range matchers {
		query := buildVolumeQuery(target, matcher, result.ObservedAt)
		var response apiResponse[volumeData]
		ok, err := c.doJSON(ctx, target, volumeEndpoint, query, &response, result, volumeResourceClass)
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		result.Stats.PagesFetched++
		matcherSeen := make(map[string]struct{}, len(response.Data.Result))
		for _, sample := range response.Data.Result {
			fp := fingerprintMetric(sample.Metric)
			if fp != "" {
				if _, dup := seenMetrics[fp]; dup {
					continue
				}
				matcherSeen[fp] = struct{}{}
			}
			streamLabels, rejected := filterStreamLabels(sample.Metric, allowed)
			if rejected > 0 {
				result.Stats.Redactions += rejected
			}
			bytesVal, hasBytes := parseVolumeBytes(sample)
			streamsVal, hasStreams := parseVolumeStreams(sample)
			entriesVal, hasEntries := parseVolumeEntries(sample)
			if !hasBytes && !hasStreams && !hasEntries {
				continue
			}
			if !hasStreams {
				streamsVal = 1
				hasStreams = true
			}
			overall.add(bytesVal, hasBytes, streamsVal, hasStreams, entriesVal, hasEntries)
			if len(streamLabels) == 0 {
				continue
			}
			key := canonicalStreamLabelsKey(streamLabels)
			entry := byStream[key]
			if entry == nil {
				entry = &volumeTotals{}
				byStream[key] = entry
			}
			entry.add(bytesVal, hasBytes, streamsVal, hasStreams, entriesVal, hasEntries)
		}
		for fp := range matcherSeen {
			seenMetrics[fp] = struct{}{}
		}
	}

	for i := range result.Signals {
		sig := &result.Signals[i]
		if sig.SignalKind == SignalKindLabelSet {
			overall.applyTo(sig)
			continue
		}
		if len(sig.StreamLabels) == 0 {
			continue
		}
		if entry := byStream[canonicalStreamLabelsKey(sig.StreamLabels)]; entry != nil {
			entry.applyTo(sig)
		}
	}
	return nil
}

func fingerprintMetric(metric map[string]string) string {
	keys := sortedKeys(metric)
	if len(keys) == 0 {
		return ""
	}
	parts := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		parts = append(parts, k, metric[k])
	}
	return fingerprintJoined(parts...)
}

func saturatingAddInt64(a, b int64) int64 {
	if b <= 0 {
		return a
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func (t *volumeTotals) add(bytes int64, hasBytes bool, streams int64, hasStreams bool, entries int64, hasEntries bool) {
	if hasBytes && bytes >= 0 {
		t.bytes = saturatingAddInt64(t.bytes, bytes)
		t.hasBytes = true
	}
	if hasStreams && streams >= 0 {
		t.streams = saturatingAddInt64(t.streams, streams)
		t.hasStreams = true
	}
	if hasEntries && entries >= 0 {
		t.entries = saturatingAddInt64(t.entries, entries)
		t.hasEntries = true
	}
}

func (t *volumeTotals) applyTo(sig *LogSignal) {
	if t.hasBytes {
		v := t.bytes
		sig.VolumeBytes = &v
	}
	if t.hasStreams {
		v := t.streams
		sig.VolumeStreams = &v
	}
	if t.hasEntries {
		v := t.entries
		sig.VolumeEntries = &v
	}
}

func parseVolumeBytes(sample volumeSample) (int64, bool) {
	if sample.Bytes != nil && *sample.Bytes >= 0 {
		return *sample.Bytes, true
	}
	if len(sample.Value) >= 2 {
		if n, ok := parseInt64Any(sample.Value[1]); ok && n >= 0 {
			return n, true
		}
	}
	return 0, false
}

func parseVolumeStreams(sample volumeSample) (int64, bool) {
	if sample.Streams != nil && *sample.Streams >= 0 {
		return *sample.Streams, true
	}
	return 0, false
}

func parseVolumeEntries(sample volumeSample) (int64, bool) {
	if sample.Entries != nil && *sample.Entries >= 0 {
		return *sample.Entries, true
	}
	return 0, false
}

func parseInt64Any(raw any) (int64, bool) {
	switch v := raw.(type) {
	case string:
		trimmed := strings.TrimSpace(v)
		if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			if n < 0 {
				return 0, false
			}
			return n, true
		}
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return float64ToNonNegativeInt64(f)
		}
	case float64:
		return float64ToNonNegativeInt64(v)
	case int64:
		if v < 0 {
			return 0, false
		}
		return v, true
	case int:
		if v < 0 {
			return 0, false
		}
		return int64(v), true
	}
	return 0, false
}

func float64ToNonNegativeInt64(f float64) (int64, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f >= float64Int64OverflowBound {
		return 0, false
	}
	return int64(f), true
}

func canonicalStreamLabelsKey(labels map[string]string) string {
	keys := sortedKeys(labels)
	parts := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, "\x00")
}

func shouldCollectActiveAlerts(target TargetConfig) bool {
	if target.CollectActiveAlerts == nil {
		return true
	}
	return *target.CollectActiveAlerts
}

func formatScalarAlertValue(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxAlertValueLen {
		return ""
	}
	if containsSecretPattern(trimmed) || emailPattern.MatchString(trimmed) {
		return ""
	}
	return fmt.Sprint(trimmed)
}
