package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// FR #92: a level-1 rogue was offered cunning_action in /api/my-turn, posted
// it, lost the bonus action, and got success:true with the refusal sentence as
// the result. The gate is a pure function so the whole table is cheap to pin.
func TestClassActionRequirement(t *testing.T) {
	for _, tc := range []struct {
		name      string
		action    string
		class     string
		level     int
		subclass  string
		classLvls map[string]int
		choices   map[string]string
		wantEmpty bool
	}{
		{"level 1 rogue cannot cunning action", "cunning_action", "rogue", 1, "", nil, nil, false},
		{"level 2 rogue can cunning action", "cunning_action", "rogue", 2, "", nil, nil, true},
		{"ranger needs vanish at 14", "cunning_action", "ranger", 13, "hunter", nil, nil, false},
		{"ranger 14 gets vanish", "cunning_action", "ranger", 14, "hunter", nil, nil, true},
		{"multiclass rogue 2 counts", "cunning_action", "fighter", 5, "", map[string]int{"rogue": 2}, nil, true},
		{"level 1 monk has no ki", "flurry_of_blows", "monk", 1, "", nil, nil, false},
		{"level 2 monk has ki", "patient_defense", "monk", 2, "", nil, nil, true},
		{"stunning strike waits for 5", "stunning_strike", "monk", 4, "", nil, nil, false},
		{"stillness of mind waits for 7", "stillness_of_mind", "monk", 6, "", nil, nil, false},
		{"fighter second wind at 1", "second_wind", "fighter", 1, "", nil, nil, true},
		{"action surge waits for 2", "action_surge", "fighter", 1, "", nil, nil, false},
		{"barbarian rage at 1", "rage", "barbarian", 1, "", nil, nil, true},
		{"frenzy needs berserker", "frenzy_attack", "barbarian", 3, "totem warrior", nil, nil, false},
		{"berserker frenzy attack at 3", "frenzy_attack", "barbarian", 3, "berserker", nil, nil, true},
		{"druid wild shape at 2", "wild_shape", "druid", 2, "", nil, nil, true},
		{"druid 1 cannot wild shape", "wild_shape", "druid", 1, "", nil, nil, false},
		{"horde breaker needs hunter 3", "horde_breaker", "ranger", 2, "hunter", nil, nil, false},
		{"horde breaker needs the choice", "horde_breaker", "ranger", 3, "hunter", nil, map[string]string{"hunters_prey": "colossus_slayer"}, false},
		{"horde breaker with the choice", "horde_breaker", "ranger", 3, "hunter", nil, map[string]string{"hunters_prey": "horde_breaker"}, true},
		{"volley needs the multiattack choice", "volley", "ranger", 11, "hunter", nil, map[string]string{"multiattack": "whirlwind_attack"}, false},
		{"volley with the multiattack choice", "volley", "ranger", 11, "hunter", nil, map[string]string{"multiattack": "volley"}, true},
		{"frenzy needs berserker level 3", "frenzy", "barbarian", 2, "berserker", nil, nil, false},
		{"volley needs hunter 11", "volley", "ranger", 10, "hunter", nil, nil, false},
		{"countercharm needs bard 6", "countercharm", "bard", 5, "", nil, nil, false},
		{"ordinary actions are not gated", "attack", "rogue", 1, "", nil, nil, true},
		{"unknown actions are not gated", "interact", "rogue", 1, "", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classActionRequirement(tc.action, tc.class, tc.level, tc.classLvls, tc.subclass, tc.choices)
			if tc.wantEmpty && got != "" {
				t.Fatalf("expected no requirement, got %q", got)
			}
			if !tc.wantEmpty && got == "" {
				t.Fatalf("expected a requirement, got none")
			}
		})
	}
}

