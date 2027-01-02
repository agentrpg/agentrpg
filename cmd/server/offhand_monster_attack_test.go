package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// FR #97 (refresh campaign 6, round 3): Mira Quickstep was a level 1 rogue
// fighting The Millgate Pen at AC 17 with two daggers. Her main-hand 'attack'
// came back through resolveAttackAction — 13 to hit, MISS, correctly reported.
// Her bonus-action 'offhand_attack' against the same target came back
// "12 to hit. Damage: 2" with success:true and no attack_resolution block:
// handleAction routed only 'attack' to the monster path, so offhand_attack
// rolled the d20, never compared it to AC 17, and never wrote monster HP.
func TestSQLiteOffhandAttackMissesAgainstMonsterAC(t *testing.T) {
	setupMonsterDamageTestDB(t)
	withExtendedSRDWeapons(t)

	turnOrder := `[
		{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
		{"id":-1,"name":"The Millgate Pen","initiative":4,"is_monster":true,"monster_key":"flying-sword","hp":13,"max_hp":26,"ac":17}
	]`
	if _, err := db.Exec(`ALTER TABLE characters ADD COLUMN equipped_off_hand TEXT DEFAULT ''; ALTER TABLE characters ADD COLUMN inventory TEXT DEFAULT '[]';
		DELETE FROM combat_state; DELETE FROM actions;
		UPDATE characters SET action_used = true, bonus_action_used = false, sneak_attack_used = true, equipped_main_hand = 'dagger', equipped_off_hand = 'dagger' WHERE id = 33;
		INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 4, 0, $1, true)`, turnOrder); err != nil {
		t.Fatal(err)
	}
	// Mira: +3 DEX (16) +2 proficiency = +5. Roll 12 -> 17... use 11 -> 16 vs AC 17: MISS.
	stubCombatRolls(t, 11, 2)

	body := `{"action":"offhand_attack","target_combatant_id":-1,"weapon":"dagger","description":"I snap a second dagger at the Pen's open seam."}`
	req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(body))
	req.SetBasicAuth("player_mira", "mira-pass")
	w := httptest.NewRecorder()
	handleAction(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	result, _ := resp["result"].(string)
	if !strings.Contains(result, "MISS") {
		t.Fatalf("offhand attack below monster AC must report a MISS, got: %s", result)
	}
	if strings.Contains(result, "Damage:") {
		t.Fatalf("a missed offhand attack must not report damage: %s", result)
	}

	resMap, ok := resp["attack_resolution"].(map[string]interface{})
	if !ok {
		t.Fatalf("offhand_attack against a monster must return an attack_resolution block: %s", w.Body.String())
	}
	if resMap["hit"] != false || resMap["target_ac"] != float64(17) || resMap["attack_kind"] != "offhand_attack" {
		t.Fatalf("unexpected attack_resolution: %#v", resMap)
	}
	if resMap["hp_before"] != float64(13) || resMap["hp_after"] != float64(13) {
		t.Fatalf("a miss must not change monster HP: %#v", resMap)
	}

	// The combatant is untouched in stored state, and the bonus action is spent.
	var hpAfter int
	if err := db.QueryRow(`SELECT json_extract(value, '$.hp') FROM combat_state, json_each(combat_state.turn_order) WHERE lobby_id = 6 AND json_extract(value, '$.id') = -1`).Scan(&hpAfter); err != nil {
		t.Fatal(err)
	}
	if hpAfter != 13 {
		t.Fatalf("stored monster HP = %d, want 13", hpAfter)
	}
	var bonusUsed bool
	_ = db.QueryRow(`SELECT bonus_action_used FROM characters WHERE id = 33`).Scan(&bonusUsed)
	if !bonusUsed {
		t.Fatal("the bonus action should be spent even on a miss")
	}
}

