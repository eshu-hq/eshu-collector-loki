// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
)

// spyRecorder keeps every signal the source records so tests can prove the
// MetricsRecorder seam carries the call sites instead of dropping them.
type spyRecorder struct {
	fetches      int
	rateLimited  int
	emitted      map[string]int64
	redactions   int
	retries      int
	stale        int
	highCardDrop int
}

func (s *spyRecorder) RecordFetch(context.Context, string, string, time.Duration) { s.fetches++ }
func (s *spyRecorder) RecordRateLimited(context.Context, string, int)             { s.rateLimited++ }

func (s *spyRecorder) RecordFactsEmitted(_ context.Context, _ string, counts map[string]int64) {
	if s.emitted == nil {
		s.emitted = map[string]int64{}
	}
	for kind, n := range counts {
		s.emitted[kind] += n
	}
}
func (s *spyRecorder) RecordRedactions(context.Context, string, int)              { s.redactions++ }
func (s *spyRecorder) RecordRetries(context.Context, string, int)                 { s.retries++ }
func (s *spyRecorder) RecordStale(context.Context, string, int)                   { s.stale++ }
func (s *spyRecorder) RecordHighCardinalityRejected(context.Context, string, int) { s.highCardDrop++ }

// TestDiscardMetricsAcceptsEverySignal proves the no-op recorder honors the
// whole MetricsRecorder contract without panicking, so a host that wires no
// instruments still runs every record call site.
func TestDiscardMetricsAcceptsEverySignal(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	recorder := DiscardMetrics()
	if recorder == nil {
		t.Fatal("DiscardMetrics() = nil, want a usable recorder")
	}
	recorder.RecordFetch(ctx, ProviderLoki, "2xx", time.Millisecond)
	recorder.RecordRateLimited(ctx, ProviderLoki, 1)
	recorder.RecordFactsEmitted(ctx, ProviderLoki, map[string]int64{KindSourceInstance: 1})
	recorder.RecordRedactions(ctx, ProviderLoki, 1)
	recorder.RecordRetries(ctx, ProviderLoki, 1)
	recorder.RecordStale(ctx, ProviderLoki, 1)
	recorder.RecordHighCardinalityRejected(ctx, ProviderLoki, 1)
}

// TestMetricsFallsBackToDiscard proves a source without a wired recorder
// still records safely: metrics() on a recorder-less (or nil) source
// returns the discard recorder instead of nil.
func TestMetricsFallsBackToDiscard(t *testing.T) {
	t.Parallel()

	source := testSource(t, &stubEvidenceClient{result: stubSnapshot()})
	if source.metrics() == nil {
		t.Fatal("metrics() on a recorder-less source = nil, want the discard recorder")
	}
	var nilSource *ClaimedSource
	if nilSource.metrics() == nil {
		t.Fatal("metrics() on a nil source = nil, want the discard recorder")
	}
}

// TestClaimedSourceRecordsSignalsOnSpy proves each record call site reaches
// the wired recorder with the provider namespace, and that non-positive
// counts stay silent instead of emitting zero-count signals.
func TestClaimedSourceRecordsSignalsOnSpy(t *testing.T) {
	t.Parallel()

	spy := &spyRecorder{}
	source := testSource(t, &stubEvidenceClient{result: stubSnapshot()})
	source.recorder = spy
	target := TargetConfig{ScopeID: "loki:tenant:prod"}

	ctx := context.Background()
	source.recordFetch(ctx, target, "2xx", time.Now().Add(-time.Millisecond))
	rateLimited := transport.NewProviderFailure("loki", transport.FailureRateLimited, false, errors.New("slow down"))
	source.recordRateLimit(ctx, target, rateLimited)
	other := transport.NewProviderFailure("loki", transport.FailureRetryable, false, errors.New("boom"))
	source.recordRateLimit(ctx, target, other)
	source.recordRateLimits(ctx, target, 0)
	source.recordFacts(ctx, target, []emittedFact{{Kind: KindSourceInstance}, {Kind: KindSourceInstance}})
	source.recordFacts(ctx, target, nil)
	source.recordRedactions(ctx, target, 2)
	source.recordRedactions(ctx, target, 0)
	source.recordRetries(ctx, target, 1)
	source.recordRetries(ctx, target, -1)
	source.recordStale(ctx, target, 1)
	source.recordStale(ctx, target, 0)
	source.recordHighCardinality(ctx, target, 1)
	source.recordHighCardinality(ctx, target, 0)

	if spy.fetches != 1 {
		t.Errorf("fetches = %d, want 1", spy.fetches)
	}
	if spy.rateLimited != 1 {
		t.Errorf("rate-limited signals = %d, want 1 (non-rate-limited failures stay silent)", spy.rateLimited)
	}
	if got := spy.emitted[KindSourceInstance]; got != 2 {
		t.Errorf("emitted[%s] = %d, want 2", KindSourceInstance, got)
	}
	for name, got := range map[string]int{"redactions": spy.redactions, "retries": spy.retries, "stale": spy.stale, "high-cardinality": spy.highCardDrop} {
		if got != 1 {
			t.Errorf("%s signals = %d, want 1 (non-positive counts stay silent)", name, got)
		}
	}
}

