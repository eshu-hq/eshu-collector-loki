// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestCollectRulesDeterministicUnderResourceLimitAcrossIterations(t *testing.T) {
	t.Parallel()

	rulesYAML := `zeta:
- name: z-group
  rules:
  - alert: ZetaAlert
    expr: rate({app="zeta"}[5m]) > 0
alpha:
- name: b-group
  rules:
  - alert: BetaRule
    expr: rate({app="beta"}[5m]) > 0
  - alert: AlphaRule
    expr: rate({app="alpha"}[5m]) > 0
- name: a-group
  rules:
  - alert: FirstRule
    expr: rate({app="first"}[5m]) > 0
middle:
- name: m-group
  rules:
  - alert: MidRule
    expr: rate({app="mid"}[5m]) > 0
`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{}})
		case "/loki/api/v1/series":
			writeJSON(t, w, map[string]any{"status": "success", "data": []map[string]string{}})
		case "/loki/api/v1/rules":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte(rulesYAML))
		case "/prometheus/api/v1/alerts":
			writeJSON(t, w, map[string]any{"status": "success", "data": map[string]any{"alerts": []any{}}})
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}

	wantIDs := []string{
		"alpha/a-group:FirstRule",
		"alpha/b-group:AlphaRule",
		"alpha/b-group:BetaRule",
	}
	for i := 0; i < 40; i++ {
		res, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
			ScopeID:       "loki:tenant:prod",
			InstanceID:    "loki-prod",
			BaseURL:       server.URL,
			ResourceLimit: 3,
		})
		if err != nil {
			t.Fatalf("iteration %d: CollectObservedMetadata() error = %v", i, err)
		}
		if !res.Stats.Truncated {
			t.Fatalf("iteration %d: Stats.Truncated = false, want true", i)
		}
		gotIDs := make([]string, 0, len(res.Rules))
		for _, r := range res.Rules {
			gotIDs = append(gotIDs, r.ProviderObjectID)
		}
		if !reflect.DeepEqual(gotIDs, wantIDs) {
			t.Fatalf("iteration %d: kept rule IDs = %v, want deterministic %v", i, gotIDs, wantIDs)
		}
	}
}

func TestCollectSeriesAndAlertsDeterministicUnderResourceLimit(t *testing.T) {
	t.Parallel()

	seriesA := []map[string]string{
		{"app": "svc-c"},
		{"app": "svc-a"},
		{"app": "svc-b"},
	}
	seriesB := []map[string]string{
		{"app": "svc-b"},
		{"app": "svc-c"},
		{"app": "svc-a"},
	}
	alertsA := []map[string]any{
		{"labels": map[string]string{"alertname": "ZAlert", "severity": "warn"}, "state": "firing"},
		{"labels": map[string]string{"alertname": "AAlert", "severity": "page"}, "state": "firing"},
		{"labels": map[string]string{"alertname": "MAlert", "severity": "page"}, "state": "pending"},
	}
	alertsB := []map[string]any{
		{"labels": map[string]string{"alertname": "MAlert", "severity": "page"}, "state": "pending"},
		{"labels": map[string]string{"alertname": "ZAlert", "severity": "warn"}, "state": "firing"},
		{"labels": map[string]string{"alertname": "AAlert", "severity": "page"}, "state": "firing"},
	}

	run := func(series []map[string]string, alerts []map[string]any) CollectionResult {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/loki/api/v1/labels":
				writeJSON(t, w, map[string]any{"status": "success", "data": []string{}})
			case "/loki/api/v1/series":
				writeJSON(t, w, map[string]any{"status": "success", "data": series})
			case "/loki/api/v1/rules":
				w.Header().Set("Content-Type", "application/yaml")
				_, _ = w.Write([]byte("{}\n"))
			case "/prometheus/api/v1/alerts":
				writeJSON(t, w, map[string]any{"status": "success", "data": map[string]any{"alerts": alerts}})
			default:
				t.Fatalf("unexpected request path %q", r.URL.Path)
			}
		}))
		defer server.Close()
		client, err := NewHTTPClient(HTTPClientConfig{
			BaseURL: server.URL,
			Client:  server.Client(),
			Now:     func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) },
		})
		if err != nil {
			t.Fatalf("NewHTTPClient() error = %v", err)
		}
		res, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
			ScopeID:       "loki:tenant:prod",
			InstanceID:    "loki-prod",
			BaseURL:       server.URL,
			ResourceLimit: 2,
		})
		if err != nil {
			t.Fatalf("CollectObservedMetadata() error = %v", err)
		}
		return res
	}

	resA := run(seriesA, alertsA)
	resB := run(seriesB, alertsB)

	if len(resA.Signals) != 2 || len(resB.Signals) != 2 {
		t.Fatalf("series counts = %d/%d, want 2/2", len(resA.Signals), len(resB.Signals))
	}
	for i := range resA.Signals {
		if resA.Signals[i].ProviderObjectID != resB.Signals[i].ProviderObjectID {
			t.Fatalf("series[%d] mismatch: %q vs %q", i, resA.Signals[i].ProviderObjectID, resB.Signals[i].ProviderObjectID)
		}
	}
	if len(resA.ActiveAlerts) != 2 || len(resB.ActiveAlerts) != 2 {
		t.Fatalf("alert counts = %d/%d, want 2/2", len(resA.ActiveAlerts), len(resB.ActiveAlerts))
	}
	if resA.ActiveAlerts[0].RuleName != "AAlert" || resA.ActiveAlerts[1].RuleName != "MAlert" {
		t.Fatalf("alert order = %+v, want [AAlert, MAlert]", resA.ActiveAlerts)
	}
	if !reflect.DeepEqual(resA.ActiveAlerts, resB.ActiveAlerts) {
		t.Fatalf("alerts differed across reordered provider payloads: %+v vs %+v", resA.ActiveAlerts, resB.ActiveAlerts)
	}
}

