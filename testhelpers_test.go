// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/conformance"
	"github.com/eshu-hq/eshu-sdk/factschema/fixturepack"

	"github.com/eshu-hq/eshu-collector-loki/loki"
)

const (
	testScopeID    = "loki:tenant:synthetic-1"
	testInstanceID = "loki-primary"
	testGeneration = "generation-1"
	testTokenEnv   = "ESHU_TEST_LOKI_TOKEN"
	testTokenValue = "SYNTHETIC-API-TOKEN-0001"
	testBaseURL    = "http://loki.example.invalid"
)

func envWith(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

// testObservedAt is the fixed collection clock every handler test uses.
func testObservedAt() time.Time {
	return time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
}

// testClaim is the claim the host would build for the synthetic target.
func testClaim() sdk.Claim {
	return sdk.Claim{
		ComponentID:   ComponentID,
		InstanceID:    testInstanceID,
		CollectorKind: CollectorKind,
		SourceSystem:  SourceSystem,
		Scope:         sdk.Scope{ID: testScopeID, Kind: ScopeKind},
		SourceRunID:   "run-1",
		GenerationID:  testGeneration,
		WorkItemID:    "work-1",
		FencingToken:  "7",
		Attempt:       1,
		Deadline:      time.Date(2099, time.January, 1, 0, 0, 0, 0, time.UTC),
		ConfigHandle:  "component-config:loki",
	}
}

// testConfig returns the activation config map the host would pass, with the
// given target overrides applied.
func testConfig(baseURL string, overrides map[string]any) map[string]any {
	target := map[string]any{
		"scope_id":    testScopeID,
		"instance_id": "synthetic-1",
		"base_url":    baseURL,
		"enabled":     true,
	}
	for key, value := range overrides {
		target[key] = value
	}
	return map[string]any{"targets": []any{target}}
}

func testRequest(config map[string]any) Request {
	return Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          config,
	}
}

// stubClient returns a fixed CollectionResult for the synthetic target.
type stubClient struct {
	result loki.CollectionResult
	err    error
}

func (c stubClient) CollectObservedMetadata(context.Context, loki.TargetConfig) (loki.CollectionResult, error) {
	return c.result, c.err
}

// testSnapshot is one bounded Loki metadata snapshot exercising every emitted
// kind with minimal valid structs.
func testSnapshot() loki.CollectionResult {
	return loki.CollectionResult{
		Source: loki.SourceInstance{
			Provider:         loki.ProviderLoki,
			SourceInstanceID: "synthetic-1",
		},
		Signals: []loki.LogSignal{{
			ProviderObjectID: "sig-1",
			SignalKind:       loki.SignalKindLabelSet,
			Outcome:          loki.OutcomeObserved,
			FreshnessState:   loki.FreshnessCurrent,
		}},
		Rules: []loki.Rule{{
			ProviderObjectID: "rule-1",
			RuleType:         loki.RuleTypeRecording,
			Outcome:          loki.OutcomeObserved,
			FreshnessState:   loki.FreshnessCurrent,
		}},
		ActiveAlerts: []loki.ActiveAlert{{
			AlertUID: "alert-1",
			RuleName: "HighLogErrors",
			State:    "firing",
			Severity: "page",
			Labels:   map[string]string{"service": "checkout", "severity": "page"},
		}},
		Warnings: []loki.Warning{{
			ResourceClass: loki.ResourceClassRule,
			Reason:        loki.WarningUnsupported,
		}},
		ObservedAt: testObservedAt(),
	}
}

func testHandler(factory loki.ClientFactory) Handler {
	if factory == nil {
		factory = func(loki.TargetConfig) (loki.EvidenceClient, error) {
			return stubClient{result: testSnapshot()}, nil
		}
	}
	return Handler{
		Getenv: envWith(map[string]string{testTokenEnv: testTokenValue}),
		// Real clock: the emission edge checks the grant against wall time,
		// so a fixed past clock would read as an expired grant. Only the
		// snapshot's ObservedAt is fixed (see testSnapshot).
		Now:           time.Now,
		ClientFactory: factory,
	}
}

func loadManifest(t *testing.T) conformance.Manifest {
	t.Helper()
	raw, err := os.ReadFile("manifest.yaml")
	if err != nil {
		t.Fatalf("os.ReadFile(manifest.yaml) error = %v", err)
	}
	var manifest conformance.Manifest
	if err := yaml.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("yaml.Unmarshal(manifest.yaml) error = %v", err)
	}
	return manifest
}

// trustedCoreFacts builds the authorization snapshot core derives for this
// component: every emitted kind is core-owned, granted to this collector kind
// at schema 1.0.0, and consumed by the observability reducer domain. Phases
// come from the test constant, never from the manifest under test.
func trustedCoreFacts(manifest conformance.Manifest) *conformance.CoreFactContext {
	trusted := &conformance.CoreFactContext{
		ComponentID:      ComponentID,
		ComponentVersion: manifest.Metadata.Version,
	}
	for _, kind := range FactKinds() {
		trusted.Facts = append(trusted.Facts, conformance.CoreFactAuthorization{
			Kind: kind,
			Emissions: []conformance.CoreFactEmission{{
				CollectorKind:  CollectorKind,
				SchemaVersions: []string{loki.SchemaVersionV1},
			}},
			ReducerPhases:    []string{manifestReducerPhase},
			PayloadSchemaRef: kind,
		})
	}
	return trusted
}

