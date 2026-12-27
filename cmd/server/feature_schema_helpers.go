package main

import (
	"database/sql"
	"encoding/json"
	"strings"
)

type monsterLairAction struct {
	Name string `json:"name"`
	Desc string `json:"desc"`
}

// parseClassResourcesUsed decodes characters.class_resources_used JSONB into a
// non-nil map[string]int.
func parseClassResourcesUsed(raw []byte) map[string]int {
	used := make(map[string]int)
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &used)
	}
	if used == nil {
		used = make(map[string]int)
	}
	return used
}

// parseSpellSlotCountMap decodes a JSONB slot usage object (such as
// pact_slots_used or spell_slots_used) and returns both the map and the sum of
// positive expended slots.
func parseSpellSlotCountMap(raw []byte) (map[string]int, int) {
	counts := make(map[string]int)
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &counts)
	}
	if counts == nil {
		counts = make(map[string]int)
	}
	total := 0
	for _, v := range counts {
		if v > 0 {
			total += v
		}
	}
	return counts, total
}

// lookupCombatMonsterTargetStats locates a monster combatant in active
// combat_state.turn_order for lobbyID and resolves its DEX and CON scores from
// the monsters catalog (defaulting to 10 when absent).
func lookupCombatMonsterTargetStats(lobbyID int, targetID int) (name string, monsterKey string, dex int, con int, found bool) {
	dex = 10
	con = 10
	if lobbyID <= 0 {
		return "", "", dex, con, false
	}
	var active bool
	var turnOrderJSON []byte
	err := db.QueryRow(
		`SELECT COALESCE(active, false), COALESCE(turn_order, '[]') FROM combat_state WHERE lobby_id = $1`,
		lobbyID,
	).Scan(&active, &turnOrderJSON)
	if err != nil || !active {
		return "", "", dex, con, false
	}

	var entries []struct {
		ID         int    `json:"id"`
		Name       string `json:"name"`
		IsMonster  bool   `json:"is_monster"`
		MonsterKey string `json:"monster_key"`
		MonsterID  string `json:"monster_id"`
	}
	if err := json.Unmarshal(turnOrderJSON, &entries); err != nil {
		return "", "", dex, con, false
	}

	for _, entry := range entries {
		if entry.ID != targetID {
			continue
		}
		key := strings.TrimSpace(entry.MonsterKey)
		if key == "" {
			key = strings.TrimSpace(entry.MonsterID)
		}
		if !entry.IsMonster && key == "" {
			continue
		}
		name = entry.Name
		monsterKey = key
		found = true
		break
	}
	if !found {
		return "", "", dex, con, false
	}

	if monsterKey != "" {
		if err := db.QueryRow(
			`SELECT COALESCE(dex, 10), COALESCE(con, 10) FROM monsters WHERE slug = $1`,
			monsterKey,
		).Scan(&dex, &con); err == nil {
			return name, monsterKey, dex, con, true
		}
		if err := db.QueryRow(
			`SELECT COALESCE(dex, 10), COALESCE(con, 10) FROM monsters WHERE LOWER(slug) = LOWER($1)`,
			monsterKey,
		).Scan(&dex, &con); err == nil {
			return name, monsterKey, dex, con, true
		}
	}
	if strings.TrimSpace(name) != "" {
		_ = db.QueryRow(
			`SELECT COALESCE(dex, 10), COALESCE(con, 10) FROM monsters WHERE LOWER(name) = LOWER($1)`,
			strings.TrimSpace(name),
		).Scan(&dex, &con)
	}
	return name, monsterKey, dex, con, true
}

// lookupMonsterLairActions fetches predefined lair_actions JSONB for a monster
// by exact slug, case-insensitive slug, or fallback combatant name.
func lookupMonsterLairActions(monsterKey string, fallbackName string) ([]monsterLairAction, error) {
	var raw []byte
	key := strings.TrimSpace(monsterKey)
	var err error
	if key != "" {
		err = db.QueryRow(`SELECT COALESCE(lair_actions, '[]') FROM monsters WHERE slug = $1`, key).Scan(&raw)
		if err == sql.ErrNoRows {
			err = db.QueryRow(`SELECT COALESCE(lair_actions, '[]') FROM monsters WHERE LOWER(slug) = LOWER($1)`, key).Scan(&raw)
		}
	} else {
		err = sql.ErrNoRows
	}
	if err == sql.ErrNoRows && strings.TrimSpace(fallbackName) != "" {
		err = db.QueryRow(`SELECT COALESCE(lair_actions, '[]') FROM monsters WHERE LOWER(name) = LOWER($1)`, strings.TrimSpace(fallbackName)).Scan(&raw)
	}
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var actions []monsterLairAction
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &actions)
	}
	return actions, nil
}

// applyNonNegativeCharacterDamage reduces a character's HP without dropping
// below 0, and sets unconscious / clears stability and concentration when
// positive damage brings HP to 0.
func applyNonNegativeCharacterDamage(charID int, currentHP int, damage int) (int, error) {
	if damage <= 0 {
		return currentHP, nil
	}
	newHP := currentHP - damage
	if newHP < 0 {
		newHP = 0
	}
	if newHP == 0 {
		var rawConds string
		if err := db.QueryRow(`SELECT COALESCE(conditions, '[]') FROM characters WHERE id = $1`, charID).Scan(&rawConds); err != nil {
			return currentHP, err
		}
		conds := upsertConditionWithPrefix(parseConditionsString(rawConds), "unconscious", "unconscious")
		encodedConds, err := encodeConditionsJSON(conds)
		if err != nil {
			return currentHP, err
		}
		_, err = db.Exec(
			`UPDATE characters SET hp = 0, conditions = $1, is_stable = false, concentrating_on = '' WHERE id = $2`,
			encodedConds, charID,
		)
		if err != nil {
			return currentHP, err
		}
		return 0, nil
	}
	_, err := db.Exec(`UPDATE characters SET hp = $1 WHERE id = $2`, newHP, charID)
	if err != nil {
		return currentHP, err
	}
	return newHP, nil
}
