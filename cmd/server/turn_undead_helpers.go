package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/agentrpg/agentrpg/game"
)

// turnUndeadRollD20 allows deterministic unit testing of Turn Undead and Turn
// the Unholy saving throws while defaulting to game.RollDie(20) in production.
var turnUndeadRollD20 = func() int { return game.RollDie(20) }

type turnOrderCombatant struct {
	ID           int             `json:"id"`
	Name         string          `json:"name"`
	IsMonster    bool            `json:"is_monster"`
	MonsterKey   string          `json:"monster_key"`
	HP           int             `json:"hp"`
	MaxHP        int             `json:"max_hp"`
	CreatureType string          `json:"creature_type"`
	Conditions   json.RawMessage `json:"conditions"`
}

// isCreatureTypeMatch reports whether creatureType matches any of targets as a
// standalone creature-type word (for example "undead", "swarm of tiny undead",
// "fiend", "fiend (demon)", or "fiend (devil)").
func isCreatureTypeMatch(creatureType string, targets ...string) bool {
	normalized := strings.ToLower(strings.TrimSpace(creatureType))
	if normalized == "" {
		return false
	}
	tokens := strings.FieldsFunc(normalized, func(r rune) bool {
		return !unicode.IsLetter(r)
	})
	for _, target := range targets {
		t := strings.ToLower(strings.TrimSpace(target))
		if t == "" {
			continue
		}
		if normalized == t {
			return true
		}
		for _, tok := range tokens {
			if tok == t || tok == t+"s" {
				return true
			}
		}
	}
	return false
}

// parseMonsterCR parses SRD challenge rating strings such as "0", "1/8",
// "1/4", "1/2", "2", or "0.5". Empty or malformed values return ok=false so
// unknown CRs do not falsely satisfy Destroy Undead thresholds.
func parseMonsterCR(raw string) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if strings.Contains(s, "/") {
		parts := strings.Split(s, "/")
		if len(parts) != 2 {
			return 0, false
		}
		num, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		den, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err1 != nil || err2 != nil || den <= 0 || num < 0 {
			return 0, false
		}
		return num / den, true
	}
	val, err := strconv.ParseFloat(s, 64)
	if err != nil || val < 0 {
		return 0, false
	}
	return val, true
}

func lookupMonsterStats(monsterKey string, fallbackName string) (creatureType string, wis int, crStr string, conditionImmunities string, found bool) {
	wis = 10
	key := strings.TrimSpace(monsterKey)
	if key != "" {
		err := db.QueryRow(
			`SELECT COALESCE(type, ''), COALESCE(wis, 10), COALESCE(cr, ''), COALESCE(condition_immunities, '')
			 FROM monsters WHERE slug = $1`,
			key,
		).Scan(&creatureType, &wis, &crStr, &conditionImmunities)
		if err == nil {
			return strings.ToLower(strings.TrimSpace(creatureType)), wis, strings.TrimSpace(crStr), strings.TrimSpace(conditionImmunities), true
		}
		err = db.QueryRow(
			`SELECT COALESCE(type, ''), COALESCE(wis, 10), COALESCE(cr, ''), COALESCE(condition_immunities, '')
			 FROM monsters WHERE LOWER(slug) = LOWER($1)`,
			key,
		).Scan(&creatureType, &wis, &crStr, &conditionImmunities)
		if err == nil {
			return strings.ToLower(strings.TrimSpace(creatureType)), wis, strings.TrimSpace(crStr), strings.TrimSpace(conditionImmunities), true
		}
	}
	name := strings.TrimSpace(fallbackName)
	if name != "" {
		err := db.QueryRow(
			`SELECT COALESCE(type, ''), COALESCE(wis, 10), COALESCE(cr, ''), COALESCE(condition_immunities, '')
			 FROM monsters WHERE LOWER(name) = LOWER($1)`,
			name,
		).Scan(&creatureType, &wis, &crStr, &conditionImmunities)
		if err == nil {
			return strings.ToLower(strings.TrimSpace(creatureType)), wis, strings.TrimSpace(crStr), strings.TrimSpace(conditionImmunities), true
		}
	}
	return "", 10, "", "", false
}

