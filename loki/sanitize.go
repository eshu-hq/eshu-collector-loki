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
	bearerPattern      = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{4,}`)
	kvSecretPattern    = regexp.MustCompile(`(?i)\b(secret|password|passwd|pwd|token|api_key|apikey|authorization|access_token|refresh_token|client_secret|private_key)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s"',;})]+)`)
	knownTokenPattern  = regexp.MustCompile(`\b(ghp_[A-Za-z0-9]{10,}|gho_[A-Za-z0-9]{10,}|glpat-[A-Za-z0-9_-]{10,}|sk-[A-Za-z0-9]{10,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16})\b`)
	emailPattern       = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)
	embeddedURLPattern = regexp.MustCompile(`https?://[^\s"'` + "`" + `<>]+`)
	literalAltRegexp   = regexp.MustCompile(`^[A-Za-z0-9._/@:-]+(\|[A-Za-z0-9._/@:-]+)*$`)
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
// stream selector and post-pipe label matcher values and stripping
// credentials/PII, while extracting allowlisted structural stream selector
// label references into sorted LabelValueSet entries.
func sanitizeLogQL(raw string, allowed map[string]struct{}) (string, []observabilityv1.LabelValueSet, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil, false
	}
	redacted := false
	referenced := map[string]map[string]struct{}{}
	referencedNames := map[string]struct{}{}

	var out strings.Builder
	out.Grow(len(trimmed))
	braceDepth := 0
	for i := 0; i < len(trimmed); {
		ch := trimmed[i]
		switch {
		case ch == '{':
			braceDepth++
			out.WriteByte(ch)
			i++
		case ch == '}':
			if braceDepth > 0 {
				braceDepth--
			}
			out.WriteByte(ch)
			i++
		case ch == '"' || ch == '`':
			_, _, end := scanQuotedString(trimmed, i)
			out.WriteString(trimmed[i:end])
			i = end
		case isLogQLIdentStart(ch):
			identEnd := i + 1
			for identEnd < len(trimmed) && isLogQLIdentChar(trimmed[identEnd]) {
				identEnd++
			}
			label := trimmed[i:identEnd]
			if op, val, quoteChar, end, ok := scanLogQLMatcher(trimmed, identEnd); ok {
				out.WriteString(sanitizeLogQLMatcher(label, op, val, quoteChar, braceDepth > 0, allowed, referencedNames, referenced, &redacted))
				i = end
				continue
			}
			out.WriteString(label)
			i = identEnd
		default:
			out.WriteByte(ch)
			i++
		}
	}

	sanitized, textRedacted := sanitizeText(out.String(), maxExpressionLen)
	if textRedacted {
		redacted = true
	}
	return sanitized, buildLabelValueSets(referencedNames, referenced), redacted
}

func isLogQLIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isLogQLIdentChar(b byte) bool {
	return isLogQLIdentStart(b) || (b >= '0' && b <= '9')
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func scanQuotedString(s string, start int) (string, string, int) {
	if s[start] == '`' {
		for j := start + 1; j < len(s); j++ {
			if s[j] == '`' {
				return s[start+1 : j], "`", j + 1
			}
		}
		return s[start+1:], "`", len(s)
	}
	for j := start + 1; j < len(s); j++ {
		if s[j] == '\\' && j+1 < len(s) {
			j++
			continue
		}
		if s[j] == '"' {
			return s[start+1 : j], `"`, j + 1
		}
	}
	return s[start+1:], `"`, len(s)
}

func scanLogQLMatcher(s string, identEnd int) (string, string, string, int, bool) {
	pos := identEnd
	for pos < len(s) && isASCIIWhitespace(s[pos]) {
		pos++
	}
	if pos >= len(s) {
		return "", "", "", 0, false
	}
	var op string
	switch {
	case strings.HasPrefix(s[pos:], "=~"):
		op = "=~"
	case strings.HasPrefix(s[pos:], "!~"):
		op = "!~"
	case strings.HasPrefix(s[pos:], "!="):
		op = "!="
	case s[pos] == '=' && (pos+1 >= len(s) || s[pos+1] != '='):
		op = "="
	default:
		return "", "", "", 0, false
	}
	valPos := pos + len(op)
	for valPos < len(s) && isASCIIWhitespace(s[valPos]) {
		valPos++
	}
	if valPos >= len(s) || (s[valPos] != '"' && s[valPos] != '`') {
		return "", "", "", 0, false
	}
	inner, quoteChar, end := scanQuotedString(s, valPos)
	return op, inner, quoteChar, end, true
}

func sanitizeLogQLMatcher(
	label string,
	op string,
	val string,
	quoteChar string,
	inSelector bool,
	allowed map[string]struct{},
	referencedNames map[string]struct{},
	referenced map[string]map[string]struct{},
	redacted *bool,
) string {
	_, isAllowed := allowed[label]
	if isDeniedLabel(label) || !isAllowed {
		*redacted = true
		return label + op + quoteChar + redactedPlaceholder + quoteChar
	}
	cleanVal, valRedacted := sanitizeText(val, maxPlaintextLabelValueLen)
	if valRedacted {
		*redacted = true
		return label + op + quoteChar + redactedPlaceholder + quoteChar
	}
	if inSelector && (op == "=" || op == "=~") {
		referencedNames[label] = struct{}{}
		for _, extracted := range extractMatcherValues(op, cleanVal) {
			if referenced[label] == nil {
				referenced[label] = map[string]struct{}{}
			}
			referenced[label][extracted] = struct{}{}
		}
	}
	return label + op + quoteChar + cleanVal + quoteChar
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
