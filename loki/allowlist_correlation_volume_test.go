// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

func TestCustomAllowedLabelsEndToEndAcrossAllEnvelopes(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"app", "region", "namespace", "pod"}})
		case "/loki/api/v1/label/app/values":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"checkout"}})
		case "/loki/api/v1/label/region/values":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"eu-west-1"}})
		case "/loki/api/v1/series":
			writeJSON(t, w, map[string]any{
				"status": "success",
				"data": []map[string]string{{
					"app":       "checkout",
					"region":    "eu-west-1",
					"namespace": "SHOULD-NOT-APPEAR-NS",
					"pod":       "SHOULD-NOT-APPEAR-POD",
				}},
			})
		case "/loki/api/v1/rules":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte(`prod:
- name: checkout.rules
  rules:
  - alert: HighErrors
    expr: rate({app="checkout", region="eu-west-1", namespace="SHOULD-NOT-APPEAR-NS"}[5m]) > 0
    labels:
      severity: page
      region: eu-west-1
      app: checkout
      pod: SHOULD-NOT-APPEAR-POD
`))
		case "/prometheus/api/v1/alerts":
			writeJSON(t, w, map[string]any{
				"status": "success",
				"data": map[string]any{
					"alerts": []map[string]any{{
						"labels": map[string]string{
							"alertname": "HighErrors",
							"severity":  "page",
							"region":    "eu-west-1",
							"app":       "checkout",
							"pod":       "SHOULD-NOT-APPEAR-POD",
						},
						"state": "firing",
					}},
				},
			})
		default:
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	httpClient, err := NewHTTPClient(HTTPClientConfig{
		BaseURL: server.URL,
		Client:  server.Client(),
		Now:     func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}

	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-loki-parity",
		Targets: []TargetConfig{{
			ScopeID:       "loki:tenant:prod",
			InstanceID:    "loki-prod",
			BaseURL:       server.URL,
			AllowedLabels: []string{"app", "region"},
			Enabled:       true,
		}},
		ClientFactory: func(TargetConfig) (EvidenceClient, error) { return httpClient, nil },
		Now:           func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}

	res, err := source.Collect(context.Background(), testClaim(), testGrantAt(fixedNow))
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if _, err := collector.NewValidator(grantContract()).ValidateResult(res); err != nil {
		t.Fatalf("ValidateResult() error = %v", err)
	}

	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	body := string(encoded)
	for _, forbidden := range []string{"SHOULD-NOT-APPEAR-NS", "SHOULD-NOT-APPEAR-POD"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("non-allowlisted label %q leaked:\n%s", forbidden, body)
		}
	}

	var sawSeriesRegion, sawRuleRegion, sawAlertRegion bool
	for _, fact := range res.Facts {
		switch fact.Kind {
		case KindObservedLogSignal:
			if fact.Payload["signal_kind"] == SignalKindSeries {
				labels, _ := fact.Payload["stream_labels"].(map[string]string)
				if labels["region"] == "eu-west-1" && labels["app"] == "checkout" && labels["namespace"] == "" {
					sawSeriesRegion = true
				}
			}
		case KindObservedRule:
			labels, _ := fact.Payload["labels"].(map[string]string)
			if labels["region"] == "eu-west-1" && labels["app"] == "checkout" {
				sawRuleRegion = true
			}
		case KindActiveAlert:
			labels, _ := fact.Payload["labels"].(map[string]string)
			if labels["region"] == "eu-west-1" && labels["app"] == "checkout" {
				sawAlertRegion = true
			}
		}
	}
	if !sawSeriesRegion || !sawRuleRegion || !sawAlertRegion {
		t.Fatalf("custom AllowedLabels 'region' missing across envelopes: series=%v rule=%v alert=%v\n%s",
			sawSeriesRegion, sawRuleRegion, sawAlertRegion, body)
	}

	// Direct envelope defense-in-depth: custom allowlist strips non-allowlisted labels.
	customCtx := testEnvelopeContext()
	customCtx.AllowedLabels = []string{"app", "region"}
	sigEnv, err := NewObservedLogSignalEnvelope(customCtx, LogSignal{
		ProviderObjectID: "s-custom",
		SignalKind:       SignalKindSeries,
		StreamLabels:     map[string]string{"app": "checkout", "region": "eu-west-1", "namespace": "dropped-ns"},
		DiscoveredLabelValues: []observabilityv1.LabelValueSet{
			{Name: "region", Values: []string{"eu-west-1"}},
			{Name: "namespace", Values: []string{"dropped-ns"}},
		},
	})
	if err != nil {
		t.Fatalf("NewObservedLogSignalEnvelope() error = %v", err)
	}
	assertPayloadForbidden(t, sigEnv, "dropped-ns")
}

