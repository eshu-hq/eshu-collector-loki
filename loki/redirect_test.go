// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
)

// TestDefaultHTTPClientDoesNotFollowRedirects proves the default
// (nil-injected) HTTP client refuses redirects so a misconfigured or
// hostile Loki endpoint cannot forward the bearer token or the
// X-Scope-OrgID tenant header to a host the operator never configured.
// Regression coverage for eshu-hq/eshu-collector-loki#69.
func TestDefaultHTTPClientDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		status int
	}{
		{name: "302 found", status: http.StatusFound},
		{name: "307 temporary redirect", status: http.StatusTemporaryRedirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var targetHits atomic.Int32
			var targetSawAuth atomic.Bool
			var targetSawTenant atomic.Bool
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				if r.Header.Get("Authorization") != "" {
					targetSawAuth.Store(true)
				}
				if r.Header.Get("X-Scope-OrgID") != "" {
					targetSawTenant.Store(true)
				}
				writeJSON(t, w, map[string]any{"status": "success", "data": []string{"app"}})
			}))
			defer target.Close()

			const (
				testToken  = "test-token"
				testTenant = "test-tenant"
			)

			var sourceHits atomic.Int32
			var sourceSawAuth atomic.Bool
			var sourceSawTenant atomic.Bool
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sourceHits.Add(1)
				if r.Header.Get("Authorization") == "Bearer "+testToken {
					sourceSawAuth.Store(true)
				}
				if r.Header.Get("X-Scope-OrgID") == testTenant {
					sourceSawTenant.Store(true)
				}
				w.Header().Set("Location", target.URL+r.URL.RequestURI())
				w.WriteHeader(tc.status)
			}))
			defer source.Close()

			// Client is nil on purpose: this exercises the default client
			// that production claim serving uses.
			client, err := NewHTTPClient(HTTPClientConfig{BaseURL: source.URL})
			if err != nil {
				t.Fatalf("NewHTTPClient() error = %v, want nil", err)
			}

			_, err = client.CollectObservedMetadata(context.Background(), TargetConfig{
				ScopeID:       "loki:tenant:prod",
				InstanceID:    "loki-prod",
				BaseURL:       source.URL,
				Token:         testToken,
				TenantID:      testTenant,
				ResourceLimit: 50,
			})
			var httpErr transport.HTTPError
			if !errors.As(err, &httpErr) {
				t.Fatalf("CollectObservedMetadata() error = %T (%v), want transport.HTTPError", err, err)
			}
			if httpErr.StatusCode != tc.status {
				t.Fatalf("HTTPError.StatusCode = %d, want %d", httpErr.StatusCode, tc.status)
			}
			failure := classifiedProviderFailure(err)
			if failure.FailureClass() != FailureTerminal || !failure.TerminalFailure() || failure.FailureStatusCode() != tc.status {
				t.Fatalf("classifiedProviderFailure() = (class=%q, terminal=%v, status=%d), want (%q, true, %d)",
					failure.FailureClass(), failure.TerminalFailure(), failure.FailureStatusCode(), FailureTerminal, tc.status)
			}
			if got := sourceHits.Load(); got != 1 {
				t.Fatalf("source server hit count = %d, want 1 (redirect must not be retried)", got)
			}
			if !sourceSawAuth.Load() || !sourceSawTenant.Load() {
				t.Fatalf("source saw auth=%v tenant=%v, want both true (credentials must be in play)",
					sourceSawAuth.Load(), sourceSawTenant.Load())
			}
			if got := targetHits.Load(); got != 0 {
				t.Fatalf("redirect target received %d request(s), want 0 (redirect must not be followed)", got)
			}
			if targetSawAuth.Load() {
				t.Fatal("redirect target received an Authorization header; credential forwarded across redirect")
			}
			if targetSawTenant.Load() {
				t.Fatal("redirect target received an X-Scope-OrgID header; tenant forwarded across redirect")
			}
		})
	}
}
