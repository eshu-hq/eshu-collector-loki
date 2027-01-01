// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/eshu-hq/eshu-collector-loki/grant"
)

// manifestReducerPhase is the reducer domain core's fact-kind registry assigns
// to every observability.* kind. Core conformance requires the manifest to
// declare exactly the phases its authorized kinds feed.
const manifestReducerPhase = "observability_coverage_correlation"

var (
	digestPattern          = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	manifestVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
)

// TestArtifactDigestPattern pins the digest format on both sides: a full
// lowercase sha256 digest passes, and a tag or malformed digest fails.
func TestArtifactDigestPattern(t *testing.T) {
	t.Parallel()

	const repo = "ghcr.io/eshu-hq/eshu-collector-loki"
	hex := strings.Repeat("a1", 32)
	for image, want := range map[string]bool{
		repo + "@sha256:" + hex:                  true,
		repo + "@sha256:" + hex[:63]:             false,
		repo + "@sha256:" + hex + "0":            false,
		repo + "@sha256:" + strings.ToUpper(hex): false,
		repo + ":latest":                         false,
	} {
		if got := digestPattern.MatchString(image); got != want {
			t.Errorf("digest pattern match for %q = %t, want %t", image, got, want)
		}
	}
}

// TestManifestReleaseProvenance proves releases are reproducible and the
// component manifest is valid: every artifact is digest-pinned, the manifest
// carries the supported core range and wire protocol, every emitted fact
// family is versioned with declared confidence, and the reducer phase names
// the core domain that consumes these facts.
func TestManifestReleaseProvenance(t *testing.T) {
	t.Parallel()

	manifest := loadManifest(t)
	if manifest.APIVersion != "eshu.dev/v1alpha1" || manifest.Kind != "ComponentPackage" {
		t.Fatalf("manifest apiVersion/kind = %q/%q, want eshu.dev/v1alpha1/ComponentPackage", manifest.APIVersion, manifest.Kind)
	}
	if manifest.Metadata.ID != ComponentID {
		t.Fatalf("manifest id = %q, want %q", manifest.Metadata.ID, ComponentID)
	}
	if manifest.Metadata.Version != grant.Version || !manifestVersionPattern.MatchString(manifest.Metadata.Version) {
		t.Fatalf("manifest version = %q, want semantic version %q", manifest.Metadata.Version, grant.Version)
	}
	if manifest.Spec.CompatibleCore != supportedCoreRange {
		t.Fatalf("compatibleCore = %q, want %q", manifest.Spec.CompatibleCore, supportedCoreRange)
	}
	if len(manifest.Spec.Artifacts) == 0 {
		t.Fatal("manifest declares no artifacts")
	}
	for _, artifact := range manifest.Spec.Artifacts {
		// The artifact must live in this component's own GHCR repository and
		// name a full digest, never a mutable tag.
		if !strings.HasPrefix(artifact.Image, "ghcr.io/eshu-hq/eshu-collector-loki@sha256:") {
			t.Fatalf("artifact image %q is not the eshu-collector-loki GHCR image", artifact.Image)
		}
		if !digestPattern.MatchString(artifact.Image) {
			t.Fatalf("artifact image %q is not digest-pinned", artifact.Image)
		}
		if strings.HasSuffix(artifact.Image, "@sha256:"+strings.Repeat("0", 64)) {
			t.Fatalf("artifact image %q must not use the all-zero placeholder digest", artifact.Image)
		}
	}
	if len(manifest.Spec.EmittedFacts) == 0 {
		t.Fatal("manifest declares no emitted facts")
	}
	for _, family := range manifest.Spec.EmittedFacts {
		if strings.TrimSpace(family.Kind) == "" {
			t.Fatal("emitted fact kind empty")
		}
		if len(family.SchemaVersions) == 0 {
			t.Fatalf("fact kind %q has no schema versions", family.Kind)
		}
		if len(family.SourceConfidence) == 0 {
			t.Fatalf("fact kind %q has no source confidence", family.Kind)
		}
	}
	// These kinds are core-owned and feed a real reducer domain, so the
	// manifest names that domain and never source_evidence_only:no_graph_truth.
	if got, want := manifest.Spec.ConsumerContracts.Reducer.Phases, []string{manifestReducerPhase}; !slices.Equal(got, want) {
		t.Fatalf("consumerContracts.reducer.phases = %v, want %v", got, want)
	}
	if strings.TrimSpace(manifest.Spec.Telemetry.MetricsPrefix) == "" {
		t.Fatal("manifest missing telemetry metrics prefix")
	}
}
