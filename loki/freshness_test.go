// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
)

func assertSHA256FreshnessHint(t *testing.T, hint string) {
	t.Helper()

	if hint == "loki_observed_metadata" {
		t.Fatalf("FreshnessHint = %q, must not be constant loki_observed_metadata", hint)
	}
	hexPart, ok := strings.CutPrefix(hint, "sha256:")
	if !ok {
		t.Fatalf("FreshnessHint = %q, want sha256:<hex> prefix", hint)
	}
	if len(hexPart) != 64 {
		t.Fatalf("FreshnessHint hex length = %d (%q), want 64", len(hexPart), hint)
	}
	if _, err := hex.DecodeString(hexPart); err != nil {
		t.Fatalf("FreshnessHint = %q has invalid hex digest: %v", hint, err)
	}
}

func multiItemSnapshot(observedAt time.Time) CollectionResult {
	return CollectionResult{
		Source: SourceInstance{
			Provider:          ProviderLoki,
			SourceInstanceID:  "loki-prod",
			TenantPresent:     true,
			TenantFingerprint: fingerprint("tenant-a"),
			TenantRedacted:    true,
		},
		Signals: []LogSignal{
			{
				ProviderObjectID: "signal-alpha",
				SignalKind:       SignalKindLabelSet,
				LabelKeys:        []string{"namespace", "app"},
				LabelValueCounts: map[string]int{"app": 2, "namespace": 1},
				LabelValueHashes: map[string][]string{"app": {"sha256:bbb", "sha256:aaa"}},
				Outcome:          OutcomeObserved,
				FreshnessState:   FreshnessCurrent,
			},
			{
				ProviderObjectID:  "signal-beta",
				SignalKind:        SignalKindSeries,
				LabelKeys:         []string{"service", "env"},
				SeriesFingerprint: "sha256:series-beta",
				Outcome:           OutcomeObserved,
				FreshnessState:    FreshnessCurrent,
			},
		},
		Rules: []Rule{
			{
				ProviderObjectID: "prod/checkout.rules:HighLogErrors",
				Namespace:        "prod",
				GroupName:        "checkout.rules",
				RuleName:         "HighLogErrors",
				RuleType:         RuleTypeAlerting,
				QueryRedacted:    true,
				LabelKeys:        []string{"severity", "team"},
				AnnotationKeys:   []string{"summary", "runbook"},
			},
			{
				ProviderObjectID: "prod/billing.rules:LogVolume",
				Namespace:        "prod",
				GroupName:        "billing.rules",
				RuleName:         "LogVolume",
				RuleType:         RuleTypeRecording,
				QueryRedacted:    true,
				LabelKeys:        []string{"team"},
			},
		},
		Warnings: []Warning{
			{
				ResourceClass: ResourceClassLogSignal,
				ResourceID:    "label:trace_id",
				Reason:        WarningHighCardinality,
			},
			{
				ResourceClass: ResourceClassRule,
				ResourceID:    "ns:staging",
				Reason:        WarningPermissionHidden,
			},
		},
		ObservedAt: observedAt,
		Stats: CollectionStats{
			PagesFetched:            4,
			Redactions:              3,
			HighCardinalityRejected: 1,
		},
	}
}