func TestResourceAndLabelLimitBoundsAllowBeyond500(t *testing.T) {
	t.Parallel()

	validated, err := validateTarget(TargetConfig{
		ScopeID:                "loki:tenant:prod",
		InstanceID:             "loki-prod",
		BaseURL:                "https://loki.example.test",
		ResourceLimit:          2000,
		MaxLabelValuesPerLabel: 500,
		AllowedLabels:          []string{" app ", "namespace", "app"},
		Enabled:                true,
	})
	if err != nil {
		t.Fatalf("validateTarget(resource_limit=2000) error = %v, want nil", err)
	}
	if validated.ResourceLimit != 2000 || validated.MaxLabelValuesPerLabel != 500 {
		t.Fatalf("validated limits = %d/%d, want 2000/500", validated.ResourceLimit, validated.MaxLabelValuesPerLabel)
	}
	if !reflect.DeepEqual(validated.AllowedLabels, []string{"app", "namespace"}) {
		t.Fatalf("AllowedLabels = %v, want [app namespace]", validated.AllowedLabels)
	}

	if got := normalizedResourceLimit(0); got != defaultResourceLimit {
		t.Errorf("normalizedResourceLimit(0) = %d, want %d", got, defaultResourceLimit)
	}
	if got := normalizedResourceLimit(2500); got != 2500 {
		t.Errorf("normalizedResourceLimit(2500) = %d, want 2500", got)
	}
	if got := normalizedResourceLimit(maxResourceLimit + 1); got != maxResourceLimit {
		t.Errorf("normalizedResourceLimit(over) = %d, want %d", got, maxResourceLimit)
	}
	if got := normalizedLabelValueLimit(0); got != defaultLabelValueLimit {
		t.Errorf("normalizedLabelValueLimit(0) = %d, want %d", got, defaultLabelValueLimit)
	}
	if got := normalizedLabelValueLimit(maxLabelValueLimit + 1); got != maxLabelValueLimit {
		t.Errorf("normalizedLabelValueLimit(over) = %d, want %d", got, maxLabelValueLimit)
	}

	if _, err := validateTarget(TargetConfig{
		ScopeID:       "s",
		InstanceID:    "i",
		BaseURL:       "https://loki.example.test",
		ResourceLimit: maxResourceLimit + 1,
		Enabled:       true,
	}); err == nil {
		t.Fatalf("validateTarget(over maxResourceLimit) = nil, want error for %d", maxResourceLimit+1)
	}
	if _, err := validateTarget(TargetConfig{
		ScopeID:                "s",
		InstanceID:             "i",
		BaseURL:                "https://loki.example.test",
		MaxLabelValuesPerLabel: maxLabelValueLimit + 1,
		Enabled:                true,
	}); err == nil {
		t.Fatalf("validateTarget(over maxLabelValueLimit) = nil, want error for %d", maxLabelValueLimit+1)
	}
	_ = fmt.Sprint(validated.ResourceLimit)
}