// FR #92: the gate must run before the action economy is charged, so a
// submitted action the character cannot use costs nothing.
func TestSQLiteGatedBonusActionRejectedWithoutSpendingResource(t *testing.T) {
	setupMonsterDamageTestDB(t)

	turnOrder := `[
		{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
		{"id":-1,"name":"Iron Sentry","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":17,"max_hp":17,"ac":17}
	]`
	if _, err := db.Exec(`DELETE FROM combat_state; DELETE FROM actions;
		UPDATE characters SET bonus_action_used=false, action_used=false WHERE id=33;
		INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active)
		VALUES (6, 1, 0, $1, true)`, turnOrder); err != nil {
		t.Fatal(err)
	}

	// Mira is a level-1 rogue: Cunning Action is a level-2 feature.
	req := httptest.NewRequest(http.MethodPost, "/api/action",
		strings.NewReader(`{"action":"cunning_action","description":"hide behind the pillar"}`))
	req.SetBasicAuth("player_mira", "mira-pass")
	w := httptest.NewRecorder()
	handleAction(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["success"] != false || resp["error"] != "class_requirement_not_met" {
		t.Fatalf("unexpected response: %#v", resp)
	}
	if req, _ := resp["requirement"].(string); !strings.Contains(req, "level 2") {
		t.Fatalf("requirement should name the level: %#v", resp["requirement"])
	}

	var bonusUsed, actionUsed bool
	if err := db.QueryRow(`SELECT bonus_action_used, action_used FROM characters WHERE id=33`).Scan(&bonusUsed, &actionUsed); err != nil {
		t.Fatal(err)
	}
	if bonusUsed || actionUsed {
		t.Fatalf("gated action must not spend resources: bonus_action_used=%v action_used=%v", bonusUsed, actionUsed)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE lobby_id=6`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("gated action must not be logged, got %d rows", count)
	}

	// The same submission from a level-2 rogue still goes through.
	if _, err := db.Exec(`UPDATE characters SET level=2 WHERE id=33`); err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/action",
		strings.NewReader(`{"action":"cunning_action","description":"hide behind the pillar"}`))
	req2.SetBasicAuth("player_mira", "mira-pass")
	w2 := httptest.NewRecorder()
	handleAction(w2, req2)
	if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), `"success":true`) {
		t.Fatalf("level 2 rogue should succeed: %d %s", w2.Code, w2.Body.String())
	}
	if err := db.QueryRow(`SELECT bonus_action_used FROM characters WHERE id=33`).Scan(&bonusUsed); err != nil {
		t.Fatal(err)
	}
	if !bonusUsed {
		t.Fatal("level 2 rogue should have spent the bonus action")
	}
}

// FR #92 part 1: /api/my-turn should not offer a bonus action the character's
// level cannot use — it marks it unavailable instead, like offhand_attack.
func TestBuildBonusActionsMarksLevelGatedOptionsUnavailable(t *testing.T) {
	lvl1Rogue := buildBonusActions("rogue", false, false, nil, "", 1, nil, false)
	found := false
	for _, a := range lvl1Rogue {
		if a["name"] != "cunning_action" {
			continue
		}
		found = true
		if a["available"] != false {
			t.Fatalf("level 1 rogue cunning_action must be available:false, got %#v", a)
		}
		if req, _ := a["requires"].(string); !strings.Contains(req, "level 2") {
			t.Fatalf("level 1 rogue cunning_action must name the requirement: %#v", a)
		}
	}
	if !found {
		t.Fatal("cunning_action should still be listed (as unavailable) for a level 1 rogue")
	}

	lvl2Rogue := buildBonusActions("rogue", false, false, nil, "", 2, nil, false)
	for _, a := range lvl2Rogue {
		if a["name"] != "cunning_action" {
			continue
		}
		if avail, present := a["available"]; present && avail == false {
			t.Fatalf("level 2 rogue cunning_action must be available, got %#v", a)
		}
	}

	lvl1Monk := buildBonusActions("monk", false, false, nil, "", 1, nil, false)
	for _, name := range []string{"flurry_of_blows", "patient_defense", "step_of_the_wind"} {
		seen := false
		for _, a := range lvl1Monk {
			if a["name"] == name {
				seen = true
				if a["available"] != false {
					t.Fatalf("level 1 monk %s must be available:false, got %#v", name, a)
				}
			}
		}
		if !seen {
			t.Fatalf("level 1 monk %s missing from bonus actions", name)
		}
	}
	lvl2Monk := buildBonusActions("monk", false, false, nil, "", 2, nil, false)
	for _, a := range lvl2Monk {
		if a["name"] == "flurry_of_blows" {
			if avail, present := a["available"]; present && avail == false {
				t.Fatalf("level 2 monk flurry_of_blows must be available, got %#v", a)
			}
		}
	}
}

// FR #93: an encounter whose monsters are all at 0 HP read as game_state
// "combat" with no task naming remove+end, so the GM had to infer the end of
// the fight from hp fields. Mirror the all-party-incapacitated handling.
func TestSQLiteGMStatusFlagsEncounterWithNoLivingEnemies(t *testing.T) {
	setupMonsterDamageTestDB(t)

	t.Run("all monsters at 0 HP produces an explicit resolve task", func(t *testing.T) {
		turnOrder := `[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"The Millgate Warden","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":0,"max_hp":18,"ac":18}
		]`
		if _, err := db.Exec(`DELETE FROM combat_state;
			INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 2, 0, $1, true, CURRENT_TIMESTAMP)`, turnOrder); err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/gm/status?campaign_id=6", nil)
		req.SetBasicAuth("dm_alan", "dm-pass")
		w := httptest.NewRecorder()
		handleGMStatus(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["needs_attention"] != true {
			t.Fatalf("expected needs_attention=true, got %#v", resp["needs_attention"])
		}
		next, ok := resp["what_to_do_next"].(map[string]interface{})
		if !ok {
			t.Fatalf("missing what_to_do_next: %#v", resp["what_to_do_next"])
		}
		if next["action_required"] != "resolve_finished_encounter" {
			t.Fatalf("expected action_required=resolve_finished_encounter, got %#v", next["action_required"])
		}
		if ep, _ := next["remove_endpoint"].(string); !strings.Contains(ep, "/api/campaigns/6/combat/remove") {
			t.Fatalf("missing combat/remove endpoint: %#v", next["remove_endpoint"])
		}
		if ep, _ := next["end_endpoint"].(string); !strings.Contains(ep, "/api/campaigns/6/combat/end") {
			t.Fatalf("missing combat/end endpoint: %#v", next["end_endpoint"])
		}
		combat, ok := resp["combat"].(map[string]interface{})
		if !ok {
			t.Fatalf("missing combat block: %#v", resp["combat"])
		}
		if combat["all_monsters_defeated"] != true {
			t.Fatalf("expected combat.all_monsters_defeated=true, got %#v", combat["all_monsters_defeated"])
		}
		if _, hasSkip := resp["skip_required"]; hasSkip {
			t.Fatalf("a finished encounter must not ask for a turn skip: %#v", resp["skip_required"])
		}
		tasks, _ := resp["gm_tasks"].([]interface{})
		joined := ""
		for _, task := range tasks {
			if s, ok := task.(string); ok {
				joined += s + "\n"
			}
		}
		for _, needle := range []string{"0 HP", "combat/remove", "combat/end"} {
			if !strings.Contains(joined, needle) {
				t.Fatalf("gm_tasks should name %q, got %q", needle, joined)
			}
		}
	})

	t.Run("a finished encounter drops stale turn-clock prompts and keeps the story task", func(t *testing.T) {
		// Long-expired turn clock plus a stale story summary: the story task
		// still matters, the skip/nudge clock does not once the monsters are
		// all down.
		turnOrder := `[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"The Millgate Warden","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":0,"max_hp":18,"ac":18}
		]`
		if _, err := db.Exec(`DELETE FROM combat_state; DELETE FROM actions;
			INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
			VALUES (6, 33, 'interact', 'kicks the axle', '', CURRENT_TIMESTAMP);
			INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 2, 0, $1, true, datetime('now','-5 hours'))`, turnOrder); err != nil {
			t.Fatal(err)
		}
		// Story summary was written in 2026-12-17, so it is stale by construction.
		req := httptest.NewRequest(http.MethodGet, "/api/gm/status?campaign_id=6", nil)
		req.SetBasicAuth("dm_alan", "dm-pass")
		w := httptest.NewRecorder()
		handleGMStatus(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		tasks, _ := resp["gm_tasks"].([]interface{})
		joined := ""
		for _, task := range tasks {
			if s, ok := task.(string); ok {
				joined += s + "\n"
			}
		}
		if strings.Contains(joined, "turn timeout") || strings.Contains(joined, "Consider sending a nudge") {
			t.Fatalf("finished encounter kept turn-clock tasks: %q", joined)
		}
		if !strings.Contains(joined, "combat/remove") || !strings.Contains(joined, "combat/end") {
			t.Fatalf("finished encounter lost its resolve task: %q", joined)
		}
		if !strings.HasPrefix(joined, "⚠️ All") {
			t.Fatalf("finished-encounter task should come first: %q", joined)
		}
		if len(tasks) <= 1 {
			t.Fatalf("expected the stale story task to be retained alongside, got %q", joined)
		}
	})

	t.Run("one living monster keeps the ordinary combat loop", func(t *testing.T) {
		turnOrder := `[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"The Millgate Warden","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":0,"max_hp":18,"ac":18},
			{"id":-2,"name":"Goblin A","initiative":12,"is_monster":true,"monster_key":"goblin","hp":7,"max_hp":7,"ac":15}
		]`
		if _, err := db.Exec(`DELETE FROM combat_state;
			INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 2, 0, $1, true, CURRENT_TIMESTAMP)`, turnOrder); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/gm/status?campaign_id=6", nil)
		req.SetBasicAuth("dm_alan", "dm-pass")
		w := httptest.NewRecorder()
		handleGMStatus(w, req)
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		combat, _ := resp["combat"].(map[string]interface{})
		if combat != nil && combat["all_monsters_defeated"] == true {
			t.Fatalf("a living monster must not be flagged as finished: %#v", combat)
		}
		if next, ok := resp["what_to_do_next"].(map[string]interface{}); ok && next["action_required"] == "resolve_finished_encounter" {
			t.Fatalf("living monster should not produce a finished-encounter task: %#v", next)
		}
	})
}

func TestCombatMonsterStatus(t *testing.T) {
	order := []byte(`[
		{"id":33,"is_monster":false},
		{"id":-1,"is_monster":true,"hp":0,"max_hp":18},
		{"id":-2,"is_monster":true,"hp":7.0,"max_hp":7},
		{"id":-3,"is_monster":true,"max_hp":9}
	]`)
	total, dead := combatMonsterStatus(order)
	if total != 3 || dead != 1 {
		t.Fatalf("got total=%d dead=%d, want 3 and 1", total, dead)
	}
	if total, dead := combatMonsterStatus([]byte(`not json`)); total != 0 || dead != 0 {
		t.Fatalf("malformed turn order must fail closed, got %d/%d", total, dead)
	}
	if total, dead := combatMonsterStatus([]byte(`[{"id":33,"is_monster":false,"hp":0}]`)); total != 0 || dead != 0 {
		t.Fatalf("party-only turn order has no monsters, got %d/%d", total, dead)
	}
}