func TestCollectFreshnessHintIsContentDigestAndStableAcrossRuns(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(6 * time.Hour)

	claim1 := testClaim()
	claim1.GenerationID = "loki:generation-101"
	claim1.SourceRunID = "run-101"
	claim1.WorkItemID = "work-101"
	claim1.FencingToken = "101"

	claim2 := testClaim()
	claim2.GenerationID = "loki:generation-102"
	claim2.SourceRunID = "run-102"
	claim2.WorkItemID = "work-102"
	claim2.FencingToken = "102"

	firstSource := testSource(t, &stubEvidenceClient{result: multiItemSnapshot(t1)})
	secondSource := testSource(t, &stubEvidenceClient{result: multiItemSnapshot(t2)})

	first, err := firstSource.Collect(context.Background(), claim1, testGrant())
	if err != nil {
		t.Fatalf("first Collect() error = %v", err)
	}
	second, err := secondSource.Collect(context.Background(), claim2, testGrant())
	if err != nil {
		t.Fatalf("second Collect() error = %v", err)
	}

	assertSHA256FreshnessHint(t, first.Generation.FreshnessHint)
	assertSHA256FreshnessHint(t, second.Generation.FreshnessHint)

	if first.Generation.FreshnessHint != second.Generation.FreshnessHint {
		t.Fatalf(
			"FreshnessHint drifted across identical runs with different timestamps/generations: first=%q second=%q",
			first.Generation.FreshnessHint,
			second.Generation.FreshnessHint,
		)
	}

	// Ensure digest computation did not strip observed_at or generation_id from emitted payloads.
	for _, fact := range first.Facts {
		if fact.Payload["observed_at"] == nil || fact.Payload["observed_at"] == "" {
			t.Errorf("fact %q missing observed_at in emitted payload", fact.Kind)
		}
		if fact.Payload["generation_id"] != claim1.GenerationID {
			t.Errorf("fact %q generation_id = %v, want %q", fact.Kind, fact.Payload["generation_id"], claim1.GenerationID)
		}
	}

	// Also verify when CollectionResult.ObservedAt is zero and SourceConfig.Now differs across runs.
	zeroResult := multiItemSnapshot(time.Time{})
	nowSource1, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-loki-parity",
		Targets: []TargetConfig{{
			ScopeID:       "loki:tenant:prod",
			InstanceID:    "loki-prod",
			BaseURL:       "https://loki.example.test",
			ResourceLimit: 50,
			Enabled:       true,
		}},
		ClientFactory: func(TargetConfig) (EvidenceClient, error) {
			return &stubEvidenceClient{result: zeroResult}, nil
		},
		Now: func() time.Time { return t1.Add(24 * time.Hour) },
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}
	third, err := nowSource1.Collect(context.Background(), claim2, testGrantAt(t1.Add(24*time.Hour)))
	if err != nil {
		t.Fatalf("third Collect() error = %v", err)
	}
	if third.Generation.FreshnessHint != first.Generation.FreshnessHint {
		t.Fatalf(
			"FreshnessHint drifted when using SourceConfig.Now clock: got=%q want=%q",
			third.Generation.FreshnessHint,
			first.Generation.FreshnessHint,
		)
	}
}

func TestCollectFreshnessHintIsOrderIndependent(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	forward := multiItemSnapshot(t1)

	reordered := multiItemSnapshot(t1.Add(time.Hour))
	reordered.Signals = []LogSignal{
		{
			ProviderObjectID:  "signal-beta",
			SignalKind:        SignalKindSeries,
			LabelKeys:         []string{"env", "service"},
			SeriesFingerprint: "sha256:series-beta",
			Outcome:           OutcomeObserved,
			FreshnessState:    FreshnessCurrent,
		},
		{
			ProviderObjectID: "signal-alpha",
			SignalKind:       SignalKindLabelSet,
			LabelKeys:        []string{"app", "namespace"},
			LabelValueCounts: map[string]int{"namespace": 1, "app": 2},
			LabelValueHashes: map[string][]string{"app": {"sha256:aaa", "sha256:bbb"}},
			Outcome:          OutcomeObserved,
			FreshnessState:   FreshnessCurrent,
		},
	}
	reordered.Rules = []Rule{forward.Rules[1], forward.Rules[0]}
	reordered.Rules[1].LabelKeys = []string{"team", "severity"}
	reordered.Rules[1].AnnotationKeys = []string{"runbook", "summary"}
	reordered.Warnings = []Warning{forward.Warnings[1], forward.Warnings[0]}

	claim1 := testClaim()
	claim1.GenerationID = "loki:generation-order-1"
	claim2 := testClaim()
	claim2.GenerationID = "loki:generation-order-2"

	first, err := testSource(t, &stubEvidenceClient{result: forward}).Collect(context.Background(), claim1, testGrant())
	if err != nil {
		t.Fatalf("forward Collect() error = %v", err)
	}
	second, err := testSource(t, &stubEvidenceClient{result: reordered}).Collect(context.Background(), claim2, testGrant())
	if err != nil {
		t.Fatalf("reordered Collect() error = %v", err)
	}

	assertSHA256FreshnessHint(t, first.Generation.FreshnessHint)
	if first.Generation.FreshnessHint != second.Generation.FreshnessHint {
		t.Fatalf(
			"FreshnessHint depended on observation order: forward=%q reordered=%q",
			first.Generation.FreshnessHint,
			second.Generation.FreshnessHint,
		)
	}
}

