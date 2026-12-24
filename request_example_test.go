// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

// TestRequestExampleDecodesAndParses proves request.example.json, the file
// the README quickstart runs, decodes as one host Request, carries the
// collector Contract, and parses as a valid activation config whose target
// scope matches the claim scope.
func TestRequestExampleDecodesAndParses(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("request.example.json")
	if err != nil {
		t.Fatalf("os.ReadFile(request.example.json) error = %v", err)
	}
	request, err := DecodeRequest(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("DecodeRequest(request.example.json) error = %v", err)
	}
	if request.Claim.CollectorKind != CollectorKind {
		t.Fatalf("claim collector_kind = %q, want %q", request.Claim.CollectorKind, CollectorKind)
	}
	if request.Claim.ComponentID != ComponentID {
		t.Fatalf("claim component_id = %q, want %q", request.Claim.ComponentID, ComponentID)
	}
	if !reflect.DeepEqual(request.Contract, Contract()) {
		t.Fatalf("contract = %+v, want %+v", request.Contract, Contract())
	}
	config, err := ParseConfig(request.Config, func(string) string { return "" })
	if err != nil {
		t.Fatalf("ParseConfig(request.example.json config) error = %v", err)
	}
	if len(config.Targets) != 1 {
		t.Fatalf("targets = %d, want 1", len(config.Targets))
	}
	if config.Targets[0].ScopeID != request.Claim.Scope.ID {
		t.Fatalf("target scope_id = %q, want claim scope %q", config.Targets[0].ScopeID, request.Claim.Scope.ID)
	}
	if !config.Targets[0].Enabled {
		t.Fatal("example target is disabled, want enabled")
	}
	if config.Targets[0].Token != "" || config.Targets[0].TenantID != "" {
		t.Fatal("example request carries a credential value, want placeholders only")
	}

	// The decode/parse checks above catch shape drift. Serving the same
	// decoded request through Handler with a stub Loki endpoint catches
	// semantic drift too: a base_url that no longer parses, an instance_id
	// or scope the claim cannot match, or a claim field the handler
	// rejects ends here instead of only failing against a live Loki.
	serveRequestExample(t, request)
}

// serveRequestExample serves the decoded example request through Handler
// against a stub Loki endpoint answering every metadata read with minimal
// valid payloads. Series and rules stay small and warning-free so a drift
// that degrades the result shows up as a state the assertion below rejects.
func serveRequestExample(t *testing.T, request Request) {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/loki/api/v1/rules" {
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = fmt.Fprint(w, "{}\n")
			return
		}
		var body any
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			body = map[string]any{"status": "success", "data": []string{"app"}}
		case "/loki/api/v1/label/app/values":
			body = map[string]any{"status": "success", "data": []string{"checkout"}}
		case "/loki/api/v1/series":
			body = map[string]any{"status": "success", "data": []map[string]string{{"app": "checkout"}}}
		case "/prometheus/api/v1/alerts":
			body = map[string]any{"status": "success", "data": map[string]any{"alerts": []any{}}}
		default:
			t.Errorf("stub Loki got unexpected path %q", r.URL.Path)
			body = map[string]any{"status": "success", "data": []any{}}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("stub Loki failed to encode %q: %v", r.URL.Path, err)
		}
	}))
	defer server.Close()

	targets, ok := request.Config["targets"].([]any)
	if !ok || len(targets) != 1 {
		t.Fatalf("example config targets = %#v, want one target", request.Config["targets"])
	}
	target, ok := targets[0].(map[string]any)
	if !ok {
		t.Fatalf("example config target = %#v, want an object", targets[0])
	}
	target["base_url"] = server.URL

	result, summary := Handler{HTTPClient: server.Client()}.Handle(context.Background(), request)
	if result.State != sdk.ResultComplete && result.State != sdk.ResultPartial {
		t.Fatalf("Handle(example) state = %q (failure class %q), want complete or partial", result.State, summary.FailureClass)
	}
	if !reflect.DeepEqual(result.Claim, request.Claim) {
		t.Fatalf("Handle(example) claim = %+v, want the request claim echoed", result.Claim)
	}
	if len(result.Facts) == 0 {
		t.Fatal("Handle(example) emitted no facts, want metadata facts from the stub Loki")
	}
}