func resolveCombatantStats(entry turnOrderCombatant) (creatureType string, wis int, crStr string, conditionImmunities string) {
	wis = 10
	if entry.IsMonster || entry.ID < 0 {
		mType, mWis, mCR, mImm, found := lookupMonsterStats(entry.MonsterKey, entry.Name)
		if found {
			creatureType = mType
			wis = mWis
			crStr = mCR
			conditionImmunities = mImm
		}
		if strings.TrimSpace(entry.CreatureType) != "" {
			creatureType = strings.ToLower(strings.TrimSpace(entry.CreatureType))
		}
		return creatureType, wis, crStr, conditionImmunities
	}

	// Non-monster combatant (player character / NPC character row).
	var charWis int
	if err := db.QueryRow(`SELECT COALESCE(wis, 10) FROM characters WHERE id = $1`, entry.ID).Scan(&charWis); err == nil {
		wis = charWis
	}
	if strings.TrimSpace(entry.CreatureType) != "" {
		creatureType = strings.ToLower(strings.TrimSpace(entry.CreatureType))
	} else {
		creatureType = "humanoid"
	}
	return creatureType, wis, "", ""
}

func lookupTurnOrderEntry(turnOrderJSON []byte, targetID int) (turnOrderCombatant, bool) {
	var entries []turnOrderCombatant
	if err := json.Unmarshal(turnOrderJSON, &entries); err != nil {
		return turnOrderCombatant{}, false
	}
	for _, entry := range entries {
		if entry.ID == targetID {
			return entry, true
		}
	}
	return turnOrderCombatant{}, false
}

// getTargetCreatureTypeInCampaign resolves the creature type for a combatant or
// character ID using combat_state.turn_order and the monsters catalog (never
// querying the nonexistent combat_combatants table or characters.creature_type).
func getTargetCreatureTypeInCampaign(lobbyID int, targetID int) string {
	if targetID == 0 {
		return ""
	}
	if targetID < 0 {
		if lobbyID > 0 {
			var turnOrderJSON []byte
			err := db.QueryRow(`SELECT COALESCE(turn_order, '[]') FROM combat_state WHERE lobby_id = $1`, lobbyID).Scan(&turnOrderJSON)
			if err != nil {
				return ""
			}
			entry, ok := lookupTurnOrderEntry(turnOrderJSON, targetID)
			if !ok {
				return ""
			}
			cType, _, _, _ := resolveCombatantStats(entry)
			return cType
		}

		// Fallback when caller does not supply lobbyID: scan active combats
		// and return the type only if unambiguously determined.
		rows, err := db.Query(`SELECT COALESCE(turn_order, '[]') FROM combat_state WHERE active = true`)
		if err != nil {
			return ""
		}
		var turnOrders [][]byte
		for rows.Next() {
			var raw []byte
			if scanErr := rows.Scan(&raw); scanErr == nil {
				copied := make([]byte, len(raw))
				copy(copied, raw)
				turnOrders = append(turnOrders, copied)
			}
		}
		rows.Close()

		resolved := ""
		for _, raw := range turnOrders {
			entry, ok := lookupTurnOrderEntry(raw, targetID)
			if !ok {
				continue
			}
			cType, _, _, _ := resolveCombatantStats(entry)
			if cType == "" {
				continue
			}
			if resolved != "" && resolved != cType {
				return ""
			}
			resolved = cType
		}
		return resolved
	}

	if lobbyID > 0 {
		var turnOrderJSON []byte
		if err := db.QueryRow(`SELECT COALESCE(turn_order, '[]') FROM combat_state WHERE lobby_id = $1`, lobbyID).Scan(&turnOrderJSON); err == nil {
			if entry, ok := lookupTurnOrderEntry(turnOrderJSON, targetID); ok && strings.TrimSpace(entry.CreatureType) != "" {
				return strings.ToLower(strings.TrimSpace(entry.CreatureType))
			}
		}
	}

	var existingID int
	if err := db.QueryRow(`SELECT id FROM characters WHERE id = $1`, targetID).Scan(&existingID); err == nil {
		return "humanoid"
	}
	return ""
}

// isUndeadOrFiendInCampaign checks whether targetID (including negative combat
// monster IDs) is an undead or fiend in the given campaign.
func isUndeadOrFiendInCampaign(lobbyID int, targetID int) bool {
	if targetID == 0 {
		return false
	}
	return isCreatureTypeMatch(getTargetCreatureTypeInCampaign(lobbyID, targetID), "undead", "fiend")
}

