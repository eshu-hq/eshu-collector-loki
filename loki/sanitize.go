// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"net/url"
	"regexp"
	"sort"
	"strings"

	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

const (
	redactedPlaceholder = "<redacted>"
	maxExpressionLen    = 2048
)

var (
	sensitiveQuerySubstrings = []string{
		"token",
		"auth",
		"password",
		"passwd",
		"pwd",
		"secret",
		"api_key",
		"apikey",
		"sig",
		"credential",
		"session",
		"cookie",
		"tenant",
		"org_id",
		"orgid",
		"jwt",
		"bearer",
		"key",
	}

	// Patterns matching credentials, bearer tokens, emails, and embedded-auth URLs.
	bearerPattern       = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{4,}`)
	kvSecretPattern     = regexp.MustCompile(`(?i)\b(secret|password|passwd|pwd|token|api_key|apikey|authorization|access_token|refresh_token|client_secret|private_key)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s"',;})]+)`)
	knownTokenPattern   = regexp.MustCompile(`\b(ghp_[A-Za-z0-9]{10,}|gho_[A-Za-z0-9]{10,}|glpat-[A-Za-z0-9_-]{10,}|sk-[A-Za-z0-9]{10,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16})\b`)
	emailPattern        = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)
	embeddedURLPattern  = regexp.MustCompile(`https?://[^\s"'` + "`" + `<>]+`)
	selectorBlockRegexp = regexp.MustCompile(`\{[^{}]*\}`)
	matcherRegexp       = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*(=~|!~|=|!=)\s*("((?:\\.|[^"\\])*)"|` + "`([^`]*)`" + `)`)
	literalAltRegexp    = regexp.MustCompile(`^[A-Za-z0-9._/@:-]+(\|[A-Za-z0-9._/@:-]+)*$`)
)

// sanitizeURI strips userinfo credentials, sensitive query parameters, and
// fragments from raw URIs while preserving scheme, host, path, and benign
// query parameters.
func sanitizeURI(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	parsed.User = nil
	parsed.Fragment = ""
	parsed.RawFragment = ""
	if parsed.RawQuery != "" {
		values := parsed.Query()
		clean := url.Values{}
		for key, vals := range values {
			if isSensitiveQueryKey(key) {
				continue
			}
			for _, v := range vals {
				if containsSecretPattern(v) {
					continue
				}
				clean.Add(key, v)
			}
		}
		parsed.RawQuery = clean.Encode()
	}
	return parsed.String()
}

func isSensitiveQueryKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, sub := range sensitiveQuerySubstrings {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

func containsSecretPattern(value string) bool {
	if bearerPattern.MatchString(value) || kvSecretPattern.MatchString(value) || knownTokenPattern.MatchString(value) {
		return true
	}
	for _, match := range embeddedURLPattern.FindAllString(value, -1) {
		if parsed, err := url.Parse(match); err == nil && parsed.User != nil {
			return true
		}
	}
	return false
}

// sanitizeText strips credentials, tokens, emails, and URL auth/secrets from
// free-text annotations or LogQL segments, clamping length to maxLen.
func sanitizeText(raw string, maxLen int) (string, bool) {
	normalized := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if normalized == "" {
		return "", false
	}
	out := normalized
	out = embeddedURLPattern.ReplaceAllStringFunc(out, func(match string) string {
		if cleaned := sanitizeURI(match); cleaned != "" {
			return cleaned
		}
		return redactedPlaceholder
	})
	out = bearerPattern.ReplaceAllString(out, "$1 "+redactedPlaceholder)
	out = kvSecretPattern.ReplaceAllString(out, "$1$2"+redactedPlaceholder)
	out = knownTokenPattern.ReplaceAllString(out, redactedPlaceholder)
	out = emailPattern.ReplaceAllString(out, redactedPlaceholder)
	redacted := out != normalized
	if maxLen > 0 && len(out) > maxLen {
		out = out[:maxLen]
		redacted = true
	}
	return out, redacted
}

// sanitizeLogQL sanitizes a LogQL rule expression by redacting non-allowlisted
// stream label matcher values and stripping credentials/PII, while extracting
// allowlisted structural label references into sorted LabelValueSet entries.
func sanitizeLogQL(raw string, allowed map[string]struct{}) (string, []observabilityv1.LabelValueSet, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil, false
	}
	redacted := false
	referenced := map[string]map[string]struct{}{}
	referencedNames := map[string]struct{}{}

	sanitized := selectorBlockRegexp.ReplaceAllStringFunc(trimmed, func(block string) string {
		return matcherRegexp.ReplaceAllStringFunc(block, func(m string) string {
			parts := matcherRegexp.FindStringSubmatch(m)
			if len(parts) < 6 {
				return m
			}
			label := strings.TrimSpace(parts[1])
			op := parts[2]
			quoted := parts[3]
			val := parts[4]
			quoteChar := `"`
			if strings.HasPrefix(quoted, "`") {
				val = parts[5]
				quoteChar = "`"
			}
			_, isAllowed := allowed[label]
			if isDeniedLabel(label) || !isAllowed {
				redacted = true
				return label + op + quoteChar + redactedPlaceholder + quoteChar
			}
			cleanVal, valRedacted := sanitizeText(val, maxPlaintextLabelValueLen)
			if valRedacted {
				redacted = true
				return label + op + quoteChar + redactedPlaceholder + quoteChar
			}
			if op == "=" || op == "=~" {
				referencedNames[label] = struct{}{}
				for _, extracted := range extractMatcherValues(op, cleanVal) {
					if referenced[label] == nil {
						referenced[label] = map[string]struct{}{}
					}
					referenced[label][extracted] = struct{}{}
				}
			}
			return label + op + quoteChar + cleanVal + quoteChar
		})
	})

	sanitized, textRedacted := sanitizeText(sanitized, maxExpressionLen)
	if textRedacted {
		redacted = true
	}
	return sanitized, buildLabelValueSets(referencedNames, referenced), redacted
}

func extractMatcherValues(op string, value string) []string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	if op == "=" {
		if safe, ok := sanitizePlaintextLabelValue(trimmed); ok && safe != "" {
			return []string{safe}
		}
		return nil
	}
	if op == "=~" && literalAltRegexp.MatchString(trimmed) {
		parts := strings.Split(trimmed, "|")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if safe, ok := sanitizePlaintextLabelValue(part); ok && safe != "" {
				out = append(out, safe)
			}
		}
		return out
	}
	return nil
}

func buildLabelValueSets(names map[string]struct{}, values map[string]map[string]struct{}) []observabilityv1.LabelValueSet {
	if len(names) == 0 {
		return nil
	}
	sortedNames := make([]string, 0, len(names))
	for name := range names {
		sortedNames = append(sortedNames, name)
	}
	sort.Strings(sortedNames)
	out := make([]observabilityv1.LabelValueSet, 0, len(sortedNames))
	for _, name := range sortedNames {
		var vals []string
		for v := range values[name] {
			vals = append(vals, v)
		}
		sort.Strings(vals)
		out = append(out, observabilityv1.LabelValueSet{Name: name, Values: vals})
	}
	return out
}