func TestCorrelateAlertsAndRulesDisambiguationAndRecordingRules(t *testing.T) {
	t.Parallel()

	t.Run("duplicate rule names across namespaces stay unassigned without disambiguating group", func(t *testing.T) {
		t.Parallel()

		res := CollectionResult{
			Rules: []Rule{
				{ProviderObjectID: "ns1/shared:HighErrors", Namespace: "ns1", GroupName: "shared", RuleName: "HighErrors", RuleType: RuleTypeAlerting},
				{ProviderObjectID: "ns2/shared:HighErrors", Namespace: "ns2", GroupName: "shared", RuleName: "HighErrors", RuleType: RuleTypeAlerting},
			},
			ActiveAlerts: []ActiveAlert{
				{AlertUID: "a1", RuleName: "HighErrors", State: "firing"},
				{AlertUID: "a2", RuleName: "HighErrors", GroupName: "shared", State: "firing"},
			},
		}
		correlateAlertsAndRules(&res)
		for _, rule := range res.Rules {
			if rule.ActiveAlertCount != nil {
				t.Errorf("ambiguous rule %s got ActiveAlertCount=%d, want nil", rule.ProviderObjectID, *rule.ActiveAlertCount)
			}
			if rule.State != "" {
				t.Errorf("ambiguous rule %s got State=%q, want empty", rule.ProviderObjectID, rule.State)
			}
		}
		for _, alert := range res.ActiveAlerts {
			if alert.RuleUID != "" {
				t.Errorf("ambiguous alert %s got RuleUID=%q, want empty", alert.AlertUID, alert.RuleUID)
			}
		}
	})

	t.Run("recording rule does not receive alerts or block unique alerting rule", func(t *testing.T) {
		t.Parallel()

		res := CollectionResult{
			Rules: []Rule{
				{ProviderObjectID: "ns1/g1:HighErrors", Namespace: "ns1", GroupName: "g1", RuleName: "HighErrors", RuleType: RuleTypeRecording},
				{ProviderObjectID: "ns1/g2:HighErrors", Namespace: "ns1", GroupName: "g2", RuleName: "HighErrors", RuleType: RuleTypeAlerting},
			},
			ActiveAlerts: []ActiveAlert{
				{AlertUID: "a1", RuleName: "HighErrors", State: "firing"},
			},
		}
		correlateAlertsAndRules(&res)
		if res.Rules[0].ActiveAlertCount != nil || res.Rules[0].State != "" {
			t.Fatalf("recording rule modified: %+v", res.Rules[0])
		}
		if res.Rules[1].ActiveAlertCount == nil || *res.Rules[1].ActiveAlertCount != 1 || res.Rules[1].State != "firing" {
			t.Fatalf("alerting rule not matched: %+v", res.Rules[1])
		}
		if res.ActiveAlerts[0].RuleUID != "ns1/g2:HighErrors" || res.ActiveAlerts[0].GroupName != "g2" {
			t.Fatalf("alert not enriched: %+v", res.ActiveAlerts[0])
		}
	})

	t.Run("distinct group name disambiguates duplicate rule names across namespaces", func(t *testing.T) {
		t.Parallel()

		res := CollectionResult{
			Rules: []Rule{
				{ProviderObjectID: "ns1/checkout.rules:HighErrors", Namespace: "ns1", GroupName: "checkout.rules", RuleName: "HighErrors", RuleType: RuleTypeAlerting},
				{ProviderObjectID: "ns2/billing.rules:HighErrors", Namespace: "ns2", GroupName: "billing.rules", RuleName: "HighErrors", RuleType: RuleTypeAlerting},
			},
			ActiveAlerts: []ActiveAlert{
				{AlertUID: "a1", RuleName: "HighErrors", GroupName: "checkout.rules", State: "firing"},
			},
		}
		correlateAlertsAndRules(&res)
		if res.Rules[0].ActiveAlertCount == nil || *res.Rules[0].ActiveAlertCount != 1 || res.Rules[0].State != "firing" {
			t.Fatalf("checkout rule not matched: %+v", res.Rules[0])
		}
		if res.Rules[1].ActiveAlertCount != nil || res.Rules[1].State != "" {
			t.Fatalf("billing rule falsely matched: %+v", res.Rules[1])
		}
		if res.ActiveAlerts[0].RuleUID != "ns1/checkout.rules:HighErrors" {
			t.Fatalf("alert RuleUID = %q, want ns1/checkout.rules:HighErrors", res.ActiveAlerts[0].RuleUID)
		}
	})
}

