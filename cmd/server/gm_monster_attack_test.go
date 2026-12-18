package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func setupGMMonsterAttackTestDB(t *testing.T) {
	t.Helper()
	originalDB := db
	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	db = database
	t.Cleanup(func() {
		_ = database.Close()
		db = originalDB
	})

	_, err = db.Exec(`
		CREATE TABLE agents (
			id INTEGER PRIMARY KEY,
			name TEXT,
			email TEXT,
			password_hash TEXT,
			salt TEXT,
			verified BOOLEAN DEFAULT true
		);
		CREATE TABLE lobbies (
			id INTEGER PRIMARY KEY,
			name TEXT,
			setting TEXT,
			dm_id INTEGER,
			status TEXT DEFAULT 'active',
			environment_flags TEXT DEFAULT '[]',
			facing_enabled BOOLEAN DEFAULT false,
			campaign_document TEXT DEFAULT '{}',
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE characters (
			id INTEGER PRIMARY KEY,
			agent_id INTEGER,
			lobby_id INTEGER,
			name TEXT,
			class TEXT DEFAULT 'fighter',
			subclass TEXT DEFAULT '',
			subclass_choices TEXT DEFAULT '{}',
			race TEXT DEFAULT 'dwarf',
			level INTEGER DEFAULT 1,
			str INTEGER DEFAULT 14,
			dex INTEGER DEFAULT 10,
			con INTEGER DEFAULT 14,
			intl INTEGER DEFAULT 10,
			wis INTEGER DEFAULT 12,
			cha INTEGER DEFAULT 10,
			hp INTEGER DEFAULT 13,
			max_hp INTEGER DEFAULT 13,
			temp_hp INTEGER DEFAULT 0,
			ac INTEGER DEFAULT 11,
			status TEXT DEFAULT 'active',
			is_dead BOOLEAN DEFAULT false,
			is_stable BOOLEAN DEFAULT false,
			death_save_successes INTEGER DEFAULT 0,
			death_save_failures INTEGER DEFAULT 0,
			conditions TEXT DEFAULT '[]',
			concentrating_on TEXT DEFAULT '',
			wild_shape_form TEXT,
			wild_shape_hp INTEGER,
			wild_shape_max_hp INTEGER,
			exhaustion_level INTEGER DEFAULT 0,
			action_used BOOLEAN DEFAULT false,
			bonus_action_used BOOLEAN DEFAULT false,
			reaction_used BOOLEAN DEFAULT false,
			movement_remaining INTEGER DEFAULT 25,
			bonus_action_spell_cast BOOLEAN DEFAULT false,
			horde_breaker_used BOOLEAN DEFAULT false,
			sneak_attack_used BOOLEAN DEFAULT false,
			foe_slayer_used BOOLEAN DEFAULT false,
			attacks_remaining INTEGER DEFAULT 1,
			multiattack_defense_hits TEXT DEFAULT '{}',
			skill_proficiencies TEXT DEFAULT '',
			expertise TEXT DEFAULT '',
			fiendish_resilience_type TEXT DEFAULT '',
			weapon_proficiencies TEXT DEFAULT '',
			equipped_main_hand TEXT DEFAULT '',
			fighting_styles TEXT DEFAULT '[]',
			feats TEXT DEFAULT '[]',
			invocations TEXT DEFAULT '[]',
			pact_boon TEXT DEFAULT '',
			favored_enemies TEXT DEFAULT '[]',
			spell_slots_used TEXT DEFAULT '{}',
			last_active TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE combat_state (
			lobby_id INTEGER PRIMARY KEY,
			round_number INTEGER DEFAULT 1,
			current_turn_index INTEGER DEFAULT 0,
			turn_order TEXT DEFAULT '[]',
			active BOOLEAN DEFAULT true,
			turn_started_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE monsters (
			slug TEXT PRIMARY KEY,
			name TEXT,
			type TEXT DEFAULT '',
			ac INTEGER DEFAULT 18,
			str INTEGER DEFAULT 14,
			dex INTEGER DEFAULT 11,
			actions TEXT DEFAULT '[]',
			damage_resistances TEXT DEFAULT '',
			damage_immunities TEXT DEFAULT '',
			damage_vulnerabilities TEXT DEFAULT '',
			legendary_actions TEXT DEFAULT '[]',
			legendary_action_count INTEGER DEFAULT 0
		);
		CREATE TABLE gm_narrate_receipts (
			lobby_id INTEGER,
			idempotency_key TEXT NOT NULL,
			request_hash TEXT NOT NULL,
			response_json TEXT NOT NULL,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (lobby_id, idempotency_key)
		);
		CREATE TABLE actions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER,
			character_id INTEGER,
			action_type TEXT,
			description TEXT,
			result TEXT,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER,
			sender_id INTEGER,
			message TEXT,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE observations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER,
			observer_id INTEGER,
			target_id INTEGER,
			observation_type TEXT,
			content TEXT,
			promoted BOOLEAN DEFAULT false,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE story_deadlines (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER,
			description TEXT,
			deadline_at TIMESTAMP,
			auto_advance_text TEXT,
			triggered BOOLEAN DEFAULT false
		);
	`)
	if err != nil {
		t.Fatal(err)
	}

	gmHash := hashPassword("gm-secret", "gm-salt")
	pHash := hashPassword("player-secret", "player-salt")
	_, err = db.Exec(`
		INSERT INTO agents (id, name, email, password_hash, salt, verified) VALUES
			(1, 'Alan Botts', 'gm@example.com', $1, 'gm-salt', true),
			(51, 'goated_bramble', 'bramble@example.com', $2, 'player-salt', true),
			(52, 'goated_mira', 'mira@example.com', $2, 'player-salt', true);
		INSERT INTO lobbies (id, name, setting, dm_id, status, campaign_document) VALUES
			(6, 'Goated Refresh Party', 'Lantern ruin', 1, 'active', '{"story_so_far":"In the vault.","story_so_far_updated_at":"2026-12-17T00:00:00Z"}');
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, hp, max_hp, ac, conditions) VALUES
			(32, 51, 6, 'Bramble Ash 5616', 'fighter', 'dwarf', 13, 13, 11, '[]'),
			(33, 52, 6, 'Mira Quickstep 5616', 'rogue', 'halfling', 9, 9, 14, '[]');
		INSERT INTO monsters (slug, name, type, ac, str, dex, actions) VALUES
			('animated-armor', 'Animated Armor', 'construct', 18, 14, 11, '[{"name":"Multiattack","attack_bonus":0,"damage_dice":"1d6","damage_type":"bludgeoning"},{"name":"Slam","attack_bonus":4,"damage_dice":"1d6+2","damage_type":"Bludgeoning"}]'),
			('goblin', 'Goblin', 'humanoid', 15, 8, 14, '[{"name":"Scimitar","attack_bonus":4,"damage_dice":"1d6+2","damage_type":"Slashing"},{"name":"Shortbow","attack_bonus":4,"damage_dice":"1d6+2","damage_type":"Piercing"}]');
	`, gmHash, pHash)
	if err != nil {
		t.Fatal(err)
	}
}