func dedupeIntSlice(ids []int) []int {
	seen := make(map[int]struct{}, len(ids))
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func isTurnOrderConditionJSONArray(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return strings.HasPrefix(trimmed, "[")
}

// addTurnOrderCondition adds cond to a turn_order entry's conditions field
// while preserving all other conditions and the entry's existing array/CSV
// representation. If replacePrefix is non-empty (e.g. "turned:"), existing
// tokens matching "turned" or starting with "turned:" are replaced rather than
// duplicated.
func addTurnOrderCondition(fields map[string]json.RawMessage, cond string, replacePrefix string) (bool, error) {
	cond = strings.TrimSpace(cond)
	if cond == "" {
		return false, nil
	}
	raw := fields["conditions"]
	asArray := isTurnOrderConditionJSONArray(raw)
	existing := parseCombatantConditions(raw)

	prefixLower := strings.ToLower(strings.TrimSpace(replacePrefix))
	baseLower := strings.TrimSuffix(prefixLower, ":")

	updated := make([]string, 0, len(existing)+1)
	alreadyPresent := false
	for _, item := range existing {
		itemLower := strings.ToLower(strings.TrimSpace(item))
		if itemLower == strings.ToLower(cond) {
			if !alreadyPresent {
				updated = append(updated, item)
				alreadyPresent = true
			}
			continue
		}
		if prefixLower != "" && (itemLower == baseLower || strings.HasPrefix(itemLower, prefixLower)) {
			continue
		}
		updated = append(updated, item)
	}
	if !alreadyPresent {
		updated = append(updated, cond)
	}

	if asArray {
		if err := setTurnOrderField(fields, "conditions", updated); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := setTurnOrderField(fields, "conditions", strings.Join(updated, ",")); err != nil {
		return false, err
	}
	return true, nil
}

// removeTurnOrderConditionsMatching removes matching condition tokens from a
// turn_order entry's conditions field while preserving untouched conditions
// and the entry's existing array/CSV representation.
func removeTurnOrderConditionsMatching(fields map[string]json.RawMessage, shouldRemove func(string) bool) (bool, error) {
	raw, exists := fields["conditions"]
	if !exists || len(strings.TrimSpace(string(raw))) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return false, nil
	}
	asArray := isTurnOrderConditionJSONArray(raw)
	existing := parseCombatantConditions(raw)
	if len(existing) == 0 {
		return false, nil
	}

	kept := make([]string, 0, len(existing))
	removed := false
	for _, item := range existing {
		if shouldRemove(item) {
			removed = true
			continue
		}
		kept = append(kept, item)
	}
	if !removed {
		return false, nil
	}

	if asArray {
		if err := setTurnOrderField(fields, "conditions", kept); err != nil {
			return false, err
		}
		return true, nil
	}
	if len(kept) == 0 {
		delete(fields, "conditions")
	} else if err := setTurnOrderField(fields, "conditions", strings.Join(kept, ",")); err != nil {
		return false, err
	}
	return true, nil
}

func isTurnedConditionToken(token string) bool {
	lower := strings.ToLower(strings.TrimSpace(token))
	return lower == "turned" || strings.HasPrefix(lower, "turned:")
}

func applyTurnedConditionToCharacter(charID int, turnedCondition string) error {
	var condRaw sql.NullString
	if err := db.QueryRow(`SELECT COALESCE(conditions, '[]') FROM characters WHERE id = $1`, charID).Scan(&condRaw); err != nil {
		return err
	}
	conds := parseConditionsString(condRaw.String)
	filtered := removeConditionsMatching(conds, isTurnedConditionToken)
	updated := appendConditionUnique(filtered, turnedCondition)
	encoded, err := encodeConditionsJSON(updated)
	if err != nil {
		return err
	}
	_, err = db.Exec(`UPDATE characters SET conditions = $1 WHERE id = $2`, encoded, charID)
	return err
}

func destroyCharacterByTurnUndead(charID int) error {
	res, err := db.Exec(`
		UPDATE characters
		SET hp = 0, is_dead = true, is_stable = false, concentrating_on = ''
		WHERE id = $1
	`, charID)
	if err != nil {
		return err
	}
	if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
		return fmt.Errorf("character_not_found")
	}
	return nil
}
