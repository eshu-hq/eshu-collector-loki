// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

const (
	maxPlaintextLabelValueLen = 256
	maxAnnotationValueLen     = 512
)

var defaultAllowedLabels = []string{
	"app",
	"cluster",
	"container",
	"job",
	"namespace",
	"service",
	"service_name",
}

// deniedLabels enumerates high-cardinality, host/pod-scoped, PII, and
// credential-bearing labels that are structurally rejected from plaintext
// emission regardless of operator allowlist configuration.
var deniedLabels = map[string]struct{}{
	"api_key":       {},
	"apikey":        {},
	"auth":          {},
	"authorization": {},
	"client_ip":     {},
	"cookie":        {},
	"credential":    {},
	"credentials":   {},
	"email":         {},
	"email_address": {},
	"filename":      {},
	"host_ip":       {},
	"instance":      {},
	"instance_id":   {},
	"ip":            {},
	"password":      {},
	"pod":           {},
	"pod_id":        {},
	"pod_ip":        {},
	"pod_name":      {},
	"pod_uid":       {},
	"private_key":   {},
	"remote_addr":   {},
	"request_id":    {},
	"secret":        {},
	"session":       {},
	"session_id":    {},
	"span_id":       {},
	"token":         {},
	"trace_id":      {},
	"user":          {},
	"user_agent":    {},
	"user_id":       {},
	"user_name":     {},
	"username":      {},
}

var deniedLabelSubstrings = []string{
	"password",
	"passwd",
	"secret",
	"token",
	"api_key",
	"apikey",
	"authorization",
	"cookie",
	"credential",
	"private_key",
	"user",
	"session",
	"email",
	"instance",
	"pod",
	"trace",
}

// allowedRuleLabelKeys covers structural rule/alert labels in addition to the
// target's effective structural stream-label allowlist.
var allowedRuleLabelKeys = map[string]struct{}{
	"alertname":    {},
	"app":          {},
	"cluster":      {},
	"component":    {},
	"container":    {},
	"env":          {},
	"environment":  {},
	"job":          {},
	"namespace":    {},
	"service":      {},
	"service_name": {},
	"severity":     {},
	"team":         {},
	"tier":         {},
}

// allowedAnnotationKeys covers structural rule/alert annotations.
var allowedAnnotationKeys = map[string]struct{}{
	"dashboard_url": {},
	"description":   {},
	"message":       {},
	"runbook_url":   {},
	"summary":       {},
}

// DefaultAllowedLabels returns a fresh copy of the default low-cardinality
// structural label allowlist.
func DefaultAllowedLabels() []string {
	return slices.Clone(defaultAllowedLabels)
}

func isDeniedLabel(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return true
	}
	if _, denied := deniedLabels[lower]; denied {
		return true
	}
	for _, sub := range deniedLabelSubstrings {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

func effectiveAllowedLabels(target TargetConfig) map[string]struct{} {
	return resolveAllowedLabels(target.AllowedLabels)
}

func resolveAllowedLabels(configured []string) map[string]struct{} {
	source := defaultAllowedLabels
	if len(configured) > 0 {
		source = configured
	}
	allowed := make(map[string]struct{}, len(source))
	for _, raw := range source {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || isDeniedLabel(trimmed) {
			continue
		}
		allowed[trimmed] = struct{}{}
	}
	return allowed
}

func sortedAllowedLabels(allowed map[string]struct{}) []string {
	out := make([]string, 0, len(allowed))
	for name := range allowed {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func filterStreamLabels(raw map[string]string, allowed map[string]struct{}) (map[string]string, int) {
	if len(raw) == 0 {
		return nil, 0
	}
	kept := make(map[string]string)
	rejected := 0
	for key, val := range raw {
		k := strings.TrimSpace(key)
		if k == "" {
			continue
		}
		if isDeniedLabel(k) {
			rejected++
			continue
		}
		if _, ok := allowed[k]; !ok {
			rejected++
			continue
		}
		safe, ok := sanitizePlaintextLabelValue(val)
		if !ok {
			rejected++
			continue
		}
		if safe != "" {
			kept[k] = safe
		}
	}
	if len(kept) == 0 {
		return nil, rejected
	}
	return kept, rejected
}

func filterRuleLabels(raw map[string]any, allowed map[string]struct{}) (map[string]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	strMap := anyMapToStrings(raw)
	return filterStringRuleLabels(strMap, allowed)
}

func filterStringRuleLabels(raw map[string]string, allowed map[string]struct{}) (map[string]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	kept := make(map[string]string)
	redacted := false
	for key, val := range raw {
		k := strings.TrimSpace(key)
		if k == "" {
			continue
		}
		if isDeniedLabel(k) {
			redacted = true
			continue
		}
		_, inRuleSet := allowedRuleLabelKeys[strings.ToLower(k)]
		_, inAllowed := allowed[k]
		if !inRuleSet && !inAllowed {
			redacted = true
			continue
		}
		safe, ok := sanitizePlaintextLabelValue(val)
		if !ok {
			redacted = true
			continue
		}
		if safe != "" {
			kept[k] = safe
		}
	}
	if len(kept) == 0 {
		return nil, redacted
	}
	return kept, redacted
}

func filterRuleAnnotations(raw map[string]any) (map[string]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	return filterStringAnnotations(anyMapToStrings(raw))
}

func filterStringAnnotations(raw map[string]string) (map[string]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	kept := make(map[string]string)
	redacted := false
	for key, val := range raw {
		k := strings.TrimSpace(key)
		if k == "" {
			continue
		}
		lower := strings.ToLower(k)
		if _, ok := allowedAnnotationKeys[lower]; !ok {
			redacted = true
			continue
		}
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			continue
		}
		if strings.HasSuffix(lower, "_url") {
			clean := sanitizeURI(trimmed)
			if clean != trimmed {
				redacted = true
			}
			if clean != "" {
				kept[k] = clean
			}
			continue
		}
		clean, wasRedacted := sanitizeText(trimmed, maxAnnotationValueLen)
		if wasRedacted {
			redacted = true
		}
		if clean != "" {
			kept[k] = clean
		}
	}
	if len(kept) == 0 {
		return nil, redacted
	}
	return kept, redacted
}

func anyMapToStrings(raw map[string]any) map[string]string {
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if v == nil {
			continue
		}
		switch typed := v.(type) {
		case string:
			out[k] = typed
		default:
			out[k] = fmt.Sprint(typed)
		}
	}
	return out
}

func sanitizePlaintextLabelValue(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", true
	}
	if len(trimmed) > maxPlaintextLabelValueLen {
		return "", false
	}
	if containsSecretPattern(trimmed) || emailPattern.MatchString(trimmed) {
		return "", false
	}
	return trimmed, true
}
