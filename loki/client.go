// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

const (
	defaultHTTPTimeout     = 30 * time.Second
	defaultResourceLimit   = 100
	defaultLabelValueLimit = 100
	maxResourceLimit       = 10000
	maxLabelValueLimit     = 1000
	maxHTTPRetries         = 2
	labelsEndpoint         = "/loki/api/v1/labels"
	seriesEndpoint         = "/loki/api/v1/series"
	rulesEndpoint          = "/loki/api/v1/rules"
	labelsResourceClass    = ResourceClassLogSignal
	seriesResourceClass    = ResourceClassLogSignal
	rulesResourceClass     = ResourceClassRule
	// defaultSeriesLookback bounds the /loki/api/v1/series query window when
	// TargetConfig.SeriesLookback is unset. Generous enough to avoid dropping
	// series that are still within a typical observability retention window.
	defaultSeriesLookback = 24 * time.Hour
)

// HTTPClient reads bounded Loki metadata through REST APIs.
type HTTPClient struct {
	baseURL    *url.URL
	httpClient HTTPDoer
	now        func() time.Time
}

type rulesNamespace map[string][]ruleGroupResource

type ruleGroupResource struct {
	Name           string         `yaml:"name"`
	Interval       string         `yaml:"interval"`
	LastEvaluation string         `yaml:"lastEvaluation"`
	LastEvalSnake  string         `yaml:"last_evaluation"`
	Rules          []ruleResource `yaml:"rules"`
}

type ruleResource struct {
	Alert          string         `yaml:"alert"`
	Record         string         `yaml:"record"`
	Expr           string         `yaml:"expr"`
	For            string         `yaml:"for"`
	State          string         `yaml:"state"`
	LastEvaluation string         `yaml:"lastEvaluation"`
	LastEvalSnake  string         `yaml:"last_evaluation"`
	Labels         map[string]any `yaml:"labels"`
	Annotations    map[string]any `yaml:"annotations"`
}

// NewHTTPClient builds a bounded Loki REST client.
func NewHTTPClient(config HTTPClientConfig) (HTTPClient, error) {
	base, err := transport.ParseBaseURL("loki", config.BaseURL)
	if err != nil {
		return HTTPClient{}, err
	}
	// Credentials and tenant headers travel on requests, so cleartext HTTP is
	// allowed only to a loopback host (a local test double or a sidecar proxy).
	if base.Scheme == "http" && !isLoopbackHost(base.Hostname()) {
		return HTTPClient{}, fmt.Errorf("loki base_url must use https unless the host is loopback")
	}
	client := config.Client
	if client == nil {
		client = transport.NoRedirectHTTPClient(defaultHTTPTimeout)
	}
	now := config.Now
	if now == nil {
		now = time.Now
	}
	return HTTPClient{baseURL: base, httpClient: client, now: now}, nil
}

func (c HTTPClient) currentTime() time.Time {
	if c.now != nil {
		return c.now().UTC()
	}
	return time.Now().UTC()
}