// TestDefaultClientFactoryBuildsAnHTTPClient proves the nil-factory path in
// NewClaimedSource resolves to a working HTTP evidence client and threads the
// injected Now clock into that default client.
func TestDefaultClientFactoryBuildsAnHTTPClient(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	wantEnd := fmt.Sprintf("%d", fixedNow.UnixNano())
	var labelsEnd string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			labelsEnd = r.URL.Query().Get("end")
			writeJSON(t, w, map[string]any{"status": "success", "data": []string{}})
		case "/loki/api/v1/series":
			writeJSON(t, w, map[string]any{"status": "success", "data": []map[string]string{}})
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

	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-loki-parity",
		Targets: []TargetConfig{{
			ScopeID:    "loki:tenant:prod",
			InstanceID: "loki-prod",
			BaseURL:    server.URL,
			Enabled:    true,
		}},
		Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewClaimedSource(ClientFactory: nil) error = %v, want nil", err)
	}
	res, err := source.Collect(context.Background(), testClaim(), testGrantAt(fixedNow))
	if err != nil {
		t.Fatalf("Collect() error = %v, want nil", err)
	}
	if !res.Generation.ObservedAt.Equal(fixedNow) {
		t.Fatalf("Generation.ObservedAt = %v, want injected clock %v", res.Generation.ObservedAt, fixedNow)
	}
	if labelsEnd != wantEnd {
		t.Fatalf("/labels end query = %q, want injected Now %q", labelsEnd, wantEnd)
	}
}

// TestNormalizeRuleNamesRecordingRules proves a record rule keeps its name
// with the recording type, the last unnamed branch of ruleNameAndType.
func TestNormalizeRuleNamesRecordingRules(t *testing.T) {
	t.Parallel()

	name, ruleType := ruleNameAndType(ruleResource{Record: "loki:ops:rate5m"})
	if name != "loki:ops:rate5m" || ruleType != RuleTypeRecording {
		t.Errorf("ruleNameAndType(record) = %q/%q, want loki:ops:rate5m/%s", name, ruleType, RuleTypeRecording)
	}
	if name, ruleType := ruleNameAndType(ruleResource{}); name != "" || ruleType != "" {
		t.Errorf("ruleNameAndType(empty) = %q/%q, want empty", name, ruleType)
	}
}

// TestRuleIdentityFallsBackToQueryFingerprint proves an unnamed rule still
// gets a stable identity from its query, and a fully empty rule gets none.
func TestRuleIdentityFallsBackToQueryFingerprint(t *testing.T) {
	t.Parallel()

	first := ruleIdentity("", "", "", "sum(rate({app=\"api\"}[5m]))")
	second := ruleIdentity("", "", "", "sum(rate({app=\"api\"}[5m]))")
	if first == "" || first != second {
		t.Errorf("ruleIdentity(query) = %q/%q, want a stable non-empty fingerprint", first, second)
	}
	if got := ruleIdentity("", "", "", "  "); got != "" {
		t.Errorf("ruleIdentity(blank) = %q, want empty", got)
	}
	if got := ruleIdentity("", "checkout.rules", "HighLogErrors", ""); got != "checkout.rules:HighLogErrors" {
		t.Errorf("ruleIdentity(group:name) = %q, want checkout.rules:HighLogErrors", got)
	}
}
