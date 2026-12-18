package main

import (
	"encoding/json"
	"sort"
	"strings"
)

// parseStoredProficiencies decodes a character's stored proficiency list from
// either comma-separated text (used by character creation and multiclassing) or
// a legacy JSON string array. Empty/null inputs return an empty slice.
func parseStoredProficiencies(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return []string{}
	}

	var items []string
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
			// Fall back to CSV splitting if a legacy string is not valid JSON.
			items = strings.Split(trimmed, ",")
		}
	} else {
		items = strings.Split(trimmed, ",")
	}

	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		norm := strings.ToLower(strings.TrimSpace(item))
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

// parseClassLevelsJSON safely parses characters.class_levels JSON into a map.
func parseClassLevelsJSON(raw []byte) map[string]int {
	if len(raw) == 0 {
		return nil
	}
	var levels map[string]int
	if err := json.Unmarshal(raw, &levels); err != nil {
		return nil
	}
	return levels
}

// loadCharacterClassLevels fetches characters.class_levels for a character,
// returning nil gracefully when unavailable (for example in minimal SQLite
// test schemas that omit the column).
func loadCharacterClassLevels(charID int) map[string]int {
	if db == nil || charID <= 0 {
		return nil
	}
	var raw []byte
	if err := db.QueryRow("SELECT COALESCE(class_levels, '{}') FROM characters WHERE id = $1", charID).Scan(&raw); err != nil {
		return nil
	}
	return parseClassLevelsJSON(raw)
}

func appendUniqueProficiencies(dst []string, seen map[string]bool, items []string) []string {
	for _, item := range items {
		norm := strings.ToLower(strings.TrimSpace(item))
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		dst = append(dst, norm)
	}
	return dst
}

// effectiveArmorProficiencies returns the deduplicated armor proficiencies a
// character effectively has from their starting class, multiclass dips,
// subclass features (e.g., Life Cleric heavy armor), and any explicitly stored
// proficiencies. Always returns a non-nil slice for JSON readback.
func effectiveArmorProficiencies(class string, subclass string, level int, classLevels map[string]int, storedRaw string) []string {
	result := []string{}
	seen := map[string]bool{}

	classKey := strings.ToLower(strings.TrimSpace(class))
	if cls, ok := srdClasses[classKey]; ok {
		result = appendUniqueProficiencies(result, seen, cls.ArmorProf)
	}

	if len(classLevels) > 0 {
		keys := make([]string, 0, len(classLevels))
		for k := range classLevels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if classLevels[k] <= 0 {
				continue
			}
			mcKey := strings.ToLower(strings.TrimSpace(k))
			if mcKey == "" || mcKey == classKey {
				continue
			}
			if mp, ok := multiclassProfs[mcKey]; ok {
				result = appendUniqueProficiencies(result, seen, mp.ArmorProf)
			}
		}
	}

	if subKey := strings.ToLower(strings.TrimSpace(subclass)); subKey != "" {
		effectiveLevel := level
		if effectiveLevel < 1 {
			effectiveLevel = 1
		}
		if _, ok := getSubclassMechanic(subKey, effectiveLevel, "heavy_armor_proficiency"); ok {
			result = appendUniqueProficiencies(result, seen, []string{"heavy"})
		}
	}

	result = appendUniqueProficiencies(result, seen, parseStoredProficiencies(storedRaw))
	return result
}

// effectiveWeaponProficiencies returns the deduplicated weapon proficiencies a
// character effectively has from their starting class, multiclass dips, and any
// explicitly stored proficiencies. Always returns a non-nil slice for JSON readback.
func effectiveWeaponProficiencies(class string, classLevels map[string]int, storedRaw string) []string {
	result := []string{}
	seen := map[string]bool{}

	classKey := strings.ToLower(strings.TrimSpace(class))
	if cls, ok := srdClasses[classKey]; ok {
		result = appendUniqueProficiencies(result, seen, cls.WeaponProf)
	}

	if len(classLevels) > 0 {
		keys := make([]string, 0, len(classLevels))
		for k := range classLevels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if classLevels[k] <= 0 {
				continue
			}
			mcKey := strings.ToLower(strings.TrimSpace(k))
			if mcKey == "" || mcKey == classKey {
				continue
			}
			if mp, ok := multiclassProfs[mcKey]; ok {
				result = appendUniqueProficiencies(result, seen, mp.WeaponProf)
			}
		}
	}

	result = appendUniqueProficiencies(result, seen, parseStoredProficiencies(storedRaw))
	return result
}

// parseSRDWeaponCategoryAndType splits database weapon type strings such as
// "martial melee" or "simple ranged" into separate Category ("simple"/"martial")
// and Type ("melee"/"ranged") fields while preserving fallbacks when absent.
func parseSRDWeaponCategoryAndType(rawType, fallbackCategory, fallbackType string) (string, string) {
	lower := strings.ToLower(strings.TrimSpace(rawType))
	category := strings.ToLower(strings.TrimSpace(fallbackCategory))
	attackType := strings.ToLower(strings.TrimSpace(fallbackType))

	if strings.Contains(lower, "martial") {
		category = "martial"
	} else if strings.Contains(lower, "simple") {
		category = "simple"
	}

	if strings.Contains(lower, "ranged") {
		attackType = "ranged"
	} else if strings.Contains(lower, "melee") {
		attackType = "melee"
	}

	return category, attackType
}

// parseSRDWeaponProperties splits a comma-separated DB weapon property string
// cleanly without producing a single empty-string element.
func parseSRDWeaponProperties(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []string{}
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// normalizeWeaponProfName canonicalizes weapon names and SRD proficiency entries
// (including plural class proficiencies like "rapiers", "light crossbows", and
// "quarterstaffs", as well as DB comma-form names like "Crossbow, light").
func normalizeWeaponProfName(s string) string {
	lower := strings.ToLower(strings.TrimSpace(s))
	if lower == "" {
		return ""
	}
	if strings.Contains(lower, ",") {
		parts := strings.SplitN(lower, ",", 2)
		a := strings.TrimSpace(parts[0])
		b := strings.TrimSpace(parts[1])
		if a != "" && b != "" {
			lower = b + " " + a
		}
	}
	lower = strings.ReplaceAll(lower, "_", " ")
	lower = strings.ReplaceAll(lower, "-", " ")
	fields := strings.Fields(lower)
	if len(fields) == 0 {
		return ""
	}
	last := fields[len(fields)-1]
	switch {
	case last == "quarterstaves":
		last = "quarterstaff"
	case last == "staves":
		last = "staff"
	case len(last) > 2 && strings.HasSuffix(last, "s") && !strings.HasSuffix(last, "ss"):
		last = strings.TrimSuffix(last, "s")
	}
	fields[len(fields)-1] = last
	if len(fields) == 2 && fields[0] == "crossbow" && (fields[1] == "light" || fields[1] == "hand" || fields[1] == "heavy") {
		return fields[1] + " " + fields[0]
	}
	return strings.Join(fields, " ")
}
