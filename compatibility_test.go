// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"maps"
	"slices"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/conformance"
	"github.com/eshu-hq/eshu-sdk/factschema/fixturepack"
)

// supportedCoreRange is the manifest compatibleCore this collector pins for
// compatibility with eshu-sdk/collector v0.6.1.
const supportedCoreRange = ">=0.1.1 <0.2.0"

// TestCompatibilityMatrixSupportedPair proves the pinned eshu-sdk/collector
// v0.6.1 protocol, real manifest.yaml, and end-to-end HTTP collection across
// all five emitted fact kinds pass conformance together with fixturepack
// payload schemas.
func TestCompatibilityMatrixSupportedPair(t *testing.T) {
	t.Parallel()

	manifest := loadManifestForMatrix(t)
	if manifest.Spec.CompatibleCore != supportedCoreRange {
		t.Fatalf("CompatibleCore = %q, want %q", manifest.Spec.CompatibleCore, supportedCoreRange)
	}
	if manifest.Spec.Runtime.SDKProtocol != sdk.ProtocolVersionV1Alpha1 {
		t.Fatalf("SDKProtocol = %q, want %q", manifest.Spec.Runtime.SDKProtocol, sdk.ProtocolVersionV1Alpha1)
	}
	if hostRejectsCoreRange(manifest.Spec.CompatibleCore, "0.1.1") {
		t.Fatalf("pinned range %q must cover supported core 0.1.1", manifest.Spec.CompatibleCore)
	}
	for _, unsupported := range []string{"0.1.0", "0.2.0"} {
		if !hostRejectsCoreRange(manifest.Spec.CompatibleCore, unsupported) {
			t.Fatalf("pinned range %q must reject core %s", manifest.Spec.CompatibleCore, unsupported)
		}
	}
	result := mustFixtureResult(t)
	byKind := factsByKind(result)
	wantKinds := FactKinds()
	if len(byKind) != len(wantKinds) {
		t.Fatalf("emitted fact kind count = %d (%v), want %d (%v)", len(byKind), slices.Collect(maps.Keys(byKind)), len(wantKinds), wantKinds)
	}
	for _, kind := range wantKinds {
		if len(byKind[kind]) == 0 {
			t.Fatalf("end-to-end conformance result missing fact kind %q", kind)
		}
	}
	schemas := payloadSchemas(t, manifest)
	if len(schemas) != len(wantKinds) {
		t.Fatalf("loaded payload schemas = %d, want %d", len(schemas), len(wantKinds))
	}
	report := conformance.Run(coreGrantedRequest(manifest, schemas, result))
	if !report.OK() {
		t.Fatalf("supported pair findings = %#v, want passed", report.Findings)
	}
	if report.Summary.FactCount != len(result.Facts) {
		t.Fatalf("conformance summary fact_count = %d, want %d", report.Summary.FactCount, len(result.Facts))
	}
	if !report.Summary.IdempotentReemissionChecked {
		t.Fatal("conformance summary IdempotentReemissionChecked = false, want true")
	}
}

// TestConformancePayloadSchemaRejectsMalformedPayloads proves negative schema
// enforcement: invalid fixturepack payloads, mutated required fields on real
// emitted facts, and un-authorized reserved core fact claims all fail closed.
func TestConformancePayloadSchemaRejectsMalformedPayloads(t *testing.T) {
	t.Parallel()

	manifest := loadManifestForMatrix(t)
	schemas := payloadSchemas(t, manifest)
	valid := mustFixtureResult(t)

	for _, kind := range FactKinds() {
		t.Run("fixturepack_invalid/"+kind, func(t *testing.T) {
			t.Parallel()
			invalidPayload, ok := fixturepack.InvalidPayload(kind)
			if !ok {
				t.Fatalf("fixturepack.InvalidPayload(%q) not found", kind)
			}
			corrupted := cloneResult(valid)
			replaced := false
			for i := range corrupted.Facts {
				if corrupted.Facts[i].Kind == kind {
					corrupted.Facts[i].Payload = maps.Clone(invalidPayload)
					replaced = true
					break
				}
			}
			if !replaced {
				t.Fatalf("end-to-end fixture missing fact kind %q", kind)
			}
			report := conformance.Run(coreGrantedRequest(manifest, schemas, corrupted))
			if report.OK() {
				t.Fatalf("invalid %q payload: report OK = true, want failed", kind)
			}
			if !hasFinding(report, conformance.FindingPayloadSchemaInvalid) {
				t.Fatalf("invalid %q findings = %#v, want %q", kind, report.Findings, conformance.FindingPayloadSchemaInvalid)
			}
		})
	}

	t.Run("missing_required_field_on_emitted_fact", func(t *testing.T) {
		t.Parallel()
		corrupted := cloneResult(valid)
		mutated := false
		for i := range corrupted.Facts {
			if corrupted.Facts[i].Kind == FactKinds()[0] {
				delete(corrupted.Facts[i].Payload, "source_instance_id")
				mutated = true
				break
			}
		}
		if !mutated {
			t.Fatalf("end-to-end fixture missing %q fact", FactKinds()[0])
		}
		report := conformance.Run(coreGrantedRequest(manifest, schemas, corrupted))
		if report.OK() {
			t.Fatal("mutated payload missing required field: report OK = true, want failed")
		}
		if !hasFinding(report, conformance.FindingPayloadSchemaInvalid) {
			t.Fatalf("mutated payload findings = %#v, want %q", report.Findings, conformance.FindingPayloadSchemaInvalid)
		}
	})

	t.Run("reserved_kinds_without_core_facts_fail_closed", func(t *testing.T) {
		t.Parallel()
		report := conformance.Run(conformance.Request{
			Manifest:          manifest,
			Fixtures:          []sdk.Result{valid},
			Mode:              conformance.ModeFixture,
			ReservedFactKinds: FactKinds(),
			PayloadSchemas:    schemas,
		})
		if report.OK() {
			t.Fatal("reserved fact kinds without CoreFacts: report OK = true, want failed")
		}
		if !hasFinding(report, conformance.FindingManifestInvalid) {
			t.Fatalf("reserved fact kinds findings = %#v, want %q", report.Findings, conformance.FindingManifestInvalid)
		}
	})
}