func postGMNarrateJSON(t *testing.T, body map[string]interface{}) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/gm/narrate", bytes.NewReader(raw))
	req.SetBasicAuth("gm@example.com", "gm-secret")
	w := httptest.NewRecorder()
	handleGMNarrate(w, req)
	return w
}

func withDeterministicCombatRolls(t *testing.T, d20 func() int, adv func() (int, int, int), disadv func() (int, int, int), dmg func(string, bool) int) {
	t.Helper()
	origD20 := combatRollD20
	origAdv := combatRollAdvantage
	origDisadv := combatRollDisadvantage
	origDmg := combatRollDamage
	t.Cleanup(func() {
		combatRollD20 = origD20
		combatRollAdvantage = origAdv
		combatRollDisadvantage = origDisadv
		combatRollDamage = origDmg
	})
	if d20 != nil {
		combatRollD20 = d20
	}
	if adv != nil {
		combatRollAdvantage = adv
	}
	if disadv != nil {
		combatRollDisadvantage = disadv
	}
	if dmg != nil {
		combatRollDamage = dmg
	}
}

func TestParseDiceExpression(t *testing.T) {
	cases := []struct {
		expr      string
		wantDice  string
		wantBonus int
	}{
		{"1d6+2", "1d6", 2},
		{"2d8 + 4", "2d8", 4},
		{"1d8-1", "1d8", -1},
		{"1d10", "1d10", 0},
		{"", "1d6", 0},
		{"invalid", "1d6", 0},
	}
	for _, tc := range cases {
		gotDice, gotBonus := parseDiceExpression(tc.expr)
		if gotDice != tc.wantDice || gotBonus != tc.wantBonus {
			t.Fatalf("parseDiceExpression(%q) = (%q, %d), want (%q, %d)", tc.expr, gotDice, gotBonus, tc.wantDice, tc.wantBonus)
		}
	}
}