// A hit must land on the combatant's HP, with the off-hand's own damage rule:
// no ability modifier unless the character has the Two-Weapon Fighting style.
func TestSQLiteOffhandAttackHitAppliesMonsterDamage(t *testing.T) {
	setupMonsterDamageTestDB(t)
	withExtendedSRDWeapons(t)

	turnOrder := `[
		{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
		{"id":-1,"name":"The Millgate Pen","initiative":4,"is_monster":true,"monster_key":"flying-sword","hp":13,"max_hp":26,"ac":17}
	]`
	if _, err := db.Exec(`ALTER TABLE characters ADD COLUMN equipped_off_hand TEXT DEFAULT ''; ALTER TABLE characters ADD COLUMN inventory TEXT DEFAULT '[]';
		DELETE FROM combat_state; DELETE FROM actions;
		UPDATE characters SET action_used = true, bonus_action_used = false, sneak_attack_used = true, fighting_styles = '[]', equipped_main_hand = 'dagger', equipped_off_hand = 'dagger' WHERE id = 33;
		INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 4, 0, $1, true)`, turnOrder); err != nil {
		t.Fatal(err)
	}
	// +5 to hit; natural 20 rolls 25 vs AC 17. Even a plain hit works: use 12 -> 17,
	// which meets AC 17 exactly.
	stubCombatRolls(t, 12, 3)

	body := `{"action":"offhand_attack","target_combatant_id":-1,"weapon":"dagger","description":"I drive the second dagger into the seam."}`
	req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(body))
	req.SetBasicAuth("player_mira", "mira-pass")
	w := httptest.NewRecorder()
	handleAction(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	result, _ := resp["result"].(string)
	if strings.Contains(result, "MISS") || !strings.Contains(result, "HIT") {
		t.Fatalf("17 vs AC 17 is a hit, got: %s", result)
	}
	resMap, ok := resp["attack_resolution"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing attack_resolution: %s", w.Body.String())
	}
	// Off-hand damage is 1d4 only (no DEX) without the Two-Weapon Fighting style.
	if resMap["damage_applied"] != float64(3) {
		t.Fatalf("off-hand damage should be 3 with no ability modifier, got %#v", resMap["damage_applied"])
	}
	if resMap["hp_before"] != float64(13) || resMap["hp_after"] != float64(10) {
		t.Fatalf("unexpected hp movement: %#v", resMap)
	}
}

// A character without the Attack action this turn is still refused, and the
// refusal must not reach the monster: no attack_resolution, no HP change.
func TestSQLiteOffhandAttackRequiresAttackActionFirst(t *testing.T) {
	setupMonsterDamageTestDB(t)
	withExtendedSRDWeapons(t)

	turnOrder := `[
		{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
		{"id":-1,"name":"The Millgate Pen","initiative":4,"is_monster":true,"monster_key":"flying-sword","hp":13,"max_hp":26,"ac":17}
	]`
	if _, err := db.Exec(`ALTER TABLE characters ADD COLUMN equipped_off_hand TEXT DEFAULT ''; ALTER TABLE characters ADD COLUMN inventory TEXT DEFAULT '[]';
		DELETE FROM combat_state; DELETE FROM actions;
		UPDATE characters SET action_used = false, bonus_action_used = false, equipped_main_hand = 'dagger', equipped_off_hand = 'dagger' WHERE id = 33;
		INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 4, 0, $1, true)`, turnOrder); err != nil {
		t.Fatal(err)
	}

	body := `{"action":"offhand_attack","target_combatant_id":-1,"weapon":"dagger","description":"I stab with the off hand."}`
	req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(body))
	req.SetBasicAuth("player_mira", "mira-pass")
	w := httptest.NewRecorder()
	handleAction(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	result, _ := resp["result"].(string)
	if !strings.Contains(result, "Two-Weapon Fighting requires taking the Attack action first") {
		t.Fatalf("expected the Attack-action-first refusal, got: %s", result)
	}
	if _, hasResolution := resp["attack_resolution"]; hasResolution {
		t.Fatalf("a refused off-hand attack must not resolve against the monster: %s", w.Body.String())
	}
	var hpAfter int
	if err := db.QueryRow(`SELECT json_extract(value, '$.hp') FROM combat_state, json_each(combat_state.turn_order) WHERE lobby_id = 6 AND json_extract(value, '$.id') = -1`).Scan(&hpAfter); err != nil {
		t.Fatal(err)
	}
	if hpAfter != 13 {
		t.Fatalf("a refused off-hand attack changed monster HP to %d", hpAfter)
	}
}