func TestCollectVolumeMultiMatcherAndDeduplication(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	var seenQueries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"app", "service"}})
		case "/loki/api/v1/label/app/values":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"checkout"}})
		case "/loki/api/v1/label/service/values":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"payments", "auth"}})
		case "/loki/api/v1/series":
			writeJSON(t, w, map[string]any{
				"status": "success",
				"data": []map[string]string{
					{"app": "checkout", "service": "payments"},
					{"service": "auth"},
				},
			})
		case "/loki/api/v1/index/volume":
			q := r.URL.Query().Get("query")
			seenQueries = append(seenQueries, q)
			switch q {
			case `{app=~".+"}`:
				writeJSON(t, w, map[string]any{
					"status": "success",
					"data": map[string]any{
						"resultType": "vector",
						"result": []map[string]any{
							{"metric": map[string]string{"app": "checkout", "service": "payments", "pod": "p1"}, "value": []any{float64(fixedNow.Unix()), "2000"}},
						},
					},
				})
			case `{service=~".+"}`:
				writeJSON(t, w, map[string]any{
					"status": "success",
					"data": map[string]any{
						"resultType": "vector",
						"result": []map[string]any{
							// Overlapping stream already returned by {app=~".+"} — must not double-count.
							{"metric": map[string]string{"app": "checkout", "service": "payments", "pod": "p1"}, "value": []any{float64(fixedNow.Unix()), "2000"}},
							// Stream lacking app label — only discovered by second matcher.
							{"metric": map[string]string{"service": "auth", "pod": "p2"}, "value": []any{float64(fixedNow.Unix()), "500"}},
						},
					},
				})
			default:
				t.Fatalf("unexpected volume query %q", q)
			}
		case "/loki/api/v1/rules":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte("{}\n"))
		case "/prometheus/api/v1/alerts":
			writeJSON(t, w, map[string]any{"status": "success", "data": map[string]any{"alerts": []any{}}})
		default:
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client(), Now: func() time.Time { return fixedNow }})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	res, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
		ScopeID: "s", InstanceID: "i", BaseURL: server.URL, CollectVolume: true,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}
	wantQueries := []string{`{app=~".+"}`, `{service=~".+"}`}
	if !reflect.DeepEqual(seenQueries, wantQueries) {
		t.Fatalf("volume queries = %v, want %v", seenQueries, wantQueries)
	}
	byStream := map[string]LogSignal{}
	for _, sig := range res.Signals {
		if sig.SignalKind == SignalKindLabelSet {
			if sig.VolumeBytes == nil || *sig.VolumeBytes != 2500 {
				t.Fatalf("overall VolumeBytes = %v, want 2500", sig.VolumeBytes)
			}
			if sig.VolumeStreams == nil || *sig.VolumeStreams != 2 {
				t.Fatalf("overall VolumeStreams = %v, want 2", sig.VolumeStreams)
			}
			continue
		}
		byStream[canonicalStreamLabelsKey(sig.StreamLabels)] = sig
	}
	checkout := byStream[canonicalStreamLabelsKey(map[string]string{"app": "checkout", "service": "payments"})]
	if checkout.VolumeBytes == nil || *checkout.VolumeBytes != 2000 {
		t.Fatalf("checkout VolumeBytes = %v, want 2000 (not double-counted)", checkout.VolumeBytes)
	}
	auth := byStream[canonicalStreamLabelsKey(map[string]string{"service": "auth"})]
	if auth.VolumeBytes == nil || *auth.VolumeBytes != 500 {
		t.Fatalf("auth VolumeBytes = %v, want 500 (from second matcher)", auth.VolumeBytes)
	}
}

