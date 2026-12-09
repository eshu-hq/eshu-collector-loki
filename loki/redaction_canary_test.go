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

	"github.com/eshu-hq/eshu-sdk/collector"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

func TestRedactionCanaryEndToEnd(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	canaries := []string{
		"CANARY-BEARER-TOKEN-991",
		"CANARY-TENANT-ID-992",
		"CANARY-URI-PASS-993",
		"CANARY-QUERY-TOKEN-994",
		"CANARY-FRAG-995",
		"CANARY-POD-996",
		"CANARY-INSTANCE-997",
		"CANARY-TRACE-998",
		"CANARY-USER-999",
		"canary-user@secret.example.com",
		"CANARY-UNLISTED-1000",
		"CANARY-ANNO-1001",
		"CANARY-LOGQL-SECRET-1002",
		"CANARY-LOGQL-BEARER-1003",
		"CANARY-GEN-PASS-1004",
		"CANARY-GEN-KEY-1005",
		"CANARY-GEN-FRAG-1006",
		"ghp_CANARYTOKEN1234567890",
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			writeJSON(t, w, map[string]any{
				"status": "success",
				"data":   []string{"app", "namespace", "pod", "instance", "trace_id", "user_id", "custom_unlisted"},
			})
		case "/loki/api/v1/label/app/values":
			writeJSON(t, w, map[string]any{
				"status": "success",
				"data":   []string{"checkout-prod", "ghp_CANARYTOKEN1234567890"},
			})
		case "/loki/api/v1/label/namespace/values":
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{"payments"}})
		case "/loki/api/v1/series":
			writeJSON(t, w, map[string]any{
				"status": "success",
				"data": []map[string]string{{
					"app":             "checkout-prod",
					"namespace":       "payments",
					"pod":             "CANARY-POD-996",
					"instance":        "CANARY-INSTANCE-997",
					"trace_id":        "CANARY-TRACE-998",
					"user_id":         "CANARY-USER-999",
					"email":           "canary-user@secret.example.com",
					"custom_unlisted": "CANARY-UNLISTED-1000",
				}},
			})
		case "/loki/api/v1/rules":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte(`prod:
- name: checkout.rules
  rules:
  - alert: HighLogErrors
    expr: sum(rate({app="checkout-prod", namespace="payments", pod="CANARY-POD-996"} |= "secret=CANARY-LOGQL-SECRET-1002" != "Bearer CANARY-LOGQL-BEARER-1003" [5m])) > 0
    for: 5m
    labels:
      severity: page
      service: checkout
      pod: CANARY-POD-996
      custom_unlisted: CANARY-UNLISTED-1000
    annotations:
      summary: Checkout alert for canary-user@secret.example.com
      runbook_url: https://u:CANARY-URI-PASS-993@runbooks.example.test/checkout?token=CANARY-QUERY-TOKEN-994&ok=1#CANARY-FRAG-995
      internal_secret: CANARY-ANNO-1001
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
							"pod":       "CANARY-POD-996",
						},
						"annotations": map[string]string{
							"summary":         "Checkout firing",
							"internal_secret": "CANARY-ANNO-1001",
						},
						"state":        "firing",
						"activeAt":     "2026-06-01T11:50:00Z",
						"generatorURL": "https://u:CANARY-GEN-PASS-1004@loki.example.test/graph?api_key=CANARY-GEN-KEY-1005#CANARY-GEN-FRAG-1006",
					}},
				},
			})
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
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
			ScopeID:    "loki:tenant:prod",
			InstanceID: "loki-prod",
			// Hostile BaseURL with userinfo, sensitive query param, and fragment
			// passed via TargetConfig into SourceRef.URI.
			BaseURL:       "https://canaryuser:CANARY-URI-PASS-993@loki.example.test/api?token=CANARY-QUERY-TOKEN-994&ok=1#CANARY-FRAG-995",
			Token:         "CANARY-BEARER-TOKEN-991",
			TenantID:      "CANARY-TENANT-ID-992",
			AllowedLabels: []string{"app", "namespace", "pod", "trace_id", "user_password"},
			Enabled:       true,
		}},
		ClientFactory: func(TargetConfig) (EvidenceClient, error) { return httpClient, nil },
		Now:           func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}

	result, err := source.Collect(context.Background(), testClaim(), testGrantAt(fixedNow))
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if _, err := collector.NewValidator(grantContract()).ValidateResult(result); err != nil {
		t.Fatalf("ValidateResult() error = %v", err)
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal(result) error = %v", err)
	}
	body := string(encoded)
	for _, canary := range canaries {
		if strings.Contains(body, canary) {
			t.Fatalf("redaction canary %q leaked into emitted result:\n%s", canary, body)
		}
	}

	// Positive controls: allowlisted structural values and sanitized URIs survive.
	for _, want := range []string{
		"checkout-prod",
		"payments",
		"https://loki.example.test/api?ok=1",
		"https://runbooks.example.test/checkout?ok=1",
		"https://loki.example.test/graph",
		"HighLogErrors",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("positive control %q missing from result:\n%s", want, body)
		}
	}
}

func TestMetadataOnlyEndpointGuardRejectsRawLogQueries(t *testing.T) {
	t.Parallel()

	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}

	forbidden := []string{
		"/loki/api/v1/query",
		"/loki/api/v1/query_range",
		"/loki/api/v1/tail",
		"/loki/api/v1/push",
		"/unknown/endpoint",
	}
	for _, endpoint := range forbidden {
		var out map[string]any
		res := CollectionResult{}
		ok, err := client.doJSON(context.Background(), TargetConfig{}, endpoint, nil, &out, &res, ResourceClassLogSignal)
		if err == nil || ok {
			t.Errorf("doJSON(%q) = (%v, %v), want fail-closed metadata-only rejection", endpoint, ok, err)
		}
	}
	if hits != 0 {
		t.Fatalf("forbidden endpoints made %d HTTP requests, want 0", hits)
	}
}

func TestSanitizeURIAndLogQLAndText(t *testing.T) {
	t.Parallel()

	if got := sanitizeURI("https://admin:s3cr3t@loki.example.test:3100/loki?token=abc&api_key=xyz&tenant_id=t1&ok=yes#section"); got != "https://loki.example.test:3100/loki?ok=yes" {
		t.Errorf("sanitizeURI() = %q, want credentials/sensitive query/fragment stripped", got)
	}
	if got := sanitizeURI("   "); got != "" {
		t.Errorf("sanitizeURI(blank) = %q, want empty", got)
	}
	if got := sanitizeURI("://bad url\x7f"); got != "" {
		t.Errorf("sanitizeURI(unparseable) = %q, want empty", got)
	}
	if got := sanitizeURI("https://loki.example.test/api?note=Bearer+TOPSECRET123&ok=1"); got != "https://loki.example.test/api?ok=1" {
		t.Errorf("sanitizeURI(secret param value) = %q", got)
	}

	expr, refs, redacted := sanitizeLogQL(
		"sum(rate({app=~`checkout|billing`, job=~\".+\", namespace!=\"kube-system\", pod=`pod-123`} |= \"AKIA1234567890ABCDEF\" [5m]))",
		defaultAllowedLabelMap(),
	)
	if !redacted {
		t.Error("sanitizeLogQL() redacted = false, want true")
	}
	if strings.Contains(expr, "pod-123") || strings.Contains(expr, "AKIA1234567890ABCDEF") {
		t.Errorf("sanitizeLogQL() leaked secret or pod: %q", expr)
	}
	wantRefs := []observabilityv1.LabelValueSet{
		{Name: "app", Values: []string{"billing", "checkout"}},
		{Name: "job"},
	}
	if !reflect.DeepEqual(refs, wantRefs) {
		t.Errorf("referenced_labels = %#v, want %#v", refs, wantRefs)
	}

	if gotExpr, gotRefs, gotRedacted := sanitizeLogQL("   ", defaultAllowedLabelMap()); gotExpr != "" || gotRefs != nil || gotRedacted {
		t.Errorf("sanitizeLogQL(blank) = (%q, %v, %v), want empty", gotExpr, gotRefs, gotRedacted)
	}

	truncated, wasTrunc := sanitizeText(strings.Repeat("a", 50), 10)
	if !wasTrunc || len(truncated) != 10 {
		t.Errorf("sanitizeText(long) = (%q, %v), want len 10 redacted", truncated, wasTrunc)
	}
	if !containsSecretPattern("https://user:pass@example.test/x") {
		t.Error("containsSecretPattern(url with userinfo) = false, want true")
	}
	if isSensitiveQueryKey(" ") {
		t.Error("isSensitiveQueryKey(blank) = true, want false")
	}
}
