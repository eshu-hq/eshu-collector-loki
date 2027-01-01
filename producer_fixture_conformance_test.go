// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/conformance"
)

const (
	producerFixturePath    = "testdata/contract-fixture.json"
	producerFixturePinPath = "testdata/contract-fixture.pin.json"
	producerPlaceholderURL = "https://loki.example.test"
)

type rewriteHostTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	cloned.URL.Scheme = rt.target.Scheme
	cloned.URL.Host = rt.target.Host
	cloned.Host = rt.target.Host
	return rt.base.RoundTrip(cloned)
}

// TestProducerFixtureConformance proves deterministic, share-safe producer
// fixture emission across all five declared Loki fact kinds through the real
// loki.HTTPClient, ClaimedSource.Collect, and Handler.Handle pipeline, and
// verifies the committed fixture and SHA-256 pin against drift.
func TestProducerFixtureConformance(t *testing.T) {
	t.Parallel()

	manifest := loadManifest(t)
	contract := Contract()
	schemas := payloadSchemas(t, manifest)

	server, snapshotHits := newConformanceLokiServer(t)
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	httpClient := &http.Client{
		Transport: rewriteHostTransport{
			target: serverURL,
			base:   server.Client().Transport,
		},
	}

	handler := Handler{
		Getenv:     envWith(map[string]string{testTokenEnv: testTokenValue}),
		Now:        testObservedAt,
		HTTPClient: httpClient,
	}
	cfg := testConfig(producerPlaceholderURL, map[string]any{
		"token_env":         testTokenEnv,
		"label_value_names": []any{"app", "trace_id"},
	})

	collect := func() (sdk.Result, error) {
		result, summary := handler.Handle(context.Background(), testRequest(cfg))
		if result.State != sdk.ResultComplete && result.State != sdk.ResultPartial {
			return sdk.Result{}, fmt.Errorf(
				"Handle() state = %q (failure class %q), want complete or partial",
				result.State,
				summary.FailureClass,
			)
		}
		for i := range result.Statuses {
			if result.Statuses[i].SourceLatencyMS < 0 {
				return sdk.Result{}, fmt.Errorf("statuses[%d].SourceLatencyMS = %d, want >= 0", i, result.Statuses[i].SourceLatencyMS)
			}
			result.Statuses[i].SourceLatencyMS = 0
		}
		return result, nil
	}

	opts := conformance.VerifyProducerFixtureOptions{
		ProducerFixtureOptions: conformance.ProducerFixtureOptions{
			PayloadSchemas:          schemas,
			Contract:                &contract,
			Manifest:                &manifest,
			CoreFacts:               trustedCoreFacts(manifest),
			ReservedFactKinds:       FactKinds(),
			HostRewrites:            map[string]string{server.URL: producerPlaceholderURL},
			EnforcePlaceholderHosts: true,
		},
		Collect: collect,
	}

	update := os.Getenv("ESHU_UPDATE_PRODUCER_FIXTURE") == "1"
	var committedPin conformance.ProducerFixturePin
	if !update {
		committedJSON, err := os.ReadFile(producerFixturePath)
		if err != nil {
			t.Fatalf("read %s: %v (run ESHU_UPDATE_PRODUCER_FIXTURE=1 go test -run TestProducerFixtureConformance ./... to generate)", producerFixturePath, err)
		}
		pinRaw, err := os.ReadFile(producerFixturePinPath)
		if err != nil {
			t.Fatalf("read %s: %v (run ESHU_UPDATE_PRODUCER_FIXTURE=1 go test -run TestProducerFixtureConformance ./... to generate)", producerFixturePinPath, err)
		}
		if err := json.Unmarshal(pinRaw, &committedPin); err != nil {
			t.Fatalf("unmarshal %s: %v", producerFixturePinPath, err)
		}
		opts.CommittedJSON = committedJSON
		opts.CommittedSHA256 = committedPin.SHA256
	}

	artifact, err := conformance.VerifyProducerFixture(opts)
	if err != nil {
		t.Fatalf("VerifyProducerFixture() error = %v", err)
	}

	hits := snapshotHits()
	for _, endpoint := range []string{
		"/loki/api/v1/labels",
		"/loki/api/v1/label/app/values",
		"/loki/api/v1/series",
		"/loki/api/v1/rules",
		"/prometheus/api/v1/alerts",
	} {
		if hits[endpoint] < 2 {
			t.Fatalf("conformance endpoint %q hit count = %d, want >= 2 across two-run determinism check", endpoint, hits[endpoint])
		}
	}

	wantKinds := make([]string, 0, len(manifest.Spec.EmittedFacts))
	for _, family := range manifest.Spec.EmittedFacts {
		wantKinds = append(wantKinds, family.Kind)
	}
	slices.Sort(wantKinds)
	if !slices.Equal(artifact.FactKinds, wantKinds) {
		t.Fatalf("artifact.FactKinds = %v, want %v", artifact.FactKinds, wantKinds)
	}

	if update {
		writeProducerFixtureFiles(t, artifact)
		return
	}

	if committedPin.SchemaVersion != conformance.ProducerFixturePinSchemaVersion {
		t.Fatalf("pin.SchemaVersion = %q, want %q", committedPin.SchemaVersion, conformance.ProducerFixturePinSchemaVersion)
	}
	if committedPin.FixturePath != producerFixturePath {
		t.Fatalf("pin.FixturePath = %q, want %q", committedPin.FixturePath, producerFixturePath)
	}
	if committedPin.FactCount != artifact.FactCount {
		t.Fatalf("pin.FactCount = %d, want %d", committedPin.FactCount, artifact.FactCount)
	}
	if !slices.Equal(committedPin.FactKinds, artifact.FactKinds) {
		t.Fatalf("pin.FactKinds = %v, want %v", committedPin.FactKinds, artifact.FactKinds)
	}
	if committedPin.SHA256 != artifact.SHA256 {
		t.Fatalf("pin.SHA256 = %q, want %q", committedPin.SHA256, artifact.SHA256)
	}
}

func writeProducerFixtureFiles(t *testing.T, artifact conformance.ProducerFixtureArtifact) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(producerFixturePath), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(producerFixturePath), err)
	}
	if err := os.WriteFile(producerFixturePath, artifact.CanonicalJSON, 0o600); err != nil {
		t.Fatalf("write %s: %v", producerFixturePath, err)
	}
	pinBytes, err := json.MarshalIndent(artifact.Pin(producerFixturePath), "", "  ")
	if err != nil {
		t.Fatalf("marshal pin: %v", err)
	}
	pinBytes = append(pinBytes, '\n')
	if err := os.WriteFile(producerFixturePinPath, pinBytes, 0o600); err != nil {
		t.Fatalf("write %s: %v", producerFixturePinPath, err)
	}
}