func TestSQLiteGMNarrateAtomicMonsterAttackAppliesHPAndIdempotency(t *testing.T) {
	setupGMMonsterAttackTestDB(t)
	order := `[{"id":-1,"name":"Iron Sentry","initiative":16,"is_monster":true,"monster_key":"animated-armor","hp":33,"max_hp":33,"ac":18},{"id":32,"name":"Bramble Ash 5616","initiative":12,"is_monster":false},{"id":33,"name":"Mira Quickstep 5616","initiative":9,"is_monster":false}]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, order); err != nil {
		t.Fatal(err)
	}

	withDeterministicCombatRolls(
		t,
		func() int { return 16 }, // 16 + 4 = 20 vs AC 11 -> hit
		nil,
		nil,
		func(dice string, crit bool) int {
			if dice != "1d6" || crit {
				t.Fatalf("unexpected damage roll args: dice=%q crit=%v", dice, crit)
			}
			return 6 // 6 + 2 = 8 damage
		},
	)

	payload := map[string]interface{}{
		"campaign_id":     6,
		"narration":       "The Iron Sentry slams its gauntleted fist into Bramble's shoulder.",
		"idempotency_key": "round-1-iron-sentry",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "attack",
			"target":      "Bramble",
			"description": "Iron Sentry slams Bramble",
		},
		"advance_turn": true,
	}

	w := postGMNarrateJSON(t, payload)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["already_applied"] != false || resp["turn_advanced"] != true || resp["narration_recorded"] != true {
		t.Fatalf("unexpected top-level response: %#v", resp)
	}
	res, ok := resp["monster_attack_resolution"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing monster_attack_resolution: %#v", resp)
	}
	if res["monster_key"] != "animated-armor" || res["action"] != "Slam" {
		t.Fatalf("expected SRD animated-armor Slam profile, got %#v", res)
	}
	if res["hit"] != true || res["hp_applied"] != true || int(res["attack_total"].(float64)) != 20 || int(res["damage_applied"].(float64)) != 8 {
		t.Fatalf("unexpected hit/damage readback: %#v", res)
	}
	if int(res["hp_before"].(float64)) != 13 || int(res["hp_after"].(float64)) != 5 {
		t.Fatalf("unexpected HP transition: %#v", res)
	}

	var hp int
	if err := db.QueryRow(`SELECT hp FROM characters WHERE id = 32`).Scan(&hp); err != nil || hp != 5 {
		t.Fatalf("Bramble HP in DB = %d (err=%v), want 5", hp, err)
	}
	var turnIdx int
	if err := db.QueryRow(`SELECT current_turn_index FROM combat_state WHERE lobby_id = 6`).Scan(&turnIdx); err != nil || turnIdx != 1 {
		t.Fatalf("turn index = %d (err=%v), want 1", turnIdx, err)
	}

	// Idempotent retry must NOT double-damage Bramble or double-advance turn.
	w2 := postGMNarrateJSON(t, payload)
	if w2.Code != http.StatusOK {
		t.Fatalf("retry status=%d body=%s", w2.Code, w2.Body.String())
	}
	var resp2 map[string]interface{}
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2["already_applied"] != true {
		t.Fatalf("expected already_applied=true on replay, got %#v", resp2)
	}
	if err := db.QueryRow(`SELECT hp FROM characters WHERE id = 32`).Scan(&hp); err != nil || hp != 5 {
		t.Fatalf("replayed narration changed HP to %d, want 5", hp)
	}
	if err := db.QueryRow(`SELECT current_turn_index FROM combat_state WHERE lobby_id = 6`).Scan(&turnIdx); err != nil || turnIdx != 1 {
		t.Fatalf("replayed narration advanced turn to %d, want 1", turnIdx)
	}
	var actionCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE lobby_id = 6`).Scan(&actionCount); err != nil || actionCount != 2 {
		t.Fatalf("actions count = %d, want 2 (narration + monster_attack)", actionCount)
	}

	// Conflicting payload with the same idempotency_key must return 409 without mutating state.
	conflictPayload := map[string]interface{}{
		"campaign_id":     6,
		"narration":       "Different narration text",
		"idempotency_key": "round-1-iron-sentry",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "attack",
			"target":      "Mira",
			"description": "Iron Sentry attacks Mira instead",
		},
	}
	w3 := postGMNarrateJSON(t, conflictPayload)
	if w3.Code != http.StatusConflict || !strings.Contains(w3.Body.String(), "idempotency_key_conflict") {
		t.Fatalf("expected 409 idempotency_key_conflict, got %d %s", w3.Code, w3.Body.String())
	}
}

