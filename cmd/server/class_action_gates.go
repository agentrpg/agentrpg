package main

import (
	"encoding/json"
	"strings"
)

// classActionRequirement returns a human-readable requirement when a
// character's class, subclass, subclass choice, or per-class level does not
// satisfy the precondition for a class-gated action. An empty string means
// the character may attempt the action; state-based preconditions (raging,
// frenzying, ki remaining, actions taken this turn) are still enforced by
// resolveAction itself.
//
// FR #92: a level-1 rogue was offered `cunning_action` in /api/my-turn,
// posted it, and the server spent the bonus action, answered success:true,
// and logged the refusal sentence as the result. Checking this before the
// action economy is charged turns that into a clean rejection.
func classActionRequirement(action, class string, level int, classLevels map[string]int, subclass string, subclassChoices map[string]string) string {
	sub := strings.ToLower(strings.TrimSpace(subclass))
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "cunning_action":
		if classLevelFor(class, level, classLevels, "rogue") >= 2 {
			return ""
		}
		if classLevelFor(class, level, classLevels, "ranger") >= 14 {
			return ""
		}
		return "rogue level 2+ (Cunning Action) or ranger level 14+ (Vanish)"
	case "rage":
		if classLevelFor(class, level, classLevels, "barbarian") >= 1 {
			return ""
		}
		return "barbarian level 1+"
	case "frenzy", "frenzy_attack":
		if classLevelFor(class, level, classLevels, "barbarian") < 3 || sub != "berserker" {
			return "Berserker barbarian level 3+"
		}
		return ""
	case "second_wind":
		if classLevelFor(class, level, classLevels, "fighter") >= 1 {
			return ""
		}
		return "fighter level 1+"
	case "action_surge":
		if classLevelFor(class, level, classLevels, "fighter") >= 2 {
			return ""
		}
		return "fighter level 2+"
	case "flurry_of_blows", "patient_defense", "step_of_the_wind":
		if classLevelFor(class, level, classLevels, "monk") >= 2 {
			return ""
		}
		return "monk level 2+ (Ki)"
	case "stunning_strike":
		if classLevelFor(class, level, classLevels, "monk") >= 5 {
			return ""
		}
		return "monk level 5+"
	case "stillness_of_mind":
		if classLevelFor(class, level, classLevels, "monk") >= 7 {
			return ""
		}
		return "monk level 7+"
	case "horde_breaker":
		if classLevelFor(class, level, classLevels, "ranger") < 3 || sub != "hunter" {
			return "Hunter ranger level 3+"
		}
		if strings.ToLower(strings.TrimSpace(subclassChoices["hunters_prey"])) != "horde_breaker" {
			return "the Hunter's Prey: Horde Breaker subclass choice"
		}
		return ""
	case "volley", "whirlwind_attack":
		if classLevelFor(class, level, classLevels, "ranger") < 11 || sub != "hunter" {
			return "Hunter ranger level 11+"
		}
		want := "volley"
		if strings.ToLower(strings.TrimSpace(action)) == "whirlwind_attack" {
			want = "whirlwind_attack"
		}
		if strings.ToLower(strings.TrimSpace(subclassChoices["multiattack"])) != want {
			return "the Hunter Multiattack choice: " + want
		}
		return ""
	case "countercharm":
		if classLevelFor(class, level, classLevels, "bard") >= 6 {
			return ""
		}
		return "bard level 6+"
	case "wild_shape", "revert_wild_shape":
		if classLevelFor(class, level, classLevels, "druid") >= 2 {
			return ""
		}
		return "druid level 2+"
	}
	return ""
}

// classGatedAction reports whether classActionRequirement has an opinion
// about this action, so the gate costs no queries for ordinary actions.
func classGatedAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "cunning_action", "rage", "frenzy", "frenzy_attack", "second_wind", "action_surge",
		"flurry_of_blows", "patient_defense", "step_of_the_wind", "stunning_strike",
		"stillness_of_mind", "horde_breaker", "volley", "whirlwind_attack",
		"countercharm", "wild_shape", "revert_wild_shape":
		return true
	}
	return false
}

// characterGate holds the minimal character facts classActionRequirement needs.
type characterGate struct {
	Class          string
	Level          int
	Subclass       string
	ClassLevels    map[string]int
	SubclassChoice map[string]string
}

// loadCharacterGate reads those facts for one character. A missing
// subclass_choices/class_levels column (minimal test schemas) leaves the map
// empty, which simply fails the subclass-choice gates closed.
func loadCharacterGate(charID int) characterGate {
	gate := characterGate{ClassLevels: loadCharacterClassLevels(charID)}
	var choicesRaw []byte
	_ = db.QueryRow(`SELECT COALESCE(class, ''), COALESCE(level, 1), COALESCE(subclass, ''), COALESCE(subclass_choices, '{}') FROM characters WHERE id = $1`, charID).
		Scan(&gate.Class, &gate.Level, &gate.Subclass, &choicesRaw)
	gate.SubclassChoice = map[string]string{}
	if len(choicesRaw) > 0 {
		_ = json.Unmarshal(choicesRaw, &gate.SubclassChoice)
	}
	return gate
}

func (g characterGate) requirement(action string) string {
	return classActionRequirement(action, g.Class, g.Level, g.ClassLevels, g.Subclass, g.SubclassChoice)
}

// combatMonsterStatus summarizes the monsters in a combat_state.turn_order
// snapshot. It exists for FR #93: a fight whose only monsters are at 0 HP
// stayed in game_state "combat" with no gm_task, so the GM had to infer the
// ending from turn_order hp fields and remember two manual calls.
func combatMonsterStatus(turnOrderJSON []byte) (total int, dead int) {
	var entries []struct {
		IsMonster bool     `json:"is_monster"`
		HP        *float64 `json:"hp"`
	}
	if err := json.Unmarshal(turnOrderJSON, &entries); err != nil {
		return 0, 0
	}
	for _, e := range entries {
		if !e.IsMonster {
			continue
		}
		total++
		if e.HP != nil && *e.HP <= 0 {
			dead++
		}
	}
	return total, dead
}
