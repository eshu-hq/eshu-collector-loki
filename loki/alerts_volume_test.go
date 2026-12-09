// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-collector-loki/grant"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

func TestCollectVolumeStructuredFieldsAndGracefulDegradation(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("structured bytes streams entries", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/loki/api/v1/labels":
				writeJSON(t, w, map[string]any{"status": "success", "data": []string{"app"}})
			case "/loki/api/v1/label/app/values":
				writeJSON(t, w, map[string]any{"status": "success", "data": []string{"checkout"}})
			case "/loki/api/v1/series":
				writeJSON(t, w, map[string]any{"status": "success", "data": []map[string]string{{"app": "checkout"}}})
			case "/loki/api/v1/index/volume":
				writeJSON(t, w, map[string]any{
					"status": "success",
					"data": map[string]any{
						"resultType": "vector",
						"result": []map[string]any{
							{"metric": map[string]string{"app": "checkout"}, "bytes": 4096, "streams": 4, "entries": 120},
							{"metric": map[string]string{"app": "checkout"}, "value": []any{float64(fixedNow.Unix()), 1024.0}},
						},
					},
				})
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
		if len(res.Signals) != 2 {
			t.Fatalf("len(Signals) = %d, want 2", len(res.Signals))
		}
		series := res.Signals[1]
		if series.VolumeBytes == nil || *series.VolumeBytes != 5120 {
			t.Fatalf("VolumeBytes = %v, want 5120", series.VolumeBytes)
		}
		if series.VolumeStreams == nil || *series.VolumeStreams != 5 {
			t.Fatalf("VolumeStreams = %v, want 5", series.VolumeStreams)
		}
		if series.VolumeEntries == nil || *series.VolumeEntries != 120 {
			t.Fatalf("VolumeEntries = %v, want 120", series.VolumeEntries)
		}
	})

	for _, tc := range []struct {
		name       string
		statusCode int
		wantReason string
	}{
		{"404 unsupported", http.StatusNotFound, WarningUnsupported},
		{"403 permission hidden", http.StatusForbidden, WarningPermissionHidden},
		{"501 not implemented", http.StatusNotImplemented, WarningUnsupported},
		{"502 no backend", http.StatusBadGateway, WarningUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/loki/api/v1/labels":
					writeJSON(t, w, map[string]any{"status": "success", "data": []string{}})
				case "/loki/api/v1/series":
					writeJSON(t, w, map[string]any{"status": "success", "data": []map[string]string{}})
				case "/loki/api/v1/index/volume":
					w.WriteHeader(tc.statusCode)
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

			client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
			if err != nil {
				t.Fatalf("NewHTTPClient() error = %v", err)
			}
			res, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
				ScopeID: "s", InstanceID: "i", BaseURL: server.URL, CollectVolume: true,
			})
			if err != nil {
				t.Fatalf("CollectObservedMetadata(%s) error = %v, want graceful degrade", tc.name, err)
			}
			if !res.Stats.Partial {
				t.Fatalf("Stats.Partial = false, want true")
			}
			if len(res.Warnings) != 1 || res.Warnings[0].Reason != tc.wantReason || res.Warnings[0].ResourceID != volumeWarningID {
				t.Fatalf("Warnings = %+v, want [%s/%s]", res.Warnings, volumeWarningID, tc.wantReason)
			}
		})
	}
}

func TestCollectActiveAlertsDegradationAndEnvelope(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusBadGateway} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/loki/api/v1/labels":
				writeJSON(t, w, map[string]any{"status": "success", "data": []string{}})
			case "/loki/api/v1/series":
				writeJSON(t, w, map[string]any{"status": "success", "data": []map[string]string{}})
			case "/loki/api/v1/rules":
				w.Header().Set("Content-Type", "application/yaml")
				_, _ = w.Write([]byte("{}\n"))
			case "/prometheus/api/v1/alerts":
				w.WriteHeader(status)
			default:
				t.Fatalf("unexpected path %q", r.URL.Path)
			}
		}))
		client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
		if err != nil {
			server.Close()
			t.Fatalf("NewHTTPClient() error = %v", err)
		}
		res, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
			ScopeID: "s", InstanceID: "i", BaseURL: server.URL,
		})
		server.Close()
		if err != nil {
			t.Fatalf("alerts status %d error = %v, want graceful degrade", status, err)
		}
		if !res.Stats.Partial || len(res.Warnings) != 1 || res.Warnings[0].ResourceClass != ResourceClassActiveAlert {
			t.Fatalf("alerts status %d: partial=%v warnings=%+v", status, res.Stats.Partial, res.Warnings)
		}
	}

	ctx := testEnvelopeContext()
	if _, err := NewActiveAlertEnvelope(EnvelopeContext{}, ActiveAlert{AlertUID: "a1"}); err == nil {
		t.Error("NewActiveAlertEnvelope(blank ctx) = nil, want error")
	}
	if _, err := NewActiveAlertEnvelope(ctx, ActiveAlert{}); err == nil {
		t.Error("NewActiveAlertEnvelope(blank uid) = nil, want error")
	}
	env, err := NewActiveAlertEnvelope(ctx, ActiveAlert{
		AlertUID:              "alert-1",
		RuleName:              "HighLogErrors",
		GroupName:             "checkout.rules",
		State:                 "firing",
		Severity:              "page",
		Labels:                map[string]string{"service": "checkout", "pod": "secret-pod"},
		Annotations:           map[string]string{"summary": "Errors high", "internal": "drop-me"},
		ActiveAt:              time.Date(2026, 6, 1, 11, 55, 0, 0, time.UTC),
		UpdatedAt:             time.Date(2026, 6, 1, 11, 59, 0, 0, time.UTC),
		SanitizedGeneratorURL: "https://u:p@loki.example.test/graph?token=abc#frag",
		Value:                 "42",
	})
	if err != nil {
		t.Fatalf("NewActiveAlertEnvelope() error = %v", err)
	}
	assertObservabilityFact(t, env, KindActiveAlert)
	assertPayload(t, env, "alert_uid", "alert-1")
	assertPayload(t, env, "rule_name", "HighLogErrors")
	assertPayload(t, env, "state", "firing")
	assertPayload(t, env, "sanitized_generator_url", "https://loki.example.test/graph")
	assertPayloadForbidden(t, env, "secret-pod", "drop-me", "token=abc", "u:p@")
}

