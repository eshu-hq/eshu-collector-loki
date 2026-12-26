// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package grant enforces the core-issued producer grant at the emission
// edge of the extracted Loki collector.
//
// The host delivers a core-issued grant per claim: producer
// dev.eshu.collector.loki, version 0.2.0, scope loki, covering the five
// observed kinds at schema 1.0.0 with a bounded lifetime. The manifest
// declares the same producer identity, version, scope, and kind set the
// emission edge checks.
//
// STUB: Check verifies grant shape, producer identity, version, scope,
// kind coverage, schema versions, and expiry only. It does NOT verify a
// core issuance signature — no signature scheme exists yet, and issuance
// itself is core-owned. Until core issues and the host delivers a grant,
// the zero Grant is denied and every emission fails closed.
package grant
