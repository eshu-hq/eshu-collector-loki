// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/factschema"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

// NewActiveAlertEnvelope converts one bounded live Loki active alert into an
// observability.active_alert fact.
func NewActiveAlertEnvelope(ctx EnvelopeContext, alert ActiveAlert) (collector.Fact, error) {
	if err := validateEnvelopeContext(ctx); err != nil {
		return collector.Fact{}, err
	}
	alertUID := strings.TrimSpace(alert.AlertUID)
	if alertUID == "" {
		return collector.Fact{}, fmt.Errorf("loki active alert identity must not be blank")
	}
	observedAt := normalizedObservedAt(ctx.ObservedAt)
	payload := basePayload(ctx, OutcomeObserved, FreshnessCurrent)
	payload["resource_class"] = ResourceClassActiveAlert
	allowed := resolveAllowedLabels(ctx.AllowedLabels)
	safeLabels, labelsRedacted := filterStringRuleLabels(alert.Labels, allowed)
	safeAnnotations, annotationsRedacted := filterStringAnnotations(alert.Annotations)
	sanitizedGenURL := sanitizeURI(alert.SanitizedGeneratorURL)
	genRedacted := strings.TrimSpace(alert.SanitizedGeneratorURL) != "" && sanitizedGenURL != strings.TrimSpace(alert.SanitizedGeneratorURL)
	safeRuleName, ruleNameOK := sanitizePlaintextLabelValue(alert.RuleName)
	safeGroupName, groupNameOK := sanitizePlaintextLabelValue(alert.GroupName)
	safeState, stateOK := sanitizePlaintextLabelValue(alert.State)
	safeSeverity, severityOK := sanitizePlaintextLabelValue(alert.Severity)
	if labelsRedacted || annotationsRedacted || genRedacted || !ruleNameOK || !groupNameOK || !stateOK || !severityOK {
		payload["alert_redacted"] = true
	}
	setRedactionState(payload)
	if err := mergeContractPayload(payload, func() (map[string]any, error) {
		return factschema.EncodeObservabilityActiveAlert(observabilityv1.ActiveAlert{
			SourceInstanceID:      ctx.SourceInstanceID,
			AlertUID:              alertUID,
			Provider:              stringPtr(SourceKindLoki),
			Fingerprint:           optionalStringPtr(alert.Fingerprint),
			RuleUID:               optionalStringPtr(alert.RuleUID),
			RuleName:              optionalStringPtr(safeRuleName),
			GroupName:             optionalStringPtr(safeGroupName),
			State:                 optionalStringPtr(safeState),
			Severity:              optionalStringPtr(safeSeverity),
			Labels:                safeLabels,
			Annotations:           safeAnnotations,
			ActiveAt:              optionalTimePtr(alert.ActiveAt),
			UpdatedAt:             optionalTimePtr(alert.UpdatedAt),
			SanitizedGeneratorURL: optionalStringPtr(sanitizedGenURL),
			Value:                 optionalStringPtr(formatScalarAlertValue(alert.Value)),
			ObservedAt:            optionalTimePtr(observedAt),
		})
	}); err != nil {
		return collector.Fact{}, err
	}
	stableKey := stableFactKey(KindActiveAlert, ctx.GenerationID, map[string]any{
		"source_instance_id": ctx.SourceInstanceID,
		"scope_id":           ctx.ScopeID,
		"alert_uid":          alertUID,
	})
	return observabilityFact(ctx, KindActiveAlert, stableKey, payload, alertUID), nil
}

func optionalTimePtr(value time.Time) *string {
	if value.IsZero() {
		return nil
	}
	formatted := value.UTC().Format(time.RFC3339Nano)
	return &formatted
}

func defaultAllowedLabelMap() map[string]struct{} {
	out := make(map[string]struct{}, len(defaultAllowedLabels))
	for _, k := range defaultAllowedLabels {
		out[k] = struct{}{}
	}
	return out
}

func sanitizeEnvelopeLabels(raw map[string]string, allowed map[string]struct{}) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	clean := make(map[string]string, len(raw))
	for k, v := range raw {
		key := strings.TrimSpace(k)
		if key == "" || isDeniedLabel(key) {
			continue
		}
		if _, ok := allowed[key]; !ok {
			continue
		}
		if safe, ok := sanitizePlaintextLabelValue(v); ok && safe != "" {
			clean[key] = safe
		}
	}
	if len(clean) == 0 {
		return nil
	}
	return clean
}

func sanitizeEnvelopeLabelValueSets(sets []observabilityv1.LabelValueSet, allowed map[string]struct{}) []observabilityv1.LabelValueSet {
	if len(sets) == 0 {
		return nil
	}
	out := make([]observabilityv1.LabelValueSet, 0, len(sets))
	for _, set := range sets {
		name := strings.TrimSpace(set.Name)
		if name == "" || isDeniedLabel(name) {
			continue
		}
		if _, ok := allowed[name]; !ok {
			continue
		}
		vals := make([]string, 0, len(set.Values))
		for _, v := range set.Values {
			if safe, ok := sanitizePlaintextLabelValue(v); ok && safe != "" {
				vals = append(vals, safe)
			}
		}
		sort.Strings(vals)
		out = append(out, observabilityv1.LabelValueSet{Name: name, Values: vals})
	}
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
