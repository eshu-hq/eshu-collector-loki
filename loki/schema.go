// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"fmt"
	"strings"

	"github.com/eshu-hq/eshu-sdk/factschema"
)

// SchemaVersionV1 is the first observability evidence schema. All five
// emitted kinds carry version 1.0.0.
//
// The pinned factschema v0.2.0 module exposes the fact kind strings
// (factschema.FactKindObservability*) and the contract payload encoders, but
// no per-kind schema-version map or validation helper. Until the SDK provides
// that helper, this producer carries the locked version locally and fails
// closed on anything else. Do not widen this map without a qualified SDK pin.
const SchemaVersionV1 = "1.0.0"

// KindSourceInstance identifies one configured Loki source.
const KindSourceInstance = factschema.FactKindObservabilitySourceInstance

// KindObservedLogSignal identifies live Loki label-set and series
// observations. Only this producer emits it.
const KindObservedLogSignal = factschema.FactKindObservabilityObservedLogSignal

// KindObservedRule identifies live Loki ruler-rule observations.
const KindObservedRule = factschema.FactKindObservabilityObservedRule

// KindActiveAlert identifies live Loki firing/pending active alert observations.
const KindActiveAlert = factschema.FactKindObservabilityActiveAlert

// KindCoverageWarning identifies source-local coverage warnings.
const KindCoverageWarning = factschema.FactKindObservabilityCoverageWarning

var emittedKinds = map[string]struct{}{
	KindSourceInstance:    {},
	KindObservedLogSignal: {},
	KindObservedRule:      {},
	KindActiveAlert:       {},
	KindCoverageWarning:   {},
}

// SchemaVersionForKind returns the locked schema version for an emitted
// kind. Declared kinds are absent: this producer must never emit them.
func SchemaVersionForKind(kind string) (string, bool) {
	if _, ok := emittedKinds[kind]; !ok {
		return "", false
	}
	return SchemaVersionV1, true
}

// CheckSchemaVersion admits only the locked 1.0.0 version for emitted
// kinds and fails closed on unknown kinds and foreign versions.
func CheckSchemaVersion(kind, version string) error {
	locked, ok := SchemaVersionForKind(kind)
	if !ok {
		return fmt.Errorf("loki fact kind %q is not emitted by this producer", kind)
	}
	if strings.TrimSpace(version) != locked {
		return fmt.Errorf(
			"fact kind %q schema_version %q is unsupported; producer supports %q",
			kind,
			strings.TrimSpace(version),
			locked,
		)
	}
	return nil
}
