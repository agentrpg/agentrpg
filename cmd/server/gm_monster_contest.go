package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/agentrpg/agentrpg/game"
)

// gmContestRoll is the d20 source for the GM shove / grapple / contested-check
// contests. It is a package-level hook so tests can force a deterministic
// winner instead of asserting on a random roll.
var gmContestRoll = func() int { return game.RollDie(20) }

// monsterProficiencyBonusFromCR returns the proficiency bonus a 5e monster's
// challenge rating implies (MM p.8). The character handlers in this server add
// game.ProficiencyBonus(level) to every skill check without checking training,
// so the monster side mirrors that convention rather than under-rolling.
func monsterProficiencyBonusFromCR(cr string) int {
	value := 0.0
	trimmed := strings.TrimSpace(cr)
	if strings.Contains(trimmed, "/") {
		parts := strings.SplitN(trimmed, "/", 2)
		num, errNum := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		den, errDen := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if errNum == nil && errDen == nil && den != 0 {
			value = num / den
		}
	} else if parsed, err := strconv.ParseFloat(trimmed, 64); err == nil {
		value = parsed
	}
	switch {
	case value <= 4:
		return 2
	case value <= 8:
		return 3
	case value <= 12:
		return 4
	case value <= 16:
		return 5
	case value <= 20:
		return 6
	case value <= 24:
		return 7
	case value <= 28:
		return 8
	default:
		return 9
	}
}

// combatMonsterContestStats are the ability scores a contest needs for a
// monster combatant. level is the CR-derived proficiency bonus.
type combatMonsterContestStats struct {
	CombatantID int
	Name        string
	MonsterKey  string
	Str         int
	Dex         int
	Proficiency int
	Conditions  []string
}

// loadCombatMonsterContestStats resolves a negative combatant id from the
// campaign's live combat_state.turn_order, reading STR/DEX and CR from the SRD
// monster catalog. It returns an error code the handlers can answer with:
// "no_active_combat", "monster_not_found", or "monster_stats_unavailable".
func loadCombatMonsterContestStats(campaignID, combatantID int) (*combatMonsterContestStats, string) {
	var active bool
	var turnOrderJSON []byte
	if err := db.QueryRow(`SELECT active, turn_order FROM combat_state WHERE lobby_id = $1`, campaignID).
		Scan(&active, &turnOrderJSON); err != nil || !active {
		return nil, "no_active_combat"
	}
	target, targetErr, _ := findCombatMonsterTarget(turnOrderJSON, combatantID, "", "", false, false)
	if targetErr != "" || target == nil {
		return nil, "monster_not_found"
	}

	stats := &combatMonsterContestStats{
		CombatantID: target.ID,
		Name:        target.Name,
		MonsterKey:  target.MonsterKey,
		Str:         10,
		Dex:         10,
		Proficiency: 2,
		Conditions:  target.Conditions,
	}

	var cr string
	lookup := func(query string, arg interface{}) error {
		return db.QueryRow(query, arg).Scan(&stats.Str, &stats.Dex, &cr)
	}
	found := false
	if key := strings.TrimSpace(target.MonsterKey); key != "" {
		if err := lookup(`SELECT COALESCE(str, 10), COALESCE(dex, 10), COALESCE(cr, '') FROM monsters WHERE slug = $1`, key); err == nil {
			found = true
		} else if err := lookup(`SELECT COALESCE(str, 10), COALESCE(dex, 10), COALESCE(cr, '') FROM monsters WHERE LOWER(slug) = LOWER($1)`, key); err == nil {
			found = true
		}
	}
	if !found {
		if name := strings.TrimSpace(target.Name); name != "" {
			if err := lookup(`SELECT COALESCE(str, 10), COALESCE(dex, 10), COALESCE(cr, '') FROM monsters WHERE LOWER(name) = LOWER($1)`, name); err == nil {
				found = true
			}
		}
	}
	if !found {
		return nil, "monster_stats_unavailable"
	}
	stats.Proficiency = monsterProficiencyBonusFromCR(cr)
	return stats, ""
}

// monsterContestModifier resolves a skill or ability name against a monster's
// ability scores. It mirrors the character calcMod above: every skill adds the
// proficiency bonus, raw abilities do not.
func monsterContestModifier(skill string, stats *combatMonsterContestStats) (int, string) {
	switch strings.ToLower(strings.TrimSpace(skill)) {
	case "athletics":
		return abilityModifierFromScore(stats.Str) + stats.Proficiency, "Athletics"
	case "acrobatics", "sleight_of_hand", "sleightofhand", "stealth":
		return abilityModifierFromScore(stats.Dex) + stats.Proficiency, "Acrobatics"
	case "str", "strength":
		return abilityModifierFromScore(stats.Str), "Strength"
	case "dex", "dexterity":
		return abilityModifierFromScore(stats.Dex), "Dexterity"
	}
	// Monster stat blocks in this catalog expose only STR/DEX reliably; fall
	// back to the higher of the two rather than silently rolling +0.
	strMod := abilityModifierFromScore(stats.Str)
	dexMod := abilityModifierFromScore(stats.Dex)
	if strMod >= dexMod {
		return strMod + stats.Proficiency, "Athletics"
	}
	return dexMod + stats.Proficiency, "Acrobatics"
}

// abilityModifierFromScore is the PHB floor-divided ability modifier. It
// delegates to game.Modifier so odd scores below 10 floor rather than truncate.
func abilityModifierFromScore(score int) int {
	if score <= 0 {
		score = 10
	}
	return game.Modifier(score)
}

// setCombatMonsterCondition writes a condition token onto a monster combatant
// in combat_state.turn_order, preserving every other field and the entry's
// existing conditions representation. FR #99: shove and grapple could only
// write characters.conditions, so a successful shove on a monster left no
// prone state behind and there was no endpoint at all to mark one.
func setCombatMonsterCondition(campaignID, combatantID int, cond string) (bool, error) {
	if combatantID >= 0 {
		return false, fmt.Errorf("must_be_monster_combatant")
	}
	cond = strings.TrimSpace(cond)
	if cond == "" {
		return false, fmt.Errorf("condition_required")
	}
	unlock := lockCampaignCombat(campaignID)
	defer unlock()

	var active bool
	var turnOrderJSON []byte
	if err := db.QueryRow(`SELECT active, turn_order FROM combat_state WHERE lobby_id = $1`, campaignID).
		Scan(&active, &turnOrderJSON); err != nil || !active {
		return false, fmt.Errorf("no_active_combat")
	}
	if target, targetErr, _ := findCombatMonsterTarget(turnOrderJSON, combatantID, "", "", false, false); targetErr != "" || target == nil {
		return false, fmt.Errorf("monster_not_found")
	}
	updated, found, err := mutateTurnOrderEntryFields(turnOrderJSON, combatantID, func(fields map[string]json.RawMessage) (bool, error) {
		return addTurnOrderCondition(fields, cond, "")
	})
	if err != nil {
		return false, err
	}
	if !found {
		return false, fmt.Errorf("monster_not_found")
	}
	res, err := db.Exec(`UPDATE combat_state SET turn_order = $1 WHERE lobby_id = $2 AND active = true`, string(updated), campaignID)
	if err != nil {
		return false, err
	}
	if rows, raErr := res.RowsAffected(); raErr == nil && rows == 0 {
		return false, fmt.Errorf("no_active_combat")
	}
	return true, nil
}

// combatMonsterNameOrID is a small display helper for error messages.
func combatMonsterLabel(name string, id int) string {
	if strings.TrimSpace(name) != "" {
		return name
	}
	return fmt.Sprintf("combatant %d", id)
}
