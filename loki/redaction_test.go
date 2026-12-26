// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"testing"

	"github.com/eshu-hq/eshu-sdk/collector/redact"
)

func TestFingerprintMatchesSDKRedact(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", input: "", want: ""},
		{name: "whitespace only", input: " \t\n ", want: ""},
		{name: "golden tenant", input: "tenant-prod", want: goldenTenantFingerprint},
		{name: "trimmed tenant", input: "  tenant-prod\t", want: goldenTenantFingerprint},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := fingerprint(tc.input)
			if got != tc.want {
				t.Errorf("fingerprint(%q) = %q, want %q", tc.input, got, tc.want)
			}
			if sdkGot := redact.Fingerprint(tc.input); got != sdkGot {
				t.Errorf("fingerprint(%q) = %q, sdk redact.Fingerprint = %q", tc.input, got, sdkGot)
			}
		})
	}
}

func TestFingerprintJoinedMatchesSDKRedact(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		values []string
		empty  bool
	}{
		{name: "no values", values: nil, empty: true},
		{name: "single empty", values: []string{""}, empty: true},
		{name: "all blank multi", values: []string{"", "  ", "\t"}, empty: true},
		{name: "label set", values: []string{"labels", "app,namespace"}},
		{name: "label set empty keys", values: []string{"labels", ""}},
		{name: "series pair", values: []string{"app", "checkout", "namespace", "payments"}},
		{name: "raw edge whitespace preserved", values: []string{" a", "b "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := fingerprintJoined(tc.values...)
			sdkGot := redact.FingerprintJoined(tc.values...)
			if got != sdkGot {
				t.Errorf("fingerprintJoined(%q) = %q, want redact.FingerprintJoined = %q", tc.values, got, sdkGot)
			}
			if tc.empty && got != "" {
				t.Errorf("fingerprintJoined(%q) = %q, want empty", tc.values, got)
			}
			if !tc.empty && got == "" {
				t.Errorf("fingerprintJoined(%q) = empty, want non-empty digest", tc.values)
			}
		})
	}

	if fingerprintJoined("a", "b") == fingerprintJoined("ab", "") {
		t.Error(`fingerprintJoined("a", "b") collided with fingerprintJoined("ab", "")`)
	}
}