func TestSQLiteGMNarrateRespectsDodgingDisadvantageCancellationAndAutoCrit(t *testing.T) {
	setupGMMonsterAttackTestDB(t)
	order := `[{"id":-1,"name":"Iron Sentry","initiative":16,"is_monster":true,"monster_key":"animated-armor","hp":33,"max_hp":33,"ac":18},{"id":32,"name":"Bramble Ash 5616","initiative":12,"is_monster":false}]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, order); err != nil {
		t.Fatal(err)
	}

	// Case 1: Active dodging imposes disadvantage and causes a miss (rolls 18, 4 -> takes 4; 4+4=8 < AC 11).
	if _, err := db.Exec(`UPDATE characters SET conditions = '["dodging"]', hp = 13 WHERE id = 32`); err != nil {
		t.Fatal(err)
	}
	withDeterministicCombatRolls(
		t,
		func() int { t.Fatal("straight d20 should not be used against dodging target"); return 18 },
		nil,
		func() (int, int, int) { return 4, 18, 4 },
		func(string, bool) int { t.Fatal("damage should not be rolled on miss"); return 6 },
	)

	w := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "The sentry swings wide past Bramble's guarded stance.",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "attack",
			"target":      "Bramble Ash 5616",
			"description": "Swings at dodging Bramble",
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	res := resp["monster_attack_resolution"].(map[string]interface{})
	if res["roll_mode"] != "disadvantage" || res["hit"] != false || res["hp_applied"] != false {
		t.Fatalf("expected disadvantage miss, got %#v", res)
	}
	var hp int
	_ = db.QueryRow(`SELECT hp FROM characters WHERE id = 32`).Scan(&hp)
	if hp != 13 {
		t.Fatalf("dodging miss should not change HP, got %d", hp)
	}

	// Case 2: Dodging + Reckless cancel to straight roll.
	if _, err := db.Exec(`UPDATE characters SET conditions = '["dodging","reckless"]', hp = 13 WHERE id = 32`); err != nil {
		t.Fatal(err)
	}
	withDeterministicCombatRolls(
		t,
		func() int { return 10 }, // 10+4=14 vs AC 11 -> hit
		func() (int, int, int) { t.Fatal("advantage should be cancelled"); return 20, 20, 10 },
		func() (int, int, int) { t.Fatal("disadvantage should be cancelled"); return 2, 2, 10 },
		func(string, bool) int { return 3 }, // 3+2=5 damage
	)
	w2 := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "The blows trade squarely.",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "attack",
			"target":      "Bramble Ash 5616",
			"description": "Swings at dodging reckless Bramble",
		},
	})
	var resp2 map[string]interface{}
	_ = json.Unmarshal(w2.Body.Bytes(), &resp2)
	res2 := resp2["monster_attack_resolution"].(map[string]interface{})
	if res2["roll_mode"] != "normal" || res2["advantage_cancelled"] != true || res2["hit"] != true || int(res2["hp_after"].(float64)) != 8 {
		t.Fatalf("expected cancelled straight hit to 8 HP, got %#v", res2)
	}

	// Case 3: Paralyzed + Dodging -> incapacitated voids Dodge (PHB p.192), so attack has advantage + melee auto-crit.
	if _, err := db.Exec(`UPDATE characters SET conditions = '["dodging","paralyzed"]', hp = 13 WHERE id = 32`); err != nil {
		t.Fatal(err)
	}
	critSeen := false
	withDeterministicCombatRolls(
		t,
		nil,
		func() (int, int, int) { return 12, 5, 12 }, // 12+4=16 >= 11 -> hit + auto-crit
		nil,
		func(dice string, crit bool) int {
			critSeen = crit
			return 9 // 9+2=11 damage
		},
	)
	w3 := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "The sentry crashes down on paralyzed Bramble.",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "attack",
			"target":      "Bramble Ash 5616",
			"description": "Slams paralyzed Bramble",
		},
	})
	var resp3 map[string]interface{}
	_ = json.Unmarshal(w3.Body.Bytes(), &resp3)
	res3 := resp3["monster_attack_resolution"].(map[string]interface{})
	if res3["roll_mode"] != "advantage" || res3["critical"] != true || res3["auto_crit"] != true || !critSeen || int(res3["hp_after"].(float64)) != 2 {
		t.Fatalf("expected advantage melee auto-crit to 2 HP, got %#v (critSeen=%v)", res3, critSeen)
	}
}

func TestSQLiteDodgingLifecycleAcrossTurnsAndStabilize(t *testing.T) {
	setupGMMonsterAttackTestDB(t)
	// Initiative: Bramble (0) -> Iron Sentry (1) -> Mira (2)
	order := `[{"id":32,"name":"Bramble Ash 5616","initiative":18,"is_monster":false},{"id":-1,"name":"Iron Sentry","initiative":14,"is_monster":true,"monster_key":"animated-armor","hp":33,"max_hp":33,"ac":18},{"id":33,"name":"Mira Quickstep 5616","initiative":10,"is_monster":false}]`
	started := time.Now().Add(-2 * time.Minute).UTC()
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at) VALUES (6, 1, 0, $1, true, $2)`, order, started); err != nil {
		t.Fatal(err)
	}

	// Step 1: Bramble dodges on Round 1.
	dodgeReq := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"dodge","description":"Bramble raises his shield defensively"}`))
	dodgeReq.SetBasicAuth("bramble@example.com", "player-secret")
	dodgeW := httptest.NewRecorder()
	handleAction(dodgeW, dodgeReq)
	if dodgeW.Code != http.StatusOK || !hasCondition(32, "dodging") {
		t.Fatalf("expected dodging after Dodge action: status=%d body=%s conds=%v", dodgeW.Code, dodgeW.Body.String(), getCharConditions(32))
	}

	// Step 2: Bramble moves on the SAME turn — must keep dodging.
	moveReq := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"move","movement_cost":10,"description":"Bramble shifts 10 feet"}`))
	moveReq.SetBasicAuth("bramble@example.com", "player-secret")
	moveW := httptest.NewRecorder()
	handleAction(moveW, moveReq)
	if !hasCondition(32, "dodging") {
		t.Fatalf("same-turn movement should keep dodging, got %v", getCharConditions(32))
	}

	// Step 3: Turn advances from Bramble -> Iron Sentry via combat/next. Bramble MUST keep dodging!
	nextReq := httptest.NewRequest(http.MethodPost, "/api/campaigns/6/combat/next", nil)
	nextReq.SetBasicAuth("gm@example.com", "gm-secret")
	nextW := httptest.NewRecorder()
	handleCombatNext(nextW, nextReq, 6)
	if nextW.Code != http.StatusOK || !hasCondition(32, "dodging") {
		t.Fatalf("advancing away from Bramble must preserve dodging until Bramble's next turn: status=%d conds=%v", nextW.Code, getCharConditions(32))
	}

	// Step 4: Turn advances through Mira back to Bramble via GM narrate (advance_turn: true).
	// First advance from Iron Sentry (1) -> Mira (2): Bramble still keeps dodging.
	wSentry := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "The sentry repositions.",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "reposition",
			"description": "Shifts along the wall",
		},
		"advance_turn": true,
	})
	if wSentry.Code != http.StatusOK || !hasCondition(32, "dodging") {
		t.Fatalf("Bramble should still have dodging while Mira acts: status=%d conds=%v", wSentry.Code, getCharConditions(32))
	}
	// Now advance from Mira (2) -> Bramble (0, Round 2): start of Bramble's turn clears dodging!
	wMiraEnd := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id":  6,
		"narration":    "Round 2 begins on Bramble.",
		"advance_turn": true,
	})
	if wMiraEnd.Code != http.StatusOK {
		t.Fatalf("advance to Round 2 failed: %d %s", wMiraEnd.Code, wMiraEnd.Body.String())
	}
	if hasCondition(32, "dodging") {
		t.Fatalf("dodging must expire at the start of Bramble's next turn, got %v", getCharConditions(32))
	}

	// Step 5: Regression for FR #79 legacy stale dodging + intervening stabilize action.
	// Simulate a leftover dodging condition from an earlier turn when turn_started_at is now,
	// and Bramble takes stabilize on unconscious Mira (id 33).
	if _, err := db.Exec(`UPDATE characters SET conditions = '["dodging"]' WHERE id = 32`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE characters SET hp = 0, is_stable = false, is_dead = false WHERE id = 33`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE combat_state SET turn_started_at = $1 WHERE lobby_id = 6`, time.Now().Add(1*time.Minute).UTC()); err != nil {
		t.Fatal(err)
	}
	stabReq := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"stabilize","target_character_id":33,"description":"Bramble binds Mira's wounds"}`))
	stabReq.SetBasicAuth("bramble@example.com", "player-secret")
	stabW := httptest.NewRecorder()
	handleAction(stabW, stabReq)
	if stabW.Code != http.StatusOK {
		t.Fatalf("stabilize failed: %d %s", stabW.Code, stabW.Body.String())
	}
	if hasCondition(32, "dodging") {
		t.Fatalf("stale dodging must be cleared when Bramble takes stabilize on a new turn, got %v", getCharConditions(32))
	}
}

func TestSQLiteGMNarrateDowningDeathSaveAndRagingResistance(t *testing.T) {
	setupGMMonsterAttackTestDB(t)
	order := `[{"id":-1,"name":"Iron Sentry","initiative":18,"is_monster":true,"monster_key":"animated-armor","hp":33,"max_hp":33,"ac":18},{"id":32,"name":"Bramble Ash 5616","initiative":14,"is_monster":false},{"id":33,"name":"Mira Quickstep 5616","initiative":10,"is_monster":false}]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, order); err != nil {
		t.Fatal(err)
	}

	// Subtest 1: Temp HP absorbs part of damage, Barbarian raging halves bludgeoning, surviving concentration emits DC.
	if _, err := db.Exec(`UPDATE characters SET hp = 13, max_hp = 13, temp_hp = 2, conditions = '["raging"]', concentrating_on = 'bless' WHERE id = 32`); err != nil {
		t.Fatal(err)
	}
	withDeterministicCombatRolls(t, func() int { return 15 }, nil, nil, func(string, bool) int { return 6 }) // raw 8 -> halved by raging to 4 -> 2 temp HP + 2 HP -> 11/13 HP
	w := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "The gauntlet connects against Bramble's rage-hardened frame.",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "attack",
			"target":      "Bramble",
			"description": "Slams raging Bramble",
		},
	})
	var resp map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	res := resp["monster_attack_resolution"].(map[string]interface{})
	if int(res["original_damage"].(float64)) != 8 || int(res["damage_applied"].(float64)) != 4 || int(res["temp_hp_absorbed"].(float64)) != 2 || int(res["hp_after"].(float64)) != 11 {
		t.Fatalf("unexpected raging + temp HP resolution: %#v", res)
	}
	if res["concentration_check_required"] != true || int(res["concentration_dc"].(float64)) != 10 {
		t.Fatalf("expected concentration check DC 10, got %#v", res)
	}

	// Subtest 2: Dropping unconscious clears dodging + concentrating_on.
	if _, err := db.Exec(`UPDATE characters SET hp = 3, temp_hp = 0, conditions = '["dodging"]', concentrating_on = 'shield-of-faith' WHERE id = 32`); err != nil {
		t.Fatal(err)
	}
	withDeterministicCombatRolls(t, nil, nil, func() (int, int, int) { return 14, 18, 14 }, func(string, bool) int { return 5 }) // 5+2=7 damage -> drops 3 to 0 unconscious
	w2 := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "The sentry knocks Bramble cold.",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "attack",
			"target":      "Bramble",
			"description": "Knocks Bramble down",
		},
	})
	var resp2 map[string]interface{}
	_ = json.Unmarshal(w2.Body.Bytes(), &resp2)
	res2 := resp2["monster_attack_resolution"].(map[string]interface{})
	if res2["status"] != "unconscious" || int(res2["hp_after"].(float64)) != 0 {
		t.Fatalf("expected unconscious at 0 HP, got %#v", res2)
	}
	if hasCondition(32, "dodging") {
		t.Fatalf("unconscious character must lose dodging, got %v", getCharConditions(32))
	}
	var conc string
	_ = db.QueryRow(`SELECT COALESCE(concentrating_on, '') FROM characters WHERE id = 32`).Scan(&conc)
	if conc != "" {
		t.Fatalf("unconscious character must lose concentration, got %q", conc)
	}

	// Subtest 3: Hitting an unconscious PC in melee auto-crits for 2 death save failures,
	// killing them on the third failure, and advance_turn skips the newly-dead PC to Mira!
	if _, err := db.Exec(`UPDATE characters SET hp = 0, is_stable = true, is_dead = false, death_save_failures = 1 WHERE id = 32`); err != nil {
		t.Fatal(err)
	}
	withDeterministicCombatRolls(t, nil, func() (int, int, int) { return 15, 9, 15 }, nil, func(string, bool) int { return 4 })
	w3 := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "The sentry delivers a brutal coup de grace.",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "attack",
			"target":      "Bramble",
			"description": "Strikes fallen Bramble",
		},
		"advance_turn": true,
	})
	var resp3 map[string]interface{}
	_ = json.Unmarshal(w3.Body.Bytes(), &resp3)
	res3 := resp3["monster_attack_resolution"].(map[string]interface{})
	if res3["is_dead"] != true || res3["status"] != "dead" || int(res3["death_save_failures"].(float64)) != 3 {
		t.Fatalf("expected dead with 3 failures, got %#v", res3)
	}
	if resp3["action_economy_reset_for"] != "Mira Quickstep 5616" {
		t.Fatalf("advance_turn must skip newly-dead Bramble to Mira, got %#v", resp3)
	}
}

