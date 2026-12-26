// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"testing"
)

func TestFingerprintPinsConcreteDigests(t *testing.T) {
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
			if got := fingerprint(tc.input); got != tc.want {
				t.Errorf("fingerprint(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestFingerprintJoinedPinsConcreteDigests(t *testing.T) {
	t.Parallel()

	// Frozen pre-change SHA-256 digests over NUL-joined inputs so any change in
	// blank handling, whitespace preservation, or separator framing fails here.
	cases := []struct {
		name   string
		values []string
		want   string
	}{
		{name: "no values", values: nil, want: ""},
		{name: "single empty", values: []string{""}, want: ""},
		{
			name:   "all blank multi preserves outer-trim NUL join",
			values: []string{"", "  ", "\t"},
			want:   "sha256:c07484b6dc919f4e7629b9a2febf352d5c5d07cf9d57ef1bc808ee7ae0d307ed",
		},
		{
			name:   "label set",
			values: []string{"labels", "app,namespace"},
			want:   "sha256:75a1794ad21c322f1bc0d8322ed982a66d2c17102a25c34a00904bf1169f7ed6",
		},
		{
			name:   "label set empty keys",
			values: []string{"labels", ""},
			want:   "sha256:e6e91a01d0b67f4135c7be3becc8834cba32f96c8b2f9e9b2a25c757f0da139b",
		},
		{
			name:   "series pair",
			values: []string{"app", "checkout", "namespace", "payments"},
			want:   "sha256:3da56187718ac6c052a409f344b3225531e9589c544fa9e7a2c0953c173e307b",
		},
		{
			name:   "outer edge whitespace trimmed after NUL join",
			values: []string{" a", "b "},
			want:   "sha256:59b271ae1bbcb1d31d41929817f4b16fb439eb4f31520b5ad1d5ce98920a7138",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := fingerprintJoined(tc.values...); got != tc.want {
				t.Errorf("fingerprintJoined(%q) = %q, want %q", tc.values, got, tc.want)
			}
		})
	}

	if fingerprintJoined("a", "b") == fingerprintJoined("ab", "") {
		t.Error(`fingerprintJoined("a", "b") collided with fingerprintJoined("ab", "")`)
	}
}