func cloneResult(in sdk.Result) sdk.Result {
	out := in
	out.Facts = make([]sdk.Fact, len(in.Facts))
	for i, fact := range in.Facts {
		factCopy := fact
		factCopy.Payload = maps.Clone(fact.Payload)
		out.Facts[i] = factCopy
	}
	return out
}

// TestCompatibilityMatrixRejectsUnsupportedVersions proves the harness fails
// closed on an unknown wire protocol, an unversioned fact kind, a manifest that
// omits the reducer phase core trusts, and a manifest whose core range no
// longer covers the running core.
func TestCompatibilityMatrixRejectsUnsupportedVersions(t *testing.T) {
	t.Parallel()

	manifest := loadManifestForMatrix(t)
	schemas := payloadSchemas(t, manifest)
	complete := mustFixtureResult(t)

	unsupportedProtocol := complete
	unsupportedProtocol.ProtocolVersion = "collector-sdk/v9alpha9"
	if report := conformance.Run(coreGrantedRequest(manifest, schemas, unsupportedProtocol)); report.OK() {
		t.Fatal("unsupported protocol: report OK = true, want failed")
	} else if !hasFinding(report, conformance.FindingFixtureContractFailed) {
		t.Fatalf("unsupported protocol findings = %#v, want %q", report.Findings, conformance.FindingFixtureContractFailed)
	}

	unversioned := loadManifestForMatrix(t)
	unversioned.Spec.EmittedFacts[0].SchemaVersions = nil
	if report := conformance.Run(coreGrantedRequest(unversioned, schemas, complete)); report.OK() {
		t.Fatal("unversioned fact kind: report OK = true, want failed")
	} else if !hasFinding(report, conformance.FindingManifestInvalid) {
		t.Fatalf("unversioned findings = %#v, want manifest_invalid", report.Findings)
	}

	missingPhase := loadManifestForMatrix(t)
	missingPhase.Spec.ConsumerContracts.Reducer.Phases = nil
	if report := conformance.Run(coreGrantedRequest(missingPhase, schemas, complete)); report.OK() {
		t.Fatal("missing reducer phase: report OK = true, want failed")
	} else if !hasFinding(report, conformance.FindingMissingReducerConsumer) {
		t.Fatalf("missing reducer phase findings = %#v, want %q", report.Findings, conformance.FindingMissingReducerConsumer)
	}

	futureCore := loadManifestForMatrix(t)
	futureCore.Spec.CompatibleCore = ">=9.0.0 <10.0.0"
	if !hostRejectsCoreRange(futureCore.Spec.CompatibleCore, "0.1.1") {
		t.Fatal("future core range must not cover running core 0.1.1")
	}
}

// hostRejectsCoreRange is the scaffold-side mirror of the host's
// spec.compatibleCore enforcement: a manifest whose declared range does not
// cover the running core never activates. It evaluates the space-separated
// comparators the scaffold actually pins (>= lower bound, < upper bound) with
// numeric segment comparison, so the matrix proves the pinned range admits a
// supported core and a future range does not. Full range parsing stays with
// the core host; this locks the scaffold's pin, not the host's parser.
func hostRejectsCoreRange(manifestRange, runningCore string) bool {
	return !coreRangeCovers(manifestRange, runningCore)
}

func coreRangeCovers(manifestRange, runningCore string) bool {
	running := parseCoreVersion(runningCore)
	if running == nil {
		return false
	}
	for _, comparator := range strings.Fields(manifestRange) {
		op := ""
		rest := comparator
		for _, candidate := range []string{">=", "<=", ">", "<", "="} {
			if strings.HasPrefix(rest, candidate) {
				op = candidate
				rest = strings.TrimPrefix(rest, candidate)
				break
			}
		}
		bound := parseCoreVersion(rest)
		if bound == nil {
			return false
		}
		cmp := compareCoreVersions(running, bound)
		switch op {
		case ">=":
			if cmp < 0 {
				return false
			}
		case "<":
			if cmp >= 0 {
				return false
			}
		case ">":
			if cmp <= 0 {
				return false
			}
		case "<=":
			if cmp > 0 {
				return false
			}
		case "=":
			if cmp != 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func parseCoreVersion(version string) []int {
	version = strings.TrimSpace(version)
	if version == "" {
		return nil
	}
	if i := strings.IndexAny(version, "-+"); i >= 0 {
		version = version[:i]
	}
	segments := strings.Split(version, ".")
	if len(segments) < 1 || len(segments) > 3 {
		return nil
	}
	numbers := make([]int, 0, len(segments))
	for _, segment := range segments {
		number := 0
		for _, digit := range []byte(segment) {
			if digit < '0' || digit > '9' {
				return nil
			}
			number = number*10 + int(digit-'0')
		}
		numbers = append(numbers, number)
	}
	return numbers
}

func compareCoreVersions(left, right []int) int {
	width := len(left)
	if len(right) > width {
		width = len(right)
	}
	for i := 0; i < width; i++ {
		l, r := 0, 0
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		if l != r {
			if l < r {
				return -1
			}
			return 1
		}
	}
	return 0
}

func loadManifestForMatrix(t *testing.T) conformance.Manifest {
	t.Helper()
	return loadManifest(t)
}
