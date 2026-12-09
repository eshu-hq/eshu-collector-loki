// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

func TestAcceptancePlaintextStreamLabelsRulesAlertsAndVolume(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	staleEval := fixedNow.Add(-48 * time.Hour).Format(time.RFC3339)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			writeJSON(t, w, map[string]any{
				"status": "success",
				"data":   []string{"app", "cluster", "namespace", "service_name", "pod", "instance", "trace_id", "user_id"},
			})
		case "/loki/api/v1/label/app/values":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"checkout-prod", "billing-prod"}})
		case "/loki/api/v1/label/cluster/values":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"us-east-1"}})
		case "/loki/api/v1/label/namespace/values":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"payments"}})
		case "/loki/api/v1/label/service_name/values":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"checkout"}})
		case "/loki/api/v1/series":
			// No job label on streams; matchers must still capture them.
			matchers := r.URL.Query()["match[]"]
			if len(matchers) == 0 {
				t.Fatalf("expected non-empty series matchers")
			}
			for _, m := range matchers {
				if m == `{job=~".+"}` {
					t.Fatalf("fallback matcher still hardcoded to job when job label absent: %v", matchers)
				}
			}
			writeJSON(t, w, map[string]any{
				"status": "success",
				"data": []map[string]string{{
					"cluster":      "us-east-1",
					"namespace":    "payments",
					"app":          "checkout-prod",
					"service_name": "checkout",
					"pod":          "checkout-pod-CANARY",
					"instance":     "10.0.0.5:8080",
					"trace_id":     "trace-CANARY",
					"user_id":      "user-CANARY",
				}},
			})
		case "/loki/api/v1/index/volume":
			writeJSON(t, w, map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "vector",
					"result": []map[string]any{
						{
							"metric": map[string]string{
								"cluster":      "us-east-1",
								"namespace":    "payments",
								"app":          "checkout-prod",
								"service_name": "checkout",
								"pod":          "checkout-pod-1",
							},
							"value": []any{float64(fixedNow.Unix()), "2048"},
						},
						{
							"metric": map[string]string{
								"cluster":      "us-east-1",
								"namespace":    "payments",
								"app":          "checkout-prod",
								"service_name": "checkout",
								"pod":          "checkout-pod-2",
							},
							"value": []any{float64(fixedNow.Unix()), "1024"},
						},
					},
				},
			})
		case "/loki/api/v1/rules":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte(`prod:
- name: checkout.rules
  rules:
  - alert: HighLogErrors
    expr: sum(rate({app="checkout-prod", namespace="payments", pod="checkout-pod-CANARY"} |= "timeout" [5m])) > 0
    for: 5m
    state: firing
    lastEvaluation: "` + staleEval + `"
    labels:
      severity: page
      service: checkout
      namespace: payments
      team: payments-eng
      pod: checkout-pod-CANARY
    annotations:
      summary: Checkout error spike
      runbook_url: https://user:PASS-CANARY@runbooks.example.test/checkout?token=TOK-CANARY&env=prod#frag-CANARY
      internal_debug: DEBUG-CANARY
`))
		case "/prometheus/api/v1/alerts":
			writeJSON(t, w, map[string]any{
				"status": "success",
				"data": map[string]any{
					"alerts": []map[string]any{{
						"labels": map[string]string{
							"alertname": "HighLogErrors",
							"severity":  "page",
							"service":   "checkout",
							"namespace": "payments",
							"pod":       "checkout-pod-CANARY",
						},
						"annotations": map[string]string{
							"summary":        "Checkout error spike",
							"runbook_url":    "https://runbooks.example.test/checkout",
							"internal_debug": "ALERT-DEBUG-CANARY",
						},
						"state":        "firing",
						"activeAt":     "2026-06-01T11:55:00Z",
						"value":        "42",
						"generatorURL": "https://u:GEN-PASS-CANARY@loki.example.test/graph?api_key=GEN-KEY-CANARY#frag",
					}},
				},
			})
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{
		BaseURL: server.URL,
		Client:  server.Client(),
		Now:     func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}

	target := TargetConfig{
		ScopeID:       "loki:tenant:prod",
		InstanceID:    "loki-prod",
		BaseURL:       server.URL,
		ResourceLimit: 750,
		StaleAfter:    24 * time.Hour,
		CollectVolume: true,
		Enabled:       true,
	}
	res, err := client.CollectObservedMetadata(context.Background(), target)
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}

	if !res.ObservedAt.Equal(fixedNow) {
		t.Fatalf("ObservedAt = %v, want injected clock %v", res.ObservedAt, fixedNow)
	}
	if len(res.Signals) != 2 {
		t.Fatalf("len(Signals) = %d, want 2 (1 label_set + 1 series)", len(res.Signals))
	}

	labelSet := res.Signals[0]
	wantDiscovered := []observabilityv1.LabelValueSet{
		{Name: "app", Values: []string{"billing-prod", "checkout-prod"}},
		{Name: "cluster", Values: []string{"us-east-1"}},
		{Name: "namespace", Values: []string{"payments"}},
		{Name: "service_name", Values: []string{"checkout"}},
	}
	if !reflect.DeepEqual(labelSet.DiscoveredLabelValues, wantDiscovered) {
		t.Fatalf("DiscoveredLabelValues = %#v, want %#v", labelSet.DiscoveredLabelValues, wantDiscovered)
	}

	series := res.Signals[1]
	wantStreamLabels := map[string]string{
		"cluster":      "us-east-1",
		"namespace":    "payments",
		"app":          "checkout-prod",
		"service_name": "checkout",
	}
	if !reflect.DeepEqual(series.StreamLabels, wantStreamLabels) {
		t.Fatalf("StreamLabels = %#v, want %#v", series.StreamLabels, wantStreamLabels)
	}
	if series.VolumeBytes == nil || *series.VolumeBytes != 3072 {
		t.Fatalf("series.VolumeBytes = %v, want 3072", series.VolumeBytes)
	}
	if series.VolumeStreams == nil || *series.VolumeStreams != 2 {
		t.Fatalf("series.VolumeStreams = %v, want 2", series.VolumeStreams)
	}

	if len(res.Rules) != 1 {
		t.Fatalf("len(Rules) = %d, want 1", len(res.Rules))
	}
	rule := res.Rules[0]
	if rule.FreshnessState != FreshnessStale || rule.Outcome != OutcomeStale {
		t.Fatalf("stale rule freshness/outcome = %q/%q, want stale/stale", rule.FreshnessState, rule.Outcome)
	}
	if rule.For != "5m" || rule.State != "firing" {
		t.Fatalf("rule for/state = %q/%q, want 5m/firing", rule.For, rule.State)
	}
	if !strings.Contains(rule.Expression, `app="checkout-prod"`) || strings.Contains(rule.Expression, "checkout-pod-CANARY") {
		t.Fatalf("rule.Expression = %q, want sanitized expression keeping allowlisted labels and redacting pod", rule.Expression)
	}
	if rule.Labels["severity"] != "page" || rule.Labels["team"] != "payments-eng" || rule.Labels["pod"] != "" {
		t.Fatalf("rule.Labels = %#v", rule.Labels)
	}
	if rule.Annotations["summary"] != "Checkout error spike" || rule.Annotations["runbook_url"] != "https://runbooks.example.test/checkout?env=prod" {
		t.Fatalf("rule.Annotations = %#v", rule.Annotations)
	}

	if len(res.ActiveAlerts) != 1 {
		t.Fatalf("len(ActiveAlerts) = %d, want 1", len(res.ActiveAlerts))
	}
	alert := res.ActiveAlerts[0]
	if alert.RuleName != "HighLogErrors" || alert.Severity != "page" || alert.State != "firing" {
		t.Fatalf("alert = %+v", alert)
	}
	if alert.SanitizedGeneratorURL != "https://loki.example.test/graph" {
		t.Fatalf("SanitizedGeneratorURL = %q", alert.SanitizedGeneratorURL)
	}

	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("json.Marshal(res) error = %v", err)
	}
	for _, canary := range []string{
		"CANARY", "10.0.0.5", "DEBUG-CANARY",
	} {
		if strings.Contains(string(encoded), canary) {
			t.Fatalf("canary %q leaked into CollectionResult: %s", canary, string(encoded))
		}
	}
}