func TestSQLiteGMNarrateValidationErrorsAreAtomic(t *testing.T) {
	setupGMMonsterAttackTestDB(t)
	order := `[{"id":-1,"name":"Iron Sentry","initiative":16,"is_monster":true,"monster_key":"animated-armor","hp":33,"max_hp":33,"ac":18},{"id":32,"name":"Bramble Ash 5616","initiative":12,"is_monster":false},{"id":33,"name":"Mira Quickstep 5616","initiative":9,"is_monster":false}]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, order); err != nil {
		t.Fatal(err)
	}

	// Ambiguous target name ("5616" matches both Bramble Ash 5616 and Mira Quickstep 5616).
	w := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "The sentry swings wildly.",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "attack",
			"target":      "5616",
			"description": "Swings at 5616",
		},
	})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "ambiguous_target_character") {
		t.Fatalf("expected 400 ambiguous_target_character, got %d %s", w.Code, w.Body.String())
	}

	// Nonexistent explicit target_character_id must fail cleanly before any writes.
	w2 := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "The sentry swings at a ghost.",
		"monster_action": map[string]interface{}{
			"monster":             "Iron Sentry",
			"action":              "attack",
			"target_character_id": 9999,
			"description":         "Swings at missing PC",
		},
	})
	if w2.Code != http.StatusBadRequest || !strings.Contains(w2.Body.String(), "target_character_not_found") {
		t.Fatalf("expected 400 target_character_not_found, got %d %s", w2.Code, w2.Body.String())
	}

	// Invalid explicit combatant_id must fail cleanly before any writes.
	w3 := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "Phantom monster attacks.",
		"monster_action": map[string]interface{}{
			"monster":      "Iron Sentry",
			"combatant_id": -999,
			"action":       "attack",
			"target":       "Bramble",
			"description":  "Invalid monster ID",
		},
	})
	if w3.Code != http.StatusBadRequest || !strings.Contains(w3.Body.String(), "invalid_monster_combatant") {
		t.Fatalf("expected 400 invalid_monster_combatant, got %d %s", w3.Code, w3.Body.String())
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE lobby_id = 6`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed validations must leave 0 actions recorded, got %d", count)
	}

	// Narrative-only disengage must NOT roll an attack or damage any PC.
	w4 := postGMNarrateJSON(t, map[string]interface{}{
		"campaign_id": 6,
		"narration":   "The sentry steps back down the steps.",
		"monster_action": map[string]interface{}{
			"monster":     "Iron Sentry",
			"action":      "disengage",
			"target":      "Bramble",
			"description": "Disengages carefully",
		},
	})
	if w4.Code != http.StatusOK || !strings.Contains(w4.Body.String(), `"monster_action_narrative_only":true`) {
		t.Fatalf("expected narrative-only disengage, got %d %s", w4.Code, w4.Body.String())
	}
}

