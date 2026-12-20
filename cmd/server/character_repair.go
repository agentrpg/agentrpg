package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/agentrpg/agentrpg/game"
)

var canonical5eSkills = map[string]string{
	"acrobatics":      "acrobatics",
	"animal_handling": "animal handling",
	"arcana":          "arcana",
	"athletics":       "athletics",
	"deception":       "deception",
	"history":         "history",
	"insight":         "insight",
	"intimidation":    "intimidation",
	"investigation":   "investigation",
	"medicine":        "medicine",
	"nature":          "nature",
	"perception":      "perception",
	"performance":     "performance",
	"persuasion":      "persuasion",
	"religion":        "religion",
	"sleight_of_hand": "sleight of hand",
	"stealth":         "stealth",
	"survival":        "survival",
}

var allCanonical5eSkills = []string{
	"acrobatics",
	"animal handling",
	"arcana",
	"athletics",
	"deception",
	"history",
	"insight",
	"intimidation",
	"investigation",
	"medicine",
	"nature",
	"perception",
	"performance",
	"persuasion",
	"religion",
	"sleight of hand",
	"stealth",
	"survival",
}

// normalizeSkillKey canonicalizes a skill name to lowercase underscore form so
// space-, hyphen-, and underscore-delimited names ("Sleight of Hand",
// "sleight-of-hand", "sleight_of_hand") all compare identically.
func normalizeSkillKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", " ")
	s = strings.ReplaceAll(s, "_", " ")
	return strings.Join(strings.Fields(s), "_")
}

// canonicalizeSkillName maps any supported spelling of a 5e skill to its
// canonical display/storage string (e.g. "sleight of hand").
func canonicalizeSkillName(raw string) (string, bool) {
	canon, ok := canonical5eSkills[normalizeSkillKey(raw)]
	return canon, ok
}

// normalizeToolKey canonicalizes tool names (including "Thieves' Tools",
// "thieves tools", "thieves_tools", and "thievestools").
func normalizeToolKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "'", "")
	s = strings.ReplaceAll(s, "’", "")
	s = strings.ReplaceAll(s, "-", " ")
	s = strings.ReplaceAll(s, "_", " ")
	joined := strings.Join(strings.Fields(s), "_")
	if joined == "thievestools" {
		return "thieves_tools"
	}
	return joined
}

func isThievesToolsKey(raw string) bool {
	return normalizeToolKey(raw) == "thieves_tools"
}

// hasNormalizedSkill reports whether raw (CSV or legacy JSON array) contains
// the requested 5e skill using space/hyphen/underscore-insensitive matching.
func hasNormalizedSkill(storedRaw, targetSkill string) bool {
	want := normalizeSkillKey(targetSkill)
	if want == "" {
		return false
	}
	for _, entry := range parseStoredProficiencies(storedRaw) {
		if normalizeSkillKey(entry) == want {
			return true
		}
	}
	return false
}

// hasNormalizedTool reports whether raw (CSV or legacy JSON array) contains
// the requested tool using apostrophe/space/hyphen/underscore-insensitive matching.
func hasNormalizedTool(storedRaw, targetTool string) bool {
	want := normalizeToolKey(targetTool)
	if want == "" {
		return false
	}
	for _, entry := range parseStoredProficiencies(storedRaw) {
		if normalizeToolKey(entry) == want {
			return true
		}
	}
	return false
}

func validateAndNormalizeSkillProficiencies(inputs []string) (string, []string, string, string) {
	out := make([]string, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))
	for _, raw := range inputs {
		canon, ok := canonicalizeSkillName(raw)
		if !ok {
			return "", nil, "invalid_skill_proficiency", fmt.Sprintf("'%s' is not a valid 5e skill", raw)
		}
		key := normalizeSkillKey(canon)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, canon)
	}
	return strings.Join(out, ", "), out, "", ""
}

func validateAndNormalizeToolProficiencies(inputs []string) (string, []string, string, string) {
	out := make([]string, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))
	for _, raw := range inputs {
		trimmed := strings.ToLower(strings.TrimSpace(raw))
		if trimmed == "" {
			return "", nil, "invalid_tool_proficiency", "tool_proficiencies cannot contain empty entries"
		}
		key := normalizeToolKey(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	return strings.Join(out, ", "), out, "", ""
}

func validateAndNormalizeExpertise(inputs, effectiveSkills, effectiveTools []string) (string, []string, string, string) {
	skillSet := make(map[string]bool, len(effectiveSkills))
	for _, s := range effectiveSkills {
		if key := normalizeSkillKey(s); key != "" {
			skillSet[key] = true
		}
	}
	toolSet := make(map[string]bool, len(effectiveTools))
	for _, t := range effectiveTools {
		if key := normalizeToolKey(t); key != "" {
			toolSet[key] = true
		}
	}

	out := make([]string, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))
	for _, raw := range inputs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return "", nil, "invalid_expertise", "expertise cannot contain empty entries"
		}
		if isThievesToolsKey(trimmed) {
			if !seen["thieves_tools"] {
				seen["thieves_tools"] = true
				out = append(out, "thieves_tools")
			}
			continue
		}
		if canon, ok := canonicalizeSkillName(trimmed); ok {
			key := normalizeSkillKey(canon)
			if !skillSet[key] {
				return "", nil, "invalid_expertise", fmt.Sprintf("'%s' requires proficiency in that skill (include it in skill_proficiencies or ensure the character is proficient)", raw)
			}
			if !seen[key] {
				seen[key] = true
				out = append(out, canon)
			}
			continue
		}
		toolKey := normalizeToolKey(trimmed)
		if toolKey != "" && toolSet[toolKey] {
			if !seen[toolKey] {
				seen[toolKey] = true
				out = append(out, strings.ToLower(trimmed))
			}
			continue
		}
		return "", nil, "invalid_expertise", fmt.Sprintf("'%s' is not a valid proficient skill or tool for expertise", raw)
	}
	return strings.Join(out, ", "), out, "", ""
}

