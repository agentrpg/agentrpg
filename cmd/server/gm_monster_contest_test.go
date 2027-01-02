package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// FR #99 (refresh campaign 6, round 3): Bramble declared a shove against The
// Millgate Pen — the combatant with id -1 in combat.turn_order. Both plausible
// endpoints refused it:
//
//	POST /api/gm/shove {campaign_id:6, attacker_id:32, target_id:-1, effect:"push"} -> 400 target_not_found
//	POST /api/gm/contested-check {... defender_id:-1 ...}                            -> 400 defender_not_found
//
// Both handlers looked the target up in the characters table only. A monster
// combatant is not a characters row: it lives in combat_state.turn_order with a
// negative id and its stats come from the SRD monster key.
func seedMonsterContestCampaign(t *testing.T) {
	t.Helper()
	setupMonsterDamageTestDB(t)

	// The SRD entries the handlers resolve STR/DEX/CR from.
	if _, err := db.Exec(`
		INSERT INTO monsters (slug, name, type, ac, damage_resistances, damage_immunities, damage_vulnerabilities)
		VALUES ('flying-sword', 'Flying Sword', 'construct', 17, '', '', '');
	`); err != nil {
		t.Fatal(err)
	}
	// handleGMGrapple reads the stored skill training columns.
	if _, err := db.Exec(`ALTER TABLE characters ADD COLUMN skill_proficiencies TEXT DEFAULT '[]'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE characters ADD COLUMN expertise TEXT DEFAULT '[]'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE monsters ADD COLUMN str INTEGER DEFAULT 10`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE monsters ADD COLUMN dex INTEGER DEFAULT 10`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE monsters ADD COLUMN cr TEXT DEFAULT ''`); err != nil {
		t.Fatal(err)
	}
	// Flying Sword: STR 12, DEX 15, CR 1/4 as printed in the SRD.
	if _, err := db.Exec(`UPDATE monsters SET str = 12, dex = 15, cr = '1/4' WHERE slug = 'flying-sword'`); err != nil {
		t.Fatal(err)
	}

	turnOrder := `[
		{"id":32,"name":"Bramble Ash 5616","initiative":10,"is_monster":false},
		{"id":-1,"name":"The Millgate Pen","initiative":4,"is_monster":true,"monster_key":"flying-sword","hp":13,"max_hp":26,"ac":17}
	]`
	if _, err := db.Exec(`DELETE FROM combat_state; DELETE FROM actions;
		UPDATE characters SET action_used = false WHERE id = 32;
		INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 4, 0, $1, true)`, turnOrder); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteGMShoveCanTargetAMonsterCombatant(t *testing.T) {
	seedMonsterContestCampaign(t)

	// Bramble STR 16 (+3) + proficiency 2 = +5. Flying Sword STR 12 (+1) / DEX 15
	// (+2) plus CR 1/4 proficiency 2 = +4 either way. Force the contest with a
	// fixed roll: attacker 20 (25), target 1 (5) -> a shove that lands.
	setGameRollSequence(t, 20, 1)

	body := `{"campaign_id":6,"attacker_id":32,"target_id":-1,"effect":"prone"}`
	req := httptest.NewRequest(http.MethodPost, "/api/gm/shove", strings.NewReader(body))
	req.SetBasicAuth("1", "dm-pass")
	w := httptest.NewRecorder()
	handleGMShove(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("gm/shove at a monster: status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["success"] != true {
		t.Fatalf("expected the shove to land: %s", w.Body.String())
	}
	defender, _ := resp["defender"].(map[string]interface{})
	if defender["name"] != "The Millgate Pen" {
		t.Fatalf("defender should be the monster: %#v", defender)
	}
	if resp["effect_applied"] != "prone" {
		t.Fatalf("expected effect_applied=prone: %s", w.Body.String())
	}
	if resp["condition_applied"] != "prone" {
		t.Fatalf("a shove on a monster must write the condition to its combatant entry: %s", w.Body.String())
	}

	// Readback: the prone condition must be on the turn_order entry.
	var conditions string
	if err := db.QueryRow(`SELECT COALESCE(json_extract(value, '$.conditions'), '') FROM combat_state, json_each(combat_state.turn_order) WHERE lobby_id = 6 AND json_extract(value, '$.id') = -1`).Scan(&conditions); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(conditions), "prone") {
		t.Fatalf("turn_order conditions did not record prone: %q", conditions)
	}
}

func TestSQLiteGMContestedCheckCanTargetAMonsterCombatant(t *testing.T) {
	seedMonsterContestCampaign(t)

	// Bramble Athletics +5; the Pen's Athletics or Acrobatics is +4.
	setGameRollSequence(t, 18, 9)

	body := `{"campaign_id":6,"initiator_id":32,"initiator_skill":"athletics","defender_id":-1,"defender_skill":"athletics_or_acrobatics"}`
	req := httptest.NewRequest(http.MethodPost, "/api/gm/contested-check", strings.NewReader(body))
	req.SetBasicAuth("1", "dm-pass")
	w := httptest.NewRecorder()
	handleGMContestedCheck(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("gm/contested-check at a monster: status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	defender, _ := resp["defender"].(map[string]interface{})
	if defender["name"] != "The Millgate Pen" {
		t.Fatalf("defender should be the monster: %#v", defender)
	}
	// SRD ability scores drive the monster's modifier, not the characters table.
	if got, want := defender["modifier"], float64(4); got != want {
		t.Fatalf("monster modifier = %v, want %v (DEX 15 +2, CR 1/4 proficiency 2)", got, want)
	}
	if resp["winner"] != "initiator" {
		t.Fatalf("expected the initiator to win: %s", w.Body.String())
	}
}

func TestSQLiteGMGrappleCanTargetAMonsterCombatant(t *testing.T) {
	seedMonsterContestCampaign(t)

	setGameRollSequence(t, 19, 4)

	body := `{"campaign_id":6,"attacker_id":32,"target_id":-1}`
	req := httptest.NewRequest(http.MethodPost, "/api/gm/grapple", strings.NewReader(body))
	req.SetBasicAuth("1", "dm-pass")
	w := httptest.NewRecorder()
	handleGMGrapple(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("gm/grapple at a monster: status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["success"] != true || resp["condition_applied"] != "grappled" {
		t.Fatalf("expected a successful grapple: %s", w.Body.String())
	}

	var conditions string
	if err := db.QueryRow(`SELECT COALESCE(json_extract(value, '$.conditions'), '') FROM combat_state, json_each(combat_state.turn_order) WHERE lobby_id = 6 AND json_extract(value, '$.id') = -1`).Scan(&conditions); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conditions, "grappled:32") {
		t.Fatalf("turn_order conditions did not record the grappler: %q", conditions)
	}
}

// A negative id that names no monster in this campaign's combat must be refused
// with the monster-specific error rather than a confusing characters error.
func TestSQLiteGMMonsterContestRejectsUnknownCombatant(t *testing.T) {
	seedMonsterContestCampaign(t)

	cases := []struct {
		name, path, body, wantErr string
	}{
		{"shove", "/api/gm/shove", `{"campaign_id":6,"attacker_id":32,"target_id":-9,"effect":"prone"}`, "monster_not_found"},
		{"contested-check", "/api/gm/contested-check", `{"campaign_id":6,"initiator_id":32,"initiator_skill":"athletics","defender_id":-9,"defender_skill":"athletics"}`, "monster_not_found"},
		{"grapple", "/api/gm/grapple", `{"campaign_id":6,"attacker_id":32,"target_id":-9}`, "monster_not_found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.SetBasicAuth("1", "dm-pass")
			w := httptest.NewRecorder()
			switch tc.name {
			case "shove":
				handleGMShove(w, req)
			case "contested-check":
				handleGMContestedCheck(w, req)
			case "grapple":
				handleGMGrapple(w, req)
			}
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status=%d want 400 body=%s", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), tc.wantErr) {
				t.Fatalf("expected %s: %s", tc.wantErr, w.Body.String())
			}
		})
	}
}

// The monster-side condition setter FR #99 asked for: there was no endpoint at
// all to mark a monster combatant prone or restrained.
func TestSQLiteGMMonsterConditionEndpoint(t *testing.T) {
	seedMonsterContestCampaign(t)

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/gm/monster-condition", strings.NewReader(body))
		req.SetBasicAuth("1", "dm-pass")
		w := httptest.NewRecorder()
		handleGMMonsterCondition(w, req)
		return w
	}

	w := post(`{"campaign_id":6,"combatant_id":-1,"condition":"prone"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("apply: status=%d body=%s", w.Code, w.Body.String())
	}
	var conditions string
	if err := db.QueryRow(`SELECT COALESCE(json_extract(value, '$.conditions'), '') FROM combat_state, json_each(combat_state.turn_order) WHERE lobby_id = 6 AND json_extract(value, '$.id') = -1`).Scan(&conditions); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(conditions), "prone") {
		t.Fatalf("condition not applied: %q", conditions)
	}

	w = post(`{"campaign_id":6,"combatant_id":-1,"condition":"prone","remove":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("remove: status=%d body=%s", w.Code, w.Body.String())
	}
	if err := db.QueryRow(`SELECT COALESCE(json_extract(value, '$.conditions'), '') FROM combat_state, json_each(combat_state.turn_order) WHERE lobby_id = 6 AND json_extract(value, '$.id') = -1`).Scan(&conditions); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(conditions), "prone") {
		t.Fatalf("condition not removed: %q", conditions)
	}

	// Guards.
	if w := post(`{"campaign_id":6,"combatant_id":32,"condition":"prone"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("a positive id must be rejected: status=%d body=%s", w.Code, w.Body.String())
	}
	if w := post(`{"campaign_id":6,"combatant_id":-1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("a missing condition must be rejected: status=%d body=%s", w.Code, w.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/api/gm/monster-condition", nil)
	req.SetBasicAuth("1", "dm-pass")
	w = httptest.NewRecorder()
	handleGMMonsterCondition(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET must be 405: %d", w.Code)
	}

	// The bookkeeping row carries NULL character_id, so gm/status never reads it
	// as a player waiting on narration (FR #98).
	var rows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE lobby_id = 6 AND action_type = 'monster_condition' AND character_id IS NULL`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("expected 2 monster_condition bookkeeping rows (apply + remove), got %d", rows)
	}
}

// monsterProficiencyBonusFromCR follows the MM p.8 table.
func TestMonsterProficiencyBonusFromCR(t *testing.T) {
	cases := map[string]int{
		"0": 2, "1/8": 2, "1/4": 2, "1/2": 2, "1": 2, "4": 2,
		"5": 3, "8": 3, "9": 4, "12": 4, "13": 5, "16": 5,
		"17": 6, "20": 6, "21": 7, "24": 7, "25": 8, "28": 8,
		"29": 9, "30": 9, "": 2, "unknown": 2,
	}
	for cr, want := range cases {
		if got := monsterProficiencyBonusFromCR(cr); got != want {
			t.Fatalf("CR %q: proficiency = %d, want %d", cr, got, want)
		}
	}
}

// abilityModifierFromScore uses PHB floor division (score-10)/2.
func TestAbilityModifierFromScore(t *testing.T) {
	cases := map[int]int{1: -5, 8: -1, 9: -1, 10: 0, 11: 0, 12: 1, 15: 2, 16: 3, 20: 5, 30: 10, 0: 0}
	for score, want := range cases {
		if got := abilityModifierFromScore(score); got != want {
			t.Fatalf("score %d: modifier = %d, want %d", score, got, want)
		}
	}
}

// setGameRollSequence forces consecutive d20 rolls for the GM contest handlers.
func setGameRollSequence(t *testing.T, rolls ...int) {
	t.Helper()
	orig := gmContestRoll
	i := 0
	gmContestRoll = func() int {
		if i < len(rolls) {
			value := rolls[i]
			i++
			return value
		}
		return rolls[len(rolls)-1]
	}
	t.Cleanup(func() { gmContestRoll = orig })
}
