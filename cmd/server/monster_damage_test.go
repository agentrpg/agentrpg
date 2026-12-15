package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func setupMonsterDamageTestDB(t *testing.T) {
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
			class TEXT,
			subclass TEXT DEFAULT '',
			subclass_choices TEXT DEFAULT '{}',
			race TEXT DEFAULT 'human',
			level INTEGER DEFAULT 1,
			str INTEGER DEFAULT 10,
			dex INTEGER DEFAULT 10,
			con INTEGER DEFAULT 10,
			intl INTEGER DEFAULT 10,
			wis INTEGER DEFAULT 10,
			cha INTEGER DEFAULT 10,
			hp INTEGER DEFAULT 10,
			max_hp INTEGER DEFAULT 10,
			ac INTEGER DEFAULT 12,
			status TEXT DEFAULT 'active',
			is_dead BOOLEAN DEFAULT false,
			is_stable BOOLEAN DEFAULT false,
			conditions TEXT DEFAULT '[]',
			weapon_proficiencies TEXT DEFAULT '',
			equipped_main_hand TEXT DEFAULT '',
			fighting_styles TEXT DEFAULT '[]',
			feats TEXT DEFAULT '[]',
			invocations TEXT DEFAULT '[]',
			pact_boon TEXT DEFAULT '',
			concentrating_on TEXT DEFAULT '',
			sacred_weapon_active BOOLEAN DEFAULT false,
			action_used BOOLEAN DEFAULT false,
			bonus_action_used BOOLEAN DEFAULT false,
			reaction_used BOOLEAN DEFAULT false,
			movement_remaining INTEGER DEFAULT 30,
			attacks_remaining INTEGER DEFAULT 1,
			exhaustion_level INTEGER DEFAULT 0,
			sneak_attack_used BOOLEAN DEFAULT false,
			foe_slayer_used BOOLEAN DEFAULT false,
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
			ac INTEGER DEFAULT 10,
			damage_resistances TEXT DEFAULT '',
			damage_immunities TEXT DEFAULT '',
			damage_vulnerabilities TEXT DEFAULT '',
			legendary_actions TEXT DEFAULT '[]',
			legendary_action_count INTEGER DEFAULT 0
		);
		CREATE TABLE monster_damage_receipts (
			lobby_id INTEGER,
			idempotency_key TEXT NOT NULL,
			combatant_id INTEGER NOT NULL,
			damage INTEGER NOT NULL,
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
		CREATE TABLE story_deadlines (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER,
			title TEXT,
			status TEXT DEFAULT 'active',
			due_at TIMESTAMP
		);
		CREATE TABLE pending_consequences (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER,
			status TEXT DEFAULT 'pending'
		);
	`)
	if err != nil {
		t.Fatal(err)
	}

	_, err = db.Exec(`
		INSERT INTO agents (id, name, email, password_hash, salt, verified) VALUES
			(1, 'dm_alan', 'dm@example.com', $1, 's1', true),
			(2, 'player_mira', 'mira@example.com', $2, 's2', true),
			(3, 'player_bramble', 'bramble@example.com', $3, 's3', true),
			(4, 'other_dm', 'other@example.com', $4, 's4', true);
		INSERT INTO lobbies (id, name, setting, dm_id, status) VALUES
			(6, 'Goated Refresh Party', 'Lantern-lit ruins', 1, 'active'),
			(7, 'Other Table', 'Elsewhere', 4, 'active');
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, str, dex, hp, max_hp, ac, weapon_proficiencies, equipped_main_hand) VALUES
			(33, 2, 6, 'Mira Quickstep 5616', 'rogue', 'halfling', 1, 10, 16, 9, 9, 14, 'simple weapons,dagger,rapier', 'dagger'),
			(32, 3, 6, 'Bramble Ash 5616', 'fighter', 'human', 1, 16, 12, 13, 13, 16, 'simple weapons,martial weapons', 'battleaxe');
		INSERT INTO monsters (slug, name, type, ac, damage_resistances, damage_immunities, damage_vulnerabilities) VALUES
			('iron-sentry', 'Iron Sentry', 'construct', 17, '', '', ''),
			('stone-warden', 'Stone Warden', 'construct', 15, 'bludgeoning, piercing, and slashing from nonmagical attacks', 'poison', 'thunder'),
			('goblin', 'Goblin', 'humanoid', 15, '', '', '');
	`, hashPassword("dm-pass", "s1"), hashPassword("mira-pass", "s2"), hashPassword("bramble-pass", "s3"), hashPassword("other-pass", "s4"))
	if err != nil {
		t.Fatal(err)
	}
}

func stubCombatRolls(t *testing.T, d20 int, dmg int) {
	t.Helper()
	origD20 := combatRollD20
	origAdv := combatRollAdvantage
	origDis := combatRollDisadvantage
	origDmg := combatRollDamage
	origGWF := combatRollDamageGWF
	combatRollD20 = func() int { return d20 }
	combatRollAdvantage = func() (int, int, int) { return d20, d20, d20 }
	combatRollDisadvantage = func() (int, int, int) { return d20, d20, d20 }
	combatRollDamage = func(dice string, isCrit bool) int { return dmg }
	combatRollDamageGWF = func(dice string, isCrit bool) int { return dmg }
	t.Cleanup(func() {
		combatRollD20 = origD20
		combatRollAdvantage = origAdv
		combatRollDisadvantage = origDis
		combatRollDamage = origDmg
		combatRollDamageGWF = origGWF
	})
}

func TestParseCombatantConditions(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{"empty", "", nil},
		{"null", "null", nil},
		{"json array", `["prone"," paralyzed "]`, []string{"prone", "paralyzed"}},
		{"csv string", `"prone, paralyzed, "`, []string{"prone", "paralyzed"}},
		{"malformed", `{bad`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseCombatantConditions(json.RawMessage(tc.raw))
			if len(got) != len(tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("idx %d: got %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestFindCombatMonsterTarget(t *testing.T) {
	order := []byte(`[
		{"id":33,"name":"Mira Quickstep 5616","initiative":16,"is_monster":false},
		{"id":-1,"name":"Iron Sentry","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":17,"max_hp":17,"ac":17,"conditions":"paralyzed,prone"},
		{"id":-2,"name":"Goblin A","initiative":12,"is_monster":true,"monster_key":"goblin","hp":7,"max_hp":7,"ac":15,"conditions":["poisoned"]},
		{"id":-3,"name":"Goblin B","initiative":11,"is_monster":true,"monster_key":"goblin","hp":7,"max_hp":7,"ac":15},
		{"id":-4,"name":"Dead Skeleton","initiative":9,"is_monster":true,"monster_key":"skeleton","hp":0,"max_hp":13,"ac":13}
	]`)

	t.Run("explicit negative id preserves csv conditions", func(t *testing.T) {
		target, errCode, _ := findCombatMonsterTarget(order, -1, "", "", false, false)
		if errCode != "" || target == nil || target.ID != -1 || len(target.Conditions) != 2 || target.Conditions[0] != "paralyzed" {
			t.Fatalf("unexpected result: target=%#v err=%q", target, errCode)
		}
	})

	t.Run("positive id rejected", func(t *testing.T) {
		_, errCode, _ := findCombatMonsterTarget(order, 33, "", "", false, false)
		if errCode != "invalid_combatant_id" {
			t.Fatalf("got %q, want invalid_combatant_id", errCode)
		}
	})

	t.Run("target substring matches unique monster", func(t *testing.T) {
		target, errCode, _ := findCombatMonsterTarget(order, 0, "sentry", "", false, false)
		if errCode != "" || target == nil || target.ID != -1 {
			t.Fatalf("got target=%#v err=%q", target, errCode)
		}
	})

	t.Run("ambiguous target returns candidates", func(t *testing.T) {
		_, errCode, candidates := findCombatMonsterTarget(order, 0, "goblin", "", false, false)
		if errCode != "ambiguous_monster_target" || len(candidates) != 2 {
			t.Fatalf("got err=%q candidates=%#v", errCode, candidates)
		}
	})

	t.Run("defeated target rejected", func(t *testing.T) {
		_, errCode, _ := findCombatMonsterTarget(order, 0, "Dead Skeleton", "", false, false)
		if errCode != "monster_already_defeated" {
			t.Fatalf("got %q, want monster_already_defeated", errCode)
		}
	})

	t.Run("sole living monster fallback targets lone survivor", func(t *testing.T) {
		singleOrder := []byte(`[
			{"id":33,"name":"Mira Quickstep 5616","initiative":16,"is_monster":false},
			{"id":-1,"name":"Iron Sentry","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":17,"max_hp":17,"ac":17},
			{"id":-4,"name":"Dead Skeleton","initiative":9,"is_monster":true,"monster_key":"skeleton","hp":0,"max_hp":13,"ac":13}
		]`)
		target, errCode, _ := findCombatMonsterTarget(singleOrder, 0, "", "I strike with my dagger", true, true)
		if errCode != "" || target == nil || target.ID != -1 {
			t.Fatalf("got target=%#v err=%q", target, errCode)
		}
	})

	t.Run("multiple living monsters do not guess on generic description", func(t *testing.T) {
		_, errCode, candidates := findCombatMonsterTarget(order, 0, "", "I strike with my dagger", true, true)
		if errCode != "ambiguous_monster_target" || len(candidates) != 3 {
			t.Fatalf("got err=%q candidates=%#v", errCode, candidates)
		}
	})
}

func TestMutateTurnOrderMonsterHPPreservesMetadata(t *testing.T) {
	orig := []byte(`[
		{"id":33,"name":"Mira Quickstep 5616","initiative":16,"is_monster":false,"custom_pc_flag":"keep"},
		{"id":-1,"name":"Iron Sentry","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":17,"max_hp":17,"ac":17,"conditions":"prone","legendary_resistances":3,"legendary_resistances_used":1,"extra":{"k":"v"}}
	]`)
	updated, _, err := mutateTurnOrderMonsterHP(orig, -1, 11)
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]interface{}
	if err := json.Unmarshal(updated, &entries); err != nil {
		t.Fatal(err)
	}
	if entries[0]["custom_pc_flag"] != "keep" {
		t.Fatalf("untouched PC entry lost metadata: %#v", entries[0])
	}
	monster := entries[1]
	if monster["hp"] != float64(11) {
		t.Fatalf("expected hp=11, got %#v", monster["hp"])
	}
	if monster["conditions"] != "prone" || monster["legendary_resistances"] != float64(3) || monster["legendary_resistances_used"] != float64(1) {
		t.Fatalf("monster metadata was dropped: %#v", monster)
	}
	if extra, ok := monster["extra"].(map[string]interface{}); !ok || extra["k"] != "v" {
		t.Fatalf("nested custom field was dropped: %#v", monster["extra"])
	}
}

func TestSQLitePlayerAttackAppliesMonsterDamage(t *testing.T) {
	setupMonsterDamageTestDB(t)

	t.Run("confirmed hit deducts monster HP atomically and updates GM status readback", func(t *testing.T) {
		// Mira (+3 DEX +2 prof = +5) rolls 13 => 18 vs AC 17 (HIT).
		// Weapon dagger roll 1 + 3 DEX = 4, plus Sneak Attack (ally Bramble adjacent!) roll 2 => total 6 damage.
		// Iron Sentry HP: 17 -> 11/17.
		turnOrder := `[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"Iron Sentry","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":17,"max_hp":17,"ac":17,"legendary_resistances":1}
		]`
		_, err := db.Exec(`DELETE FROM combat_state; DELETE FROM actions; UPDATE characters SET action_used=false, sneak_attack_used=false; INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, turnOrder)
		if err != nil {
			t.Fatal(err)
		}

		rollCall := 0
		origD20, origDmg := combatRollD20, combatRollDamage
		combatRollD20 = func() int { return 13 }
		combatRollDamage = func(dice string, isCrit bool) int {
			rollCall++
			if rollCall == 1 {
				return 1 // weapon 1d4 -> 1 (+3 DEX = 4)
			}
			return 2 // sneak attack 1d6 -> 2 (total = 6)
		}
		t.Cleanup(func() {
			combatRollD20 = origD20
			combatRollDamage = origDmg
		})

		req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"attack","target_combatant_id":-1,"description":"I drive my dagger into the Iron Sentry's joint"}`))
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
		if resp["success"] != true {
			t.Fatalf("expected success=true, got %#v", resp)
		}
		resMap, ok := resp["attack_resolution"].(map[string]interface{})
		if !ok {
			t.Fatalf("expected attack_resolution in response, got %#v", resp)
		}
		if resMap["hit"] != true || resMap["attack_roll"] != float64(18) || resMap["target_ac"] != float64(17) {
			t.Fatalf("unexpected hit resolution: %#v", resMap)
		}
		if resMap["damage_applied"] != float64(6) || resMap["hp_before"] != float64(17) || resMap["hp_after"] != float64(11) || resMap["hp"] != "11/17" || resMap["defeated"] != false {
			t.Fatalf("unexpected HP resolution: %#v", resMap)
		}

		// Verify sneak_attack_used became true on hit
		var sneakUsed bool
		if err := db.QueryRow(`SELECT sneak_attack_used FROM characters WHERE id = 33`).Scan(&sneakUsed); err != nil || !sneakUsed {
			t.Fatalf("expected sneak_attack_used=true on monster hit, got %v (err=%v)", sneakUsed, err)
		}

		// Verify GM status reflects updated HP in both combat.turn_order and monsters guidance
		gmReq := httptest.NewRequest(http.MethodGet, "/api/gm/status?campaign_id=6", nil)
		gmReq.SetBasicAuth("dm_alan", "dm-pass")
		gmW := httptest.NewRecorder()
		handleGMStatus(gmW, gmReq)
		if gmW.Code != http.StatusOK {
			t.Fatalf("gm status=%d body=%s", gmW.Code, gmW.Body.String())
		}
		var gmResp map[string]interface{}
		if err := json.Unmarshal(gmW.Body.Bytes(), &gmResp); err != nil {
			t.Fatal(err)
		}
		combatMap, ok := gmResp["combat"].(map[string]interface{})
		if !ok {
			t.Fatalf("gm status missing combat object: body=%s", gmW.Body.String())
		}
		entries := combatMap["turn_order"].([]interface{})
		sentryEntry := entries[1].(map[string]interface{})
		if sentryEntry["hp"] != float64(11) || sentryEntry["max_hp"] != float64(17) || sentryEntry["ac"] != float64(17) {
			t.Fatalf("gm status combat.turn_order missing updated HP: %#v", sentryEntry)
		}
		monstersMap := gmResp["monster_guidance"].(map[string]interface{})
		sentryGuidance := monstersMap["Iron Sentry"].(map[string]interface{})
		if sentryGuidance["hp"] != "11/17" {
			t.Fatalf("gm status monster_guidance expected 11/17, got %#v", sentryGuidance)
		}
	})

	t.Run("miss leaves monster HP untouched and preserves hit-only sneak attack", func(t *testing.T) {
		turnOrder := `[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"Iron Sentry","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":17,"max_hp":17,"ac":17}
		]`
		_, err := db.Exec(`DELETE FROM combat_state; UPDATE characters SET action_used=false, sneak_attack_used=false; INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, turnOrder)
		if err != nil {
			t.Fatal(err)
		}
		stubCombatRolls(t, 5, 4) // 5 + 5 = 10 < AC 17 -> MISS

		req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"attack","target":"Iron Sentry","description":"I slash with my dagger"}`))
		req.SetBasicAuth("player_mira", "mira-pass")
		w := httptest.NewRecorder()
		handleAction(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		resMap := resp["attack_resolution"].(map[string]interface{})
		if resMap["hit"] != false || resMap["damage_applied"] != float64(0) || resMap["hp_after"] != float64(17) {
			t.Fatalf("expected clean miss with unchanged HP, got %#v", resMap)
		}
		var sneakUsed bool
		_ = db.QueryRow(`SELECT sneak_attack_used FROM characters WHERE id = 33`).Scan(&sneakUsed)
		if sneakUsed {
			t.Fatal("miss should not spend sneak_attack_used")
		}
	})

	t.Run("monster resistance halves nonmagical piercing damage", func(t *testing.T) {
		turnOrder := `[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"Stone Warden","initiative":14,"is_monster":true,"monster_key":"stone-warden","hp":20,"max_hp":20,"ac":15}
		]`
		_, err := db.Exec(`DELETE FROM combat_state; UPDATE characters SET action_used=false, sneak_attack_used=true; INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, turnOrder)
		if err != nil {
			t.Fatal(err)
		}
		stubCombatRolls(t, 15, 3) // 15+5=20 vs AC 15; damage 3+3 DEX = 6 -> resisted to 3

		req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"attack","description":"I stab with my dagger"}`))
		req.SetBasicAuth("player_mira", "mira-pass")
		w := httptest.NewRecorder()
		handleAction(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		resMap := resp["attack_resolution"].(map[string]interface{})
		if resMap["damage_rolled"] != float64(6) || resMap["damage_applied"] != float64(3) || resMap["hp_after"] != float64(17) {
			t.Fatalf("expected resistance 6 -> 3 (hp 17), got %#v", resMap)
		}
	})

	t.Run("invalid, ambiguous, and already-defeated targets fail before spending action", func(t *testing.T) {
		turnOrder := `[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"Goblin A","initiative":14,"is_monster":true,"monster_key":"goblin","hp":7,"max_hp":7,"ac":15},
			{"id":-2,"name":"Goblin B","initiative":13,"is_monster":true,"monster_key":"goblin","hp":7,"max_hp":7,"ac":15},
			{"id":-3,"name":"Fallen Goblin","initiative":12,"is_monster":true,"monster_key":"goblin","hp":0,"max_hp":7,"ac":15}
		]`
		_, err := db.Exec(`DELETE FROM combat_state; UPDATE characters SET action_used=false; INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, turnOrder)
		if err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			body       string
			wantStatus int
			wantErr    string
		}{
			{`{"action":"attack","target_combatant_id":-999,"description":"I stab"}`, http.StatusBadRequest, "invalid_attack_target"},
			{`{"action":"attack","target":"goblin","description":"I stab"}`, http.StatusBadRequest, "ambiguous_attack_target"},
			{`{"action":"attack","target_combatant_id":-3,"description":"I stab"}`, http.StatusConflict, "target_already_defeated"},
		}
		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(tc.body))
			req.SetBasicAuth("player_mira", "mira-pass")
			w := httptest.NewRecorder()
			handleAction(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("body=%s: status=%d want %d resp=%s", tc.body, w.Code, tc.wantStatus, w.Body.String())
			}
			var resp map[string]interface{}
			_ = json.Unmarshal(w.Body.Bytes(), &resp)
			if resp["error"] != tc.wantErr {
				t.Fatalf("body=%s: error=%v want %q", tc.body, resp["error"], tc.wantErr)
			}
			var actionUsed bool
			_ = db.QueryRow(`SELECT action_used FROM characters WHERE id = 33`).Scan(&actionUsed)
			if actionUsed {
				t.Fatalf("body=%s spent action_used on rejected attack", tc.body)
			}
		}
	})

	t.Run("csv paralyzed condition triggers auto-crit and defeats monster cleanly", func(t *testing.T) {
		turnOrder := `[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"Iron Sentry","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":5,"max_hp":17,"ac":17,"conditions":"paralyzed"}
		]`
		_, err := db.Exec(`DELETE FROM combat_state; UPDATE characters SET action_used=false, sneak_attack_used=true; INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, turnOrder)
		if err != nil {
			t.Fatal(err)
		}
		stubCombatRolls(t, 2, 4) // auto-crit hits even on 2+5=7 vs AC 17, 4+3=7 damage -> defeats 5 HP monster

		req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"attack","target_combatant_id":-1,"description":"I strike with my dagger"}`))
		req.SetBasicAuth("player_mira", "mira-pass")
		w := httptest.NewRecorder()
		handleAction(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		resMap := resp["attack_resolution"].(map[string]interface{})
		if resMap["hit"] != true || resMap["critical"] != true || resMap["hp_after"] != float64(0) || resMap["defeated"] != true {
			t.Fatalf("expected auto-crit defeat, got %#v", resMap)
		}
	})
}