func validateExistingExpertiseAgainstSkills(existingExpertise, newSkills, effectiveTools []string) (string, string) {
	if len(existingExpertise) == 0 {
		return "", ""
	}
	skillSet := make(map[string]bool, len(newSkills))
	for _, s := range newSkills {
		if key := normalizeSkillKey(s); key != "" {
			skillSet[key] = true
		}
	}
	toolSet := make(map[string]bool, len(effectiveTools))
	for _, t := range effectiveTools {
		if key := normalizeToolKey(t); key != "" {
			toolSet[key] = true
		}
	}
	for _, exp := range existingExpertise {
		if isThievesToolsKey(exp) {
			continue
		}
		if canon, ok := canonicalizeSkillName(exp); ok {
			if !skillSet[normalizeSkillKey(canon)] {
				return "expertise_requires_proficiency", fmt.Sprintf("existing expertise '%s' would lose its required skill proficiency; keep '%s' or also update expertise", canon, canon)
			}
			continue
		}
		if toolKey := normalizeToolKey(exp); toolKey != "" && toolSet[toolKey] {
			continue
		}
	}
	return "", ""
}

// parseStoredFeats decodes characters.feats from a JSON string array (or CSV fallback).
func parseStoredFeats(raw []byte) []string {
	text := strings.TrimSpace(string(raw))
	if text == "" || strings.EqualFold(text, "null") {
		return nil
	}
	var feats []string
	if strings.HasPrefix(text, "[") {
		if err := json.Unmarshal(raw, &feats); err == nil {
			return feats
		}
	}
	return parseStoredProficiencies(text)
}

// calculateFixedMaxHP computes a character's expected maximum HP using 5e fixed
// HP gains (max hit die at level 1, hitDie/2+1 per additional level, plus CON
// modifier with minimum 1 per level), including multiclass class_levels when
// present, subclass bonus_hp_per_level (e.g. Draconic Resilience), and Tough.
func calculateFixedMaxHP(class, subclass, race string, level, con int, classLevels map[string]int, feats []string) int {
	effectiveLevel := level
	if effectiveLevel < 1 {
		effectiveLevel = 1
	}
	conMod := game.Modifier(con)
	primaryClass := strings.ToLower(strings.TrimSpace(class))

	useMulticlass := false
	if len(classLevels) > 0 {
		sum := 0
		primaryCount := 0
		for cls, lvl := range classLevels {
			if lvl > 0 {
				sum += lvl
				if strings.ToLower(strings.TrimSpace(cls)) == primaryClass {
					primaryCount += lvl
				}
			}
		}
		if sum == effectiveLevel && primaryCount >= 1 {
			useMulticlass = true
		}
	}

	totalHP := 0
	if useMulticlass {
		classes := make([]string, 0, len(classLevels))
		for cls := range classLevels {
			classes = append(classes, cls)
		}
		sort.Strings(classes)

		firstLevelApplied := false
		for _, cls := range classes {
			lvl := classLevels[cls]
			if lvl <= 0 {
				continue
			}
			hitDie := getHitDie(cls)
			perLevel := hitDie/2 + 1 + conMod
			if perLevel < 1 {
				perLevel = 1
			}
			if !firstLevelApplied && strings.ToLower(strings.TrimSpace(cls)) == primaryClass {
				lvl1 := hitDie + conMod
				if lvl1 < 1 {
					lvl1 = 1
				}
				totalHP += lvl1 + (lvl-1)*perLevel
				firstLevelApplied = true
			} else {
				totalHP += lvl * perLevel
			}
		}
	} else {
		hitDie := getHitDie(primaryClass)
		lvl1 := hitDie + conMod
		if lvl1 < 1 {
			lvl1 = 1
		}
		perLevel := hitDie/2 + 1 + conMod
		if perLevel < 1 {
			perLevel = 1
		}
		totalHP = lvl1 + (effectiveLevel-1)*perLevel
	}

	if sub := strings.ToLower(strings.TrimSpace(subclass)); sub != "" {
		if bonusStr, ok := getSubclassMechanic(sub, effectiveLevel, "bonus_hp_per_level"); ok {
			if bonus, err := strconv.Atoi(bonusStr); err == nil && bonus > 0 {
				totalHP += bonus * effectiveLevel
			}
		}
	}

	for _, feat := range feats {
		if strings.EqualFold(strings.TrimSpace(feat), "tough") {
			totalHP += effectiveLevel * 2
			break
		}
	}

	if totalHP < 1 {
		totalHP = 1
	}
	return totalHP
}