func TestParseInt64AnyAndVolumeTotalsOverflowGuards(t *testing.T) {
	t.Parallel()

	rejectCases := []any{
		"+Inf",
		"-Inf",
		"NaN",
		"1e20",
		"9223372036854775808",
		"-1",
		"-42.5",
		math.NaN(),
		math.Inf(1),
		math.Inf(-1),
		float64(9223372036854775808.0),
		float64(-1.0),
		int64(-5),
		int(-3),
	}
	for _, raw := range rejectCases {
		if got, ok := parseInt64Any(raw); ok {
			t.Errorf("parseInt64Any(%#v) = (%d, true), want rejected", raw, got)
		}
	}

	var totals volumeTotals
	totals.add(math.MaxInt64-5, true, math.MaxInt64-2, true, math.MaxInt64-1, true)
	totals.add(100, true, 100, true, 100, true)
	if totals.bytes != math.MaxInt64 || totals.streams != math.MaxInt64 || totals.entries != math.MaxInt64 {
		t.Fatalf("volumeTotals did not saturate at MaxInt64: %+v", totals)
	}
}

func TestCollectLabelsDoesNotDoubleCountRedactions(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"app"}})
		case "/loki/api/v1/label/app/values":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"checkout", "ghp_CANARYTOKEN1234567890"}})
		default:
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	res := CollectionResult{ObservedAt: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	if _, err := client.collectLabels(context.Background(), TargetConfig{InstanceID: "i"}, &res); err != nil {
		t.Fatalf("collectLabels() error = %v", err)
	}
	if res.Stats.Redactions != 1 {
		t.Fatalf("Stats.Redactions = %d, want 1 (not double-counted)", res.Stats.Redactions)
	}
}

// TestIsDeniedLabelRejectsPIIAndHighCardinalityVariants pins the deny-list
// backstop: common PII and high-cardinality label variants stay rejected even
// when an operator lists them in allowed_labels, while the default structural
// labels survive.
func TestIsDeniedLabelRejectsPIIAndHighCardinalityVariants(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"instance_id", "user_name", "session", "email_address", "pod_id",
		"user_agent", "customer_user", "browser_session_key", "contact_email",
		"ec2_instance", "pod_template_hash", "parent_trace", "USER_NAME",
	} {
		if !isDeniedLabel(name) {
			t.Errorf("isDeniedLabel(%q) = false, want true", name)
		}
	}
	for _, name := range defaultAllowedLabels {
		if isDeniedLabel(name) {
			t.Errorf("isDeniedLabel(default %q) = true, want false", name)
		}
	}

	allowed := resolveAllowedLabels([]string{"app", "instance_id", "user_name", "session", "email_address", "region"})
	if got := sortedAllowedLabels(allowed); !reflect.DeepEqual(got, []string{"app", "region"}) {
		t.Fatalf("resolveAllowedLabels() = %v, want [app region]", got)
	}
	kept, _ := filterStreamLabels(map[string]string{
		"app":           "checkout",
		"instance_id":   "CANARY-INSTANCE-ID-881",
		"user_name":     "CANARY-USER-NAME-882",
		"session":       "CANARY-SESSION-883",
		"email_address": "canary-884@example.test",
	}, allowed)
	if !reflect.DeepEqual(kept, map[string]string{"app": "checkout"}) {
		t.Fatalf("filterStreamLabels() = %v, want only app", kept)
	}
}