func isLoopbackHost(host string) bool {
	if strings.ToLower(host) == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CollectObservedMetadata fetches Loki metadata (labels, allowlisted label
// values, series, optional volume summaries, ruler rules, and active alerts)
// without ever querying raw log line bodies or emitting credentials, PII, or
// non-allowlisted high-cardinality labels.
func (c HTTPClient) CollectObservedMetadata(ctx context.Context, target TargetConfig) (CollectionResult, error) {
	result := CollectionResult{
		Source: SourceInstance{
			Provider:         ProviderLoki,
			SourceInstanceID: strings.TrimSpace(target.InstanceID),
		},
		ObservedAt: c.currentTime(),
	}
	if tenant := strings.TrimSpace(target.TenantID); tenant != "" {
		result.Source.TenantPresent = true
		result.Source.TenantFingerprint = fingerprint(tenant)
		result.Source.TenantRedacted = true
	}
	discoveredKeys, err := c.collectLabels(ctx, target, &result)
	if err != nil {
		return result, err
	}
	if err := c.collectSeries(ctx, target, discoveredKeys, &result); err != nil {
		return result, err
	}
	if err := c.collectVolume(ctx, target, discoveredKeys, &result); err != nil {
		return result, err
	}
	if err := c.collectRules(ctx, target, &result); err != nil {
		return result, err
	}
	if err := c.collectActiveAlerts(ctx, target, &result); err != nil {
		return result, err
	}
	result.Stats.Signals = len(result.Signals)
	result.Stats.Rules = len(result.Rules)
	result.Stats.ActiveAlerts = len(result.ActiveAlerts)
	result.Stats.Warnings = len(result.Warnings)
	return result, nil
}

func (c HTTPClient) collectLabels(ctx context.Context, target TargetConfig, result *CollectionResult) ([]string, error) {
	var response apiResponse[[]string]
	ok, err := c.doJSON(ctx, target, labelsEndpoint, timeQuery(result.ObservedAt), &response, result, labelsResourceClass)
	if err != nil || !ok {
		return nil, err
	}
	result.Stats.PagesFetched++
	labelKeys := cleanUniqueStringSlice(response.Data)
	values, err := c.collectAllowedLabelValues(ctx, target, labelKeys, result)
	if err != nil {
		return nil, err
	}
	if len(labelKeys) == 0 && len(values.counts) == 0 {
		return labelKeys, nil
	}
	signal := LogSignal{
		ProviderObjectID:      strings.TrimSpace(fingerprintJoined("labels", strings.Join(labelKeys, ","))),
		SignalKind:            SignalKindLabelSet,
		LabelKeys:             labelKeys,
		LabelValueCounts:      values.counts,
		DiscoveredLabelValues: values.discovered,
		LastSeenAt:            result.ObservedAt,
		FreshnessState:        FreshnessCurrent,
		Outcome:               OutcomeObserved,
	}
	result.Signals = append(result.Signals, signal)
	recordObservationStats(signal.FreshnessState, false, result)
	return labelKeys, nil
}

type labelValueMetadata struct {
	counts     map[string]int
	discovered []observabilityv1.LabelValueSet
}

func (c HTTPClient) collectAllowedLabelValues(
	ctx context.Context,
	target TargetConfig,
	labelKeys []string,
	result *CollectionResult,
) (labelValueMetadata, error) {
	allowedSet := effectiveAllowedLabels(target)
	queryLabels, rejected := selectLabelValueTargets(target.LabelValueNames, labelKeys, allowedSet)
	for _, label := range rejected {
		result.Stats.HighCardinalityRejected++
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: ResourceClassLogSignal,
			ResourceID:    "label:" + label,
			Reason:        WarningHighCardinality,
		})
	}
	out := labelValueMetadata{counts: map[string]int{}}
	limit := normalizedLabelValueLimit(target.MaxLabelValuesPerLabel)
	for _, label := range queryLabels {
		var response apiResponse[[]string]
		endpoint := "/loki/api/v1/label/" + url.PathEscape(label) + "/values"
		ok, err := c.doJSON(ctx, target, endpoint, timeQuery(result.ObservedAt), &response, result, labelsResourceClass)
		if err != nil {
			return labelValueMetadata{}, err
		}
		if !ok {
			continue
		}
		result.Stats.PagesFetched++
		values := cleanUniqueStringSlice(response.Data)
		out.counts[label] = len(values)
		if len(values) > limit {
			result.Stats.HighCardinalityRejected++
			result.Warnings = append(result.Warnings, Warning{
				ResourceClass: ResourceClassLogSignal,
				ResourceID:    "label:" + label,
				Reason:        WarningHighCardinality,
			})
			continue
		}
		safeValues := make([]string, 0, len(values))
		for _, value := range values {
			safe, ok := sanitizePlaintextLabelValue(value)
			if !ok {
				result.Stats.Redactions++
				continue
			}
			if safe != "" {
				safeValues = append(safeValues, safe)
			}
		}
		if len(safeValues) > 0 {
			out.discovered = append(out.discovered, observabilityv1.LabelValueSet{
				Name:   label,
				Values: safeValues,
			})
		}
	}
	return out, nil
}

func (c HTTPClient) collectSeries(ctx context.Context, target TargetConfig, discoveredKeys []string, result *CollectionResult) error {
	var response apiResponse[[]map[string]string]
	ok, err := c.doJSON(ctx, target, seriesEndpoint, seriesQueryWithLabels(target, discoveredKeys, result.ObservedAt), &response, result, seriesResourceClass)
	if err != nil || !ok {
		return err
	}
	result.Stats.PagesFetched++
	allowed := effectiveAllowedLabels(target)
	seen := map[string]struct{}{}
	candidates := make([]LogSignal, 0, len(response.Data))
	for _, series := range response.Data {
		normalized, rejected := normalizeSeriesWithAllowed(series, result.ObservedAt, target, allowed, result.ObservedAt)
		if normalized.ProviderObjectID == "" {
			continue
		}
		if _, exists := seen[normalized.ProviderObjectID]; exists {
			continue
		}
		seen[normalized.ProviderObjectID] = struct{}{}
		if rejected > 0 {
			result.Stats.Redactions += rejected
		}
		candidates = append(candidates, normalized)
	}
	slices.SortFunc(candidates, func(a, b LogSignal) int {
		return cmp.Compare(a.ProviderObjectID, b.ProviderObjectID)
	})
	limit := normalizedResourceLimit(target.ResourceLimit)
	seriesRetained := 0
	truncated := false
	for _, normalized := range candidates {
		// Series budget is tracked independently from the label_set signal so
		// collectLabels never steals capacity from series observations.
		if seriesRetained >= limit {
			truncated = true
			break
		}
		seriesRetained++
		result.Signals = append(result.Signals, normalized)
		recordObservationStats(normalized.FreshnessState, false, result)
	}
	if truncated {
		result.Stats.Truncated = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: seriesResourceClass,
			Reason:        WarningTruncated,
		})
	}
	return nil
}

func cleanUniqueStringSlice(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	sort.Strings(out)
	return out
}
