// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/eshu-hq/eshu-sdk/collector"
)

const freshnessDigestDomain = "loki.observed_metadata.v1"

type freshnessDigestSourceRef struct {
	SourceSystem string `json:"source_system"`
	ScopeID      string `json:"scope_id"`
	URI          string `json:"uri"`
	RecordID     string `json:"record_id"`
}

type freshnessDigestFact struct {
	Kind             string                     `json:"kind"`
	SchemaVersion    string                     `json:"schema_version"`
	StableKey        string                     `json:"stable_key"`
	SourceConfidence collector.SourceConfidence `json:"source_confidence"`
	Tombstone        bool                       `json:"tombstone,omitempty"`
	SourceRef        freshnessDigestSourceRef   `json:"source_ref"`
	Payload          map[string]any             `json:"payload,omitempty"`
	Redactions       []collector.Redaction      `json:"redactions,omitempty"`
}

// contentFreshnessHint computes a deterministic SHA-256 content digest over
// the sorted emitted facts. Per-run wall-clock timestamps (ObservedAt and
// payload["observed_at"]) and per-run generation identifiers (GenerationID,
// payload["generation_id"], and the generation prefix in StableKey) are
// excluded so identical Loki observations yield the same hint across runs
// regardless of provider emission order.
func contentFreshnessHint(facts []collector.Fact) (string, error) {
	encoded := make([]string, 0, len(facts))
	for _, fact := range facts {
		entry := freshnessDigestFact{
			Kind:             fact.Kind,
			SchemaVersion:    fact.SchemaVersion,
			StableKey:        digestStableKey(fact),
			SourceConfidence: fact.SourceConfidence,
			Tombstone:        fact.Tombstone,
			SourceRef: freshnessDigestSourceRef{
				SourceSystem: fact.SourceRef.SourceSystem,
				ScopeID:      fact.SourceRef.ScopeID,
				URI:          fact.SourceRef.URI,
				RecordID:     fact.SourceRef.RecordID,
			},
			Payload:    canonicalDigestPayload(fact.Payload),
			Redactions: sortedRedactions(fact.Redactions),
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			return "", fmt.Errorf("marshal fact %q for freshness digest: %w", fact.Kind, err)
		}
		encoded = append(encoded, string(raw))
	}
	sort.Strings(encoded)

	hasher := sha256.New()
	writeDigestString(hasher, freshnessDigestDomain)
	var countBuf [8]byte
	binary.BigEndian.PutUint64(countBuf[:], uint64(len(encoded)))
	_, _ = hasher.Write(countBuf[:])
	for _, entry := range encoded {
		writeDigestString(hasher, entry)
	}
	return "sha256:" + hex.EncodeToString(hasher.Sum(nil)), nil
}

func digestStableKey(fact collector.Fact) string {
	rawGenID := fact.SourceRef.GenerationID
	trimmedGenID := strings.TrimSpace(rawGenID)
	if trimmedGenID == "" {
		return fact.StableKey
	}
	if stripped, ok := strings.CutPrefix(fact.StableKey, fact.Kind+":"+rawGenID+":"); ok {
		return stripped
	}
	if trimmedGenID != rawGenID {
		if stripped, ok := strings.CutPrefix(fact.StableKey, fact.Kind+":"+trimmedGenID+":"); ok {
			return stripped
		}
	}
	return fact.StableKey
}

func canonicalDigestPayload(payload map[string]any) map[string]any {
	if len(payload) == 0 {
		return nil
	}
	observedAt := payload["observed_at"]
	out := make(map[string]any, len(payload))
	for key, value := range payload {
		if key == "observed_at" || key == "generation_id" {
			continue
		}
		if key == "last_seen_at" && observedAt != nil && value == observedAt {
			continue
		}
		out[key] = value
	}
	return out
}

func sortedRedactions(redactions []collector.Redaction) []collector.Redaction {
	if len(redactions) == 0 {
		return nil
	}
	out := slices.Clone(redactions)
	slices.SortFunc(out, func(a, b collector.Redaction) int {
		if c := cmp.Compare(a.Field, b.Field); c != 0 {
			return c
		}
		return cmp.Compare(a.Reason, b.Reason)
	})
	return out
}

func writeDigestString(w io.Writer, value string) {
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(value)))
	_, _ = w.Write(lenBuf[:])
	_, _ = w.Write([]byte(value))
}