func TestCollectFreshnessHintChangesWhenObservedMetadataChanges(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	baseRes, err := testSource(t, &stubEvidenceClient{result: multiItemSnapshot(t1)}).Collect(context.Background(), testClaim(), testGrant())
	if err != nil {
		t.Fatalf("baseline Collect() error = %v", err)
	}
	baseHint := baseRes.Generation.FreshnessHint
	assertSHA256FreshnessHint(t, baseHint)

	mutations := []struct {
		name   string
		mutate func(*CollectionResult)
	}{
		{
			name: "added log signal",
			mutate: func(r *CollectionResult) {
				r.Signals = append(r.Signals, LogSignal{
					ProviderObjectID: "signal-gamma",
					SignalKind:       SignalKindSeries,
					LabelKeys:        []string{"job"},
				})
			},
		},
		{
			name: "changed signal label keys",
			mutate: func(r *CollectionResult) {
				r.Signals[0].LabelKeys = append(r.Signals[0].LabelKeys, "cluster")
			},
		},
		{
			name: "changed signal label value hash",
			mutate: func(r *CollectionResult) {
				r.Signals[0].LabelValueHashes["app"] = []string{"sha256:aaa", "sha256:ccc"}
			},
		},
		{
			name: "changed signal label value count",
			mutate: func(r *CollectionResult) {
				r.Signals[0].LabelValueCounts["app"] = 3
			},
		},
		{
			name: "added rule",
			mutate: func(r *CollectionResult) {
				r.Rules = append(r.Rules, Rule{
					ProviderObjectID: "prod/payments.rules:Errors",
					Namespace:        "prod",
					GroupName:        "payments.rules",
					RuleName:         "Errors",
					RuleType:         RuleTypeAlerting,
				})
			},
		},
		{
			name: "changed rule annotation keys",
			mutate: func(r *CollectionResult) {
				r.Rules[0].AnnotationKeys = []string{"summary"}
			},
		},
		{
			name: "added coverage warning",
			mutate: func(r *CollectionResult) {
				r.Warnings = append(r.Warnings, Warning{
					ResourceClass: ResourceClassRule,
					Reason:        WarningTruncated,
				})
			},
		},
		{
			name: "partial coverage toggled",
			mutate: func(r *CollectionResult) {
				r.Stats.Partial = true
			},
		},
		{
			name: "truncated coverage toggled",
			mutate: func(r *CollectionResult) {
				r.Stats.Truncated = true
			},
		},
		{
			name: "tenant fingerprint changed",
			mutate: func(r *CollectionResult) {
				r.Source.TenantFingerprint = fingerprint("tenant-b")
			},
		},
	}

	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mutated := multiItemSnapshot(t1)
			tc.mutate(&mutated)
			got, err := testSource(t, &stubEvidenceClient{result: mutated}).Collect(context.Background(), testClaim(), testGrant())
			if err != nil {
				t.Fatalf("Collect(%s) error = %v", tc.name, err)
			}
			assertSHA256FreshnessHint(t, got.Generation.FreshnessHint)
			if got.Generation.FreshnessHint == baseHint {
				t.Fatalf("FreshnessHint did not change after %s: still %q", tc.name, baseHint)
			}
		})
	}
}

type httpDoFunc func(*http.Request) (*http.Response, error)