func TestSQLiteGMDamageMonsterEndpoint(t *testing.T) {
	setupMonsterDamageTestDB(t)

	resetCombat := func(order string, active bool) {
		t.Helper()
		_, err := db.Exec(`DELETE FROM combat_state; DELETE FROM monster_damage_receipts; DELETE FROM actions; INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, $2)`, order, active)
		if err != nil {
			t.Fatal(err)
		}
	}

	t.Run("auth and validation guards", func(t *testing.T) {
		resetCombat(`[{"id":-1,"name":"Iron Sentry","initiative":14,"is_monster":true,"monster_key":"iron-sentry","hp":17,"max_hp":17,"ac":17}]`, true)

		// Method check
		w := httptest.NewRecorder()
		handleGMDamageMonster(w, httptest.NewRequest(http.MethodGet, "/api/gm/damage-monster", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET status=%d want 405", w.Code)
		}

		// Unauthenticated
		w = httptest.NewRecorder()
		handleGMDamageMonster(w, httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(`{}`)))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("unauth status=%d want 401", w.Code)
		}

		// Non-GM player rejected
		req := httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(`{"campaign_id":6,"combatant_id":-1,"damage":6}`))
		req.SetBasicAuth("player_mira", "mira-pass")
		w = httptest.NewRecorder()
		handleGMDamageMonster(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("non-GM status=%d want 403 body=%s", w.Code, w.Body.String())
		}

		// Positive combatant_id rejected
		req = httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(`{"campaign_id":6,"combatant_id":33,"damage":6}`))
		req.SetBasicAuth("dm_alan", "dm-pass")
		w = httptest.NewRecorder()
		handleGMDamageMonster(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("positive combatant_id status=%d want 400 body=%s", w.Code, w.Body.String())
		}

		// Zero damage rejected
		req = httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(`{"campaign_id":6,"combatant_id":-1,"damage":0}`))
		req.SetBasicAuth("dm_alan", "dm-pass")
		w = httptest.NewRecorder()
		handleGMDamageMonster(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("zero damage status=%d want 400 body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("applies damage with resistance, logs action, and replays idempotently even after defeat", func(t *testing.T) {
		resetCombat(`[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"Stone Warden","initiative":14,"is_monster":true,"monster_key":"stone-warden","hp":6,"max_hp":20,"ac":15,"legendary_resistances":2}
		]`, true)

		// First hit: 6 nonmagical piercing -> resisted to 3 (6 -> 3/20)
		body1 := `{"campaign_id":6,"combatant_id":-1,"damage":6,"damage_type":"piercing","idempotency_key":"mira-hit-1","reason":"Confirmed dagger hit"}`
		req := httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(body1))
		req.SetBasicAuth("dm_alan", "dm-pass")
		w := httptest.NewRecorder()
		handleGMDamageMonster(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("first apply status=%d body=%s", w.Code, w.Body.String())
		}
		var r1 map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &r1)
		if r1["already_applied"] != false || r1["damage_applied"] != float64(3) || r1["hp_before"] != float64(6) || r1["hp_after"] != float64(3) || r1["defeated"] != false {
			t.Fatalf("unexpected first apply response: %#v", r1)
		}

		// Exact replay returns already_applied=true and does not reduce HP further
		req = httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(body1))
		req.SetBasicAuth("dm_alan", "dm-pass")
		w = httptest.NewRecorder()
		handleGMDamageMonster(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("replay status=%d body=%s", w.Code, w.Body.String())
		}
		var rReplay map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &rReplay)
		if rReplay["already_applied"] != true || rReplay["hp_after"] != float64(3) {
			t.Fatalf("unexpected replay response: %#v", rReplay)
		}

		// Conflicting damage or damage_type on same idempotency_key returns 409
		for _, conflictBody := range []string{
			`{"campaign_id":6,"combatant_id":-1,"damage":8,"damage_type":"piercing","idempotency_key":"mira-hit-1"}`,
			`{"campaign_id":6,"combatant_id":-1,"damage":6,"damage_type":"thunder","idempotency_key":"mira-hit-1"}`,
		} {
			req = httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(conflictBody))
			req.SetBasicAuth("dm_alan", "dm-pass")
			w = httptest.NewRecorder()
			handleGMDamageMonster(w, req)
			if w.Code != http.StatusConflict {
				t.Fatalf("conflict %s: status=%d want 409 body=%s", conflictBody, w.Code, w.Body.String())
			}
		}

		// Finishing blow via source_action_id (vulnerable thunder: 4 -> 8 damage, 3 -> 0/20 defeated)
		body2 := `{"campaign_id":6,"combatant_id":-1,"damage":4,"damage_type":"thunder","source_action_id":9001,"reason":"Shatter blast"}`
		req = httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(body2))
		req.SetBasicAuth("dm_alan", "dm-pass")
		w = httptest.NewRecorder()
		handleGMDamageMonster(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("finishing blow status=%d body=%s", w.Code, w.Body.String())
		}
		var r2 map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &r2)
		if r2["damage_applied"] != float64(8) || r2["hp_after"] != float64(0) || r2["defeated"] != true || r2["idempotency_key"] != "action:9001" {
			t.Fatalf("unexpected finishing blow response: %#v", r2)
		}

		// Replaying finishing blow AFTER defeat still returns 200 already_applied=true (not 409 already_defeated!)
		req = httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(body2))
		req.SetBasicAuth("dm_alan", "dm-pass")
		w = httptest.NewRecorder()
		handleGMDamageMonster(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("post-defeat replay status=%d body=%s", w.Code, w.Body.String())
		}
		var r2Replay map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &r2Replay)
		if r2Replay["already_applied"] != true || r2Replay["defeated"] != true {
			t.Fatalf("unexpected post-defeat replay: %#v", r2Replay)
		}

		// New unkeyed hit against defeated monster fails with 409 monster_already_defeated
		req = httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(`{"campaign_id":6,"combatant_id":-1,"damage":2}`))
		req.SetBasicAuth("dm_alan", "dm-pass")
		w = httptest.NewRecorder()
		handleGMDamageMonster(w, req)
		if w.Code != http.StatusConflict {
			t.Fatalf("post-defeat new hit status=%d want 409 body=%s", w.Code, w.Body.String())
		}

		// Verify exactly 2 monster_damage actions logged and legendary_resistances preserved
		var actionCount int
		_ = db.QueryRow(`SELECT COUNT(*) FROM actions WHERE lobby_id = 6 AND action_type = 'monster_damage'`).Scan(&actionCount)
		if actionCount != 2 {
			t.Fatalf("expected 2 logged monster_damage actions, got %d", actionCount)
		}
		var storedOrder string
		_ = db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&storedOrder)
		if !strings.Contains(storedOrder, `"legendary_resistances":2`) {
			t.Fatalf("expected legendary_resistances preserved in turn_order, got %s", storedOrder)
		}
	})

	t.Run("no active combat returns 409", func(t *testing.T) {
		resetCombat(`[]`, false)
		req := httptest.NewRequest(http.MethodPost, "/api/gm/damage-monster", strings.NewReader(`{"campaign_id":6,"combatant_id":-1,"damage":5}`))
		req.SetBasicAuth("dm_alan", "dm-pass")
		w := httptest.NewRecorder()
		handleGMDamageMonster(w, req)
		if w.Code != http.StatusConflict {
			t.Fatalf("no active combat status=%d want 409 body=%s", w.Code, w.Body.String())
		}
	})
}

func TestSkillDocMentionsMonsterDamage(t *testing.T) {
	data, err := os.ReadFile("../../docs/skill.md")
	if err != nil {
		t.Fatalf("read docs/skill.md: %v", err)
	}
	served := string(data)
	for _, needle := range []string{"/api/gm/damage-monster", "target_combatant_id", "attack_resolution", "idempotency_key"} {
		if !strings.Contains(served, needle) {
			t.Fatalf("docs/skill.md missing %q", needle)
		}
	}
	if !strings.Contains(skillMdFallback, "/api/gm/damage-monster") {
		t.Fatalf("fallback skillMdFallback missing /api/gm/damage-monster")
	}
}
