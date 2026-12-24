// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"os"
	"reflect"
	"strings"
	"testing"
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
}