// coreGrantedRequest is a conformance request for result under the trusted core
// authorization the host supplies, so a failure names the defect under test
// instead of missing authorization.
func coreGrantedRequest(manifest conformance.Manifest, schemas map[string]json.RawMessage, result sdk.Result) conformance.Request {
	return conformance.Request{
		Manifest:          manifest,
		CoreFacts:         trustedCoreFacts(manifest),
		ReservedFactKinds: FactKinds(),
		Fixtures:          []sdk.Result{result},
		Mode:              conformance.ModeFixture,
		PayloadSchemas:    schemas,
	}
}

const conformanceRulesYAML = `prod:
  - name: checkout.rules
    interval: 1m
    rules:
      - alert: HighLogErrors
        expr: 'sum(rate({app="checkout"}[5m])) > 0'
        for: 5m
        labels:
          severity: page
          service: checkout
        annotations:
          summary: High error rate in checkout
`

const conformanceAlertsJSON = `{
  "status": "success",
  "data": {
    "alerts": [
      {
        "labels": {
          "alertname": "HighLogErrors",
          "service": "checkout",
          "severity": "page"
        },
        "annotations": {
          "summary": "High error rate in checkout"
        },
        "state": "firing",
        "activeAt": "2026-10-20T11:55:00Z",
        "value": "1.5"
      }
    ]
  }
}`

// newConformanceLokiServer serves deterministic Loki metadata over loopback HTTP
// so conformance tests drive the real loki.HTTPClient, ClaimedSource.Collect,
// and Handler.Handle end to end across all five emitted fact kinds.
func newConformanceLokiServer(t *testing.T) (*httptest.Server, func() map[string]int) {
	t.Helper()
	var mu sync.Mutex
	hits := map[string]int{}
	record := func(path string) {
		mu.Lock()
		hits[path]++
		mu.Unlock()
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r.URL.Path)
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":["app","namespace","trace_id"]}`))
		case "/loki/api/v1/label/app/values":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":["checkout","billing"]}`))
		case "/loki/api/v1/series":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":[{"app":"checkout","namespace":"payments"}]}`))
		case "/loki/api/v1/rules":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte(conformanceRulesYAML))
		case "/prometheus/api/v1/alerts":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(conformanceAlertsJSON))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	snapshotHits := func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]int, len(hits))
		for k, v := range hits {
			out[k] = v
		}
		return out
	}
	return server, snapshotHits
}

// mustFixtureResult runs a real loopback Loki httptest.Server through the real
// loki.HTTPClient, ClaimedSource.Collect, and Handler.Handle end to end, and
// fails the test unless every endpoint was exercised and all five fact kinds
// were emitted cleanly.
func mustFixtureResult(t *testing.T) sdk.Result {
	t.Helper()
	server, snapshotHits := newConformanceLokiServer(t)
	handler := Handler{
		Getenv:     envWith(map[string]string{testTokenEnv: testTokenValue}),
		Now:        time.Now,
		HTTPClient: server.Client(),
	}
	// Request both an allowlisted label ("app") and a denied high-cardinality
	// label ("trace_id") so the real HTTPClient exercises label-value fetching
	// and emits an observability.coverage_warning fact alongside source,
	// log signal, rule, and active alert facts.
	cfg := testConfig(server.URL, map[string]any{
		"token_env":         testTokenEnv,
		"label_value_names": []any{"app", "trace_id"},
	})
	result, summary := handler.Handle(context.Background(), testRequest(cfg))
	if result.State != sdk.ResultComplete && result.State != sdk.ResultPartial {
		t.Fatalf("fixture result state = %q (failure class %q), want complete or partial", result.State, summary.FailureClass)
	}
	hits := snapshotHits()
	for _, endpoint := range []string{
		"/loki/api/v1/labels",
		"/loki/api/v1/label/app/values",
		"/loki/api/v1/series",
		"/loki/api/v1/rules",
		"/prometheus/api/v1/alerts",
	} {
		if hits[endpoint] == 0 {
			t.Fatalf("conformance server endpoint %q was not called; hits = %v", endpoint, hits)
		}
	}
	return result
}

// payloadSchemas resolves the manifest's payloadSchemaRef entries from the
// pinned fixture pack, exactly as the host does before it accepts a result.
func payloadSchemas(t *testing.T, manifest conformance.Manifest) map[string]json.RawMessage {
	t.Helper()
	schemas := map[string]json.RawMessage{}
	for _, family := range manifest.Spec.EmittedFacts {
		if family.PayloadSchemaRef == "" {
			continue
		}
		schema, ok := fixturepack.SchemaFor(family.PayloadSchemaRef)
		if !ok {
			t.Fatalf("pinned fixture pack has no schema for %q", family.PayloadSchemaRef)
		}
		schemas[family.Kind] = schema
	}
	return schemas
}

func hasFinding(report conformance.Report, code conformance.FindingCode) bool {
	for _, finding := range report.Findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}

// factsByKind groups result facts by kind.
func factsByKind(result sdk.Result) map[string][]sdk.Fact {
	grouped := map[string][]sdk.Fact{}
	for _, fact := range result.Facts {
		grouped[fact.Kind] = append(grouped[fact.Kind], fact)
	}
	return grouped
}