func (f httpDoFunc) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCollectFreshnessHintOrderIndependentOverHTTP(t *testing.T) {
	t.Parallel()

	responses := func(seriesBody, rulesBody string) HTTPDoer {
		return httpDoFunc(func(req *http.Request) (*http.Response, error) {
			var body string
			switch req.URL.Path {
			case labelsEndpoint:
				body = `{"status":"success","data":["namespace","app"]}`
			case seriesEndpoint:
				body = seriesBody
			case rulesEndpoint:
				body = rulesBody
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		})
	}

	seriesA := `{"status":"success","data":[{"app":"checkout","env":"prod"},{"app":"billing","env":"prod"}]}`
	seriesB := `{"status":"success","data":[{"env":"prod","app":"billing"},{"env":"prod","app":"checkout"}]}`
	rulesA := "prod:\n- name: g1\n  rules:\n  - alert: A\n    expr: rate({app=\"checkout\"}[5m]) > 0\n  - record: B\n    expr: count_over_time({app=\"billing\"}[5m])\n"
	rulesB := "prod:\n- name: g1\n  rules:\n  - record: B\n    expr: count_over_time({app=\"billing\"}[5m])\n  - alert: A\n    expr: rate({app=\"checkout\"}[5m]) > 0\n"

	newSource := func(doer HTTPDoer) *ClaimedSource {
		src, err := NewClaimedSource(SourceConfig{
			CollectorInstanceID: "collector-loki-parity",
			Targets: []TargetConfig{{
				ScopeID:       "loki:tenant:prod",
				InstanceID:    "loki-prod",
				BaseURL:       "https://loki.example.test",
				ResourceLimit: 50,
				Enabled:       true,
			}},
			ClientFactory: func(target TargetConfig) (EvidenceClient, error) {
				return NewHTTPClient(HTTPClientConfig{BaseURL: target.BaseURL, Client: doer})
			},
		})
		if err != nil {
			t.Fatalf("NewClaimedSource() error = %v", err)
		}
		return src
	}

	claim1 := testClaim()
	claim1.GenerationID = "loki:http-gen-1"
	claim2 := testClaim()
	claim2.GenerationID = "loki:http-gen-2"

	resA, err := newSource(responses(seriesA, rulesA)).Collect(context.Background(), claim1, testGrant())
	if err != nil {
		t.Fatalf("Collect(A) error = %v", err)
	}
	resB, err := newSource(responses(seriesB, rulesB)).Collect(context.Background(), claim2, testGrant())
	if err != nil {
		t.Fatalf("Collect(B) error = %v", err)
	}

	assertSHA256FreshnessHint(t, resA.Generation.FreshnessHint)
	if resA.Generation.FreshnessHint != resB.Generation.FreshnessHint {
		t.Fatalf("HTTP FreshnessHint differed across reordered responses: A=%q B=%q", resA.Generation.FreshnessHint, resB.Generation.FreshnessHint)
	}
}

func TestContentFreshnessHintEdgeCases(t *testing.T) {
	t.Parallel()

	nilDigest, err := contentFreshnessHint(nil)
	if err != nil {
		t.Fatalf("contentFreshnessHint(nil) error = %v", err)
	}
	emptyDigest, err := contentFreshnessHint([]collector.Fact{})
	if err != nil {
		t.Fatalf("contentFreshnessHint(empty) error = %v", err)
	}
	assertSHA256FreshnessHint(t, nilDigest)
	if nilDigest != emptyDigest {
		t.Fatalf("nil vs empty digest mismatch: nil=%q empty=%q", nilDigest, emptyDigest)
	}

	factA := collector.Fact{
		Kind:          KindObservedLogSignal,
		SchemaVersion: SchemaVersionV1,
		StableKey:     "custom-unprefixed-key",
		SourceRef:     collector.SourceRef{GenerationID: "gen-1", RecordID: "rec-1"},
		Payload:       map[string]any{"observed_at": "2026-10-01T00:00:00Z", "generation_id": "gen-1"},
		Redactions: []collector.Redaction{
			{Field: "query", Reason: "policy"},
			{Field: "auth", Reason: "secret"},
			{Field: "auth", Reason: "header"},
		},
	}
	factB := collector.Fact{
		Kind:          KindObservedLogSignal,
		SchemaVersion: SchemaVersionV1,
		StableKey:     "custom-unprefixed-key",
		SourceRef:     collector.SourceRef{RecordID: "rec-1"},
		Payload:       nil,
		Redactions: []collector.Redaction{
			{Field: "auth", Reason: "header"},
			{Field: "query", Reason: "policy"},
			{Field: "auth", Reason: "secret"},
		},
	}

	digestA, err := contentFreshnessHint([]collector.Fact{factA})
	if err != nil {
		t.Fatalf("contentFreshnessHint(factA) error = %v", err)
	}
	digestB, err := contentFreshnessHint([]collector.Fact{factB})
	if err != nil {
		t.Fatalf("contentFreshnessHint(factB) error = %v", err)
	}
	if digestA != digestB {
		t.Fatalf("equivalent facts produced different digests: A=%q B=%q", digestA, digestB)
	}

	_, err = contentFreshnessHint([]collector.Fact{{
		Kind:    KindObservedLogSignal,
		Payload: map[string]any{"bad": make(chan int)},
	}})
	if err == nil {
		t.Fatal("contentFreshnessHint(unmarshalable) error = nil, want error")
	}
}
