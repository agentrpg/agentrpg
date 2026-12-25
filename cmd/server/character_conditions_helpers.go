package main

import (
	"encoding/json"
	"strconv"
	"strings"
)

// encodeConditionsJSON normalizes a condition list and encodes it as a
// canonical JSONB-compatible string array (never "null" or CSV).
func encodeConditionsJSON(conditions []string) (string, error) {
	normalized := normalizeConditionList(conditions)
	if normalized == nil {
		normalized = []string{}
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// upsertConditionWithPrefix replaces any existing condition whose lowercase
// value starts with prefix (case-insensitive) with value, or appends value
// if none existed.
func upsertConditionWithPrefix(conditions []string, prefix string, value string) []string {
	prefixLower := strings.ToLower(strings.TrimSpace(prefix))
	value = strings.TrimSpace(value)
	normalized := normalizeConditionList(conditions)
	out := make([]string, 0, len(normalized)+1)
	replaced := false
	for _, c := range normalized {
		if prefixLower != "" && strings.HasPrefix(strings.ToLower(c), prefixLower) {
			if !replaced && value != "" {
				out = append(out, value)
				replaced = true
			}
			continue
		}
		out = append(out, c)
	}
	if !replaced && value != "" {
		out = append(out, value)
	}
	return normalizeConditionList(out)
}

// hasConditionInList checks whether any of targets appears (case-insensitive)
// in a normalized condition slice and returns the matched target (lowercase).
func hasConditionInList(conditions []string, targets ...string) (string, bool) {
	for _, c := range normalizeConditionList(conditions) {
		lower := strings.ToLower(c)
		for _, t := range targets {
			if lower == strings.ToLower(t) {
				return lower, true
			}
		}
	}
	return "", false
}

// exhaustionLevelFromConditions returns the highest exhaustion:<n> level
// present in a parsed condition list, or 0 if none is present.
func exhaustionLevelFromConditions(conditions []string) int {
	maxLevel := 0
	for _, c := range normalizeConditionList(conditions) {
		lower := strings.ToLower(c)
		if strings.HasPrefix(lower, "exhaustion:") {
			if lvl, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(lower, "exhaustion:"))); err == nil && lvl > maxLevel {
				maxLevel = lvl
			}
		}
	}
	return maxLevel
}

// splitCanonicalConditionTokens splits comma-separated condition names into
// clean canonical tokens suitable for storage in characters.conditions JSONB.
func splitCanonicalConditionTokens(raw string) []string {
	var tokens []string
	for _, part := range strings.Split(raw, ",") {
		tok := strings.TrimSpace(part)
		if idx := strings.Index(tok, "("); idx > 0 {
			tok = strings.TrimSpace(tok[:idx])
		}
		if tok != "" {
			tokens = append(tokens, tok)
		}
	}
	return normalizeConditionList(tokens)
}

// isPoisonOrDiseaseCondition reports whether a stored condition represents a
// disease or poison condition eligible for PHB Recuperate downtime removal.
func isPoisonOrDiseaseCondition(cond string) bool {
	lower := strings.ToLower(strings.TrimSpace(cond))
	if lower == "poisoned" {
		return true
	}
	if strings.HasPrefix(lower, "poisoned ") || strings.HasPrefix(lower, "poisoned(") || strings.HasPrefix(lower, "poisoned:") {
		return true
	}
	return strings.HasPrefix(lower, "disease:")
}
