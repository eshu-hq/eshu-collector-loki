// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"
)

var fallbackClaimSequence uint64

// newClaimID mints a producer-namespaced claim identity. Consecutive IDs
// are unique per acquisition; the loki-claim- prefix namespaces the
// claim to this producer family.
//
// Host-wiring home: only unit tests call newClaimID in this repo; the host
// service wires it to claim acquisition.
func newClaimID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return "loki-claim-" + hex.EncodeToString(raw[:])
	}
	next := atomic.AddUint64(&fallbackClaimSequence, 1)
	return fmt.Sprintf("loki-claim-fallback-%d-%d", time.Now().UTC().UnixNano(), next)
}