func TestLiveStalenessAndInjectedClockInSource(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	staleTime := fixedNow.Add(-48 * time.Hour)

	sig, _ := normalizeSeriesWithAllowed(
		map[string]string{"app": "checkout", "pod": "pod-1"},
		staleTime,
		TargetConfig{StaleAfter: 24 * time.Hour},
		defaultAllowedLabelMap(),
		fixedNow,
	)
	if sig.FreshnessState != FreshnessStale || sig.Outcome != OutcomeStale {
		t.Fatalf("stale series freshness/outcome = %q/%q, want stale/stale", sig.FreshnessState, sig.Outcome)
	}
	if !sig.LastSeenAt.Equal(staleTime) {
		t.Fatalf("series LastSeenAt = %v, want %v", sig.LastSeenAt, staleTime)
	}

	if got := parseOptionalTimestamp("not-a-timestamp"); !got.IsZero() {
		t.Fatalf("parseOptionalTimestamp(invalid) = %v, want zero", got)
	}
	if got := parseOptionalTimestamp("2026-06-01T12:00:00Z"); !got.Equal(fixedNow) {
		t.Fatalf("parseOptionalTimestamp(RFC3339) = %v, want %v", got, fixedNow)
	}

	// Prove ClaimedSource.Collect honors SourceConfig.Now for grant expiry checks.
	historicalClock := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-loki-parity",
		Targets: []TargetConfig{{
			ScopeID:    "loki:tenant:prod",
			InstanceID: "loki-prod",
			BaseURL:    "https://loki.example.test",
			Enabled:    true,
		}},
		ClientFactory: func(TargetConfig) (EvidenceClient, error) {
			return &stubEvidenceClient{result: stubSnapshot()}, nil
		},
		Now: func() time.Time { return historicalClock },
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}
	if _, err := source.Collect(context.Background(), testClaim(), testGrantAt(historicalClock)); err != nil {
		t.Fatalf("Collect(grant valid at injected historical clock) error = %v, want nil", err)
	}
	expiredAtClock := testGrantAt(historicalClock.Add(-48 * time.Hour))
	expiredAtClock.ExpiresAt = historicalClock.Add(-time.Hour)
	if _, err := source.Collect(context.Background(), testClaim(), expiredAtClock); !errors.Is(err, grant.ErrDenied) {
		t.Fatalf("Collect(grant expired at injected clock) error = %v, want grant.ErrDenied", err)
	}
}

func TestAllowlistAndParserHelpersEdgeCases(t *testing.T) {
	t.Parallel()

	d1 := DefaultAllowedLabels()
	d1[0] = "mutated"
	d2 := DefaultAllowedLabels()
	if d2[0] == "mutated" {
		t.Fatal("DefaultAllowedLabels() exposed shared backing slice")
	}

	if got, ok := parseInt64Any("42.0"); !ok || got != 42 {
		t.Errorf("parseInt64Any(float string) = (%d, %v), want (42, true)", got, ok)
	}
	if got, ok := parseInt64Any(int64(7)); !ok || got != 7 {
		t.Errorf("parseInt64Any(int64) = (%d, %v), want (7, true)", got, ok)
	}
	if got, ok := parseInt64Any(int(9)); !ok || got != 9 {
		t.Errorf("parseInt64Any(int) = (%d, %v), want (9, true)", got, ok)
	}
	if _, ok := parseInt64Any("not-a-number"); ok {
		t.Error("parseInt64Any(invalid) = true, want false")
	}

	if _, ok := sanitizePlaintextLabelValue(strings.Repeat("x", maxPlaintextLabelValueLen+1)); ok {
		t.Error("sanitizePlaintextLabelValue(oversized) = true, want false")
	}
	if got := formatScalarAlertValue("Bearer secret12345"); got != "" {
		t.Errorf("formatScalarAlertValue(secret) = %q, want empty", got)
	}
	if got := anyMapToStrings(map[string]any{"n": 42, "nil": nil, "s": "ok"}); !reflect.DeepEqual(got, map[string]string{"n": "42", "s": "ok"}) {
		t.Errorf("anyMapToStrings() = %#v", got)
	}
	if got := sanitizeEnvelopeLabelValueSets([]observabilityv1.LabelValueSet{
		{Name: "pod", Values: []string{"p1"}},
		{Name: "app", Values: []string{"b", "a"}},
	}, defaultAllowedLabelMap()); !reflect.DeepEqual(got, []observabilityv1.LabelValueSet{{Name: "app", Values: []string{"a", "b"}}}) {
		t.Errorf("sanitizeEnvelopeLabelValueSets() = %#v", got)
	}
	if got := fingerprintAlert(nil, ""); got != "" {
		t.Errorf("fingerprintAlert(empty) = %q, want empty", got)
	}
}