func TestSQLiteGMStatusHowToNarrateMatchesAcceptedContract(t *testing.T) {
	setupGMMonsterAttackTestDB(t)
	req := httptest.NewRequest(http.MethodGet, "/api/gm/status?campaign_id=6", nil)
	req.SetBasicAuth("gm@example.com", "gm-secret")
	w := httptest.NewRecorder()
	handleGMStatus(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	how, ok := resp["how_to_narrate"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing how_to_narrate: %#v", resp)
	}
	example, ok := how["example"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing how_to_narrate.example: %#v", how)
	}
	if _, hasThen := example["then"]; hasThen {
		t.Fatalf("how_to_narrate.example must not nest monster_action under then: %#v", example)
	}
	if int(example["campaign_id"].(float64)) != 6 {
		t.Fatalf("expected campaign_id=6 in how_to_narrate.example, got %#v", example)
	}
	if example["advance_turn"] != true {
		t.Fatalf("expected top-level advance_turn=true in how_to_narrate.example, got %#v", example)
	}
	if _, ok := example["monster_action"].(map[string]interface{}); !ok {
		t.Fatalf("expected top-level monster_action in how_to_narrate.example, got %#v", example)
	}
	if _, ok := example["idempotency_key"].(string); !ok {
		t.Fatalf("expected top-level idempotency_key in how_to_narrate.example, got %#v", example)
	}
}
