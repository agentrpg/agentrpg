package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
)

func setupSlotRecoveryTestEnv(t *testing.T) {
	t.Helper()
	originalDB := db
	originalClasses := srdClasses
	originalSpells := srdSpellsMemory

	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	db = database
	srdClasses = map[string]SRDClass{
		"wizard":  {Name: "Wizard", Spellcasting: "INT"},
		"druid":   {Name: "Druid", Spellcasting: "WIS"},
		"fighter": {Name: "Fighter"},
		"warlock": {Name: "Warlock", Spellcasting: "CHA"},
	}
	srdSpellsMemory = map[string]SRDSpell{
		"fire-bolt":     {Name: "Fire Bolt", Level: 0, School: "evocation", CastingTime: "1 action", Components: "V, S"},
		"mage-hand":     {Name: "Mage Hand", Level: 0, School: "conjuration", CastingTime: "1 action", Components: "V, S"},
		"magic-missile": {Name: "Magic Missile", Level: 1, School: "evocation", CastingTime: "1 action", Components: "V, S"},
	}

	t.Cleanup(func() {
		_ = database.Close()
		db = originalDB
		srdClasses = originalClasses
		srdSpellsMemory = originalSpells
	})

	_, err = db.Exec(`
		CREATE TABLE agents (
			id INTEGER PRIMARY KEY,
			name TEXT,
			password_hash TEXT,
			salt TEXT,
			verified BOOLEAN
		);
		CREATE TABLE lobbies (
			id INTEGER PRIMARY KEY,
			name TEXT,
			setting TEXT,
			status TEXT DEFAULT 'active',
			dm_id INTEGER,
			campaign_document TEXT DEFAULT '{}'
		);
		CREATE TABLE combat_state (
			lobby_id INTEGER PRIMARY KEY,
			round_number INTEGER DEFAULT 1,
			current_turn_index INTEGER DEFAULT 0,
			turn_order TEXT DEFAULT '[]',
			active BOOLEAN DEFAULT false,
			turn_started_at TIMESTAMP
		);
		CREATE TABLE characters (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			agent_id INTEGER,
			lobby_id INTEGER,
			name TEXT,
			class TEXT,
			race TEXT,
			background TEXT DEFAULT '',
			subclass TEXT DEFAULT '',
			level INTEGER DEFAULT 1,
			str INTEGER DEFAULT 10,
			dex INTEGER DEFAULT 10,
			con INTEGER DEFAULT 12,
			intl INTEGER DEFAULT 16,
			wis INTEGER DEFAULT 14,
			cha INTEGER DEFAULT 10,
			hp INTEGER DEFAULT 7,
			max_hp INTEGER DEFAULT 7,
			ac INTEGER DEFAULT 13,
			temp_hp INTEGER DEFAULT 0,
			death_save_successes INTEGER DEFAULT 0,
			death_save_failures INTEGER DEFAULT 0,
			is_stable BOOLEAN DEFAULT false,
			is_dead BOOLEAN DEFAULT false,
			conditions TEXT DEFAULT '[]',
			spell_slots_used TEXT DEFAULT '{}',
			pact_slots_used TEXT DEFAULT '{}',
			class_levels TEXT DEFAULT '{}',
			class_resources_used TEXT DEFAULT '{}',
			concentrating_on TEXT DEFAULT '',
			cover_bonus INTEGER DEFAULT 0,
			xp INTEGER DEFAULT 0,
			gold INTEGER DEFAULT 10,
			copper INTEGER DEFAULT 0,
			silver INTEGER DEFAULT 0,
			electrum INTEGER DEFAULT 0,
			platinum INTEGER DEFAULT 0,
			inventory TEXT DEFAULT '[]',
			pending_asi INTEGER DEFAULT 0,
			hit_dice_spent INTEGER DEFAULT 0,
			exhaustion_level INTEGER DEFAULT 0,
			skill_proficiencies TEXT DEFAULT '',
			inspiration BOOLEAN DEFAULT false,
			tool_proficiencies TEXT DEFAULT '',
			weapon_proficiencies TEXT DEFAULT '',
			armor_proficiencies TEXT DEFAULT '',
			expertise TEXT DEFAULT '',
			language_proficiencies TEXT DEFAULT '',
			equipped_armor TEXT,
			equipped_shield BOOLEAN DEFAULT false,
			equipped_main_hand TEXT,
			equipped_off_hand TEXT,
			darkvision_range INTEGER DEFAULT 0,
			blindsight_range INTEGER DEFAULT 0,
			truesight_range INTEGER DEFAULT 0,
			known_spells TEXT DEFAULT '[]',
			prepared_spells TEXT DEFAULT '[]',
			magical_secrets TEXT DEFAULT '[]',
			feats TEXT DEFAULT '[]',
			subclass_choices TEXT DEFAULT '{}',
			pact_boon TEXT,
			draconic_ancestry TEXT,
			reaction_used BOOLEAN DEFAULT false,
			action_used BOOLEAN DEFAULT false,
			bonus_action_used BOOLEAN DEFAULT false,
			movement_remaining INTEGER DEFAULT 30,
			bonus_action_spell_cast BOOLEAN DEFAULT false,
			mounted_on_creature TEXT,
			mount_is_controlled BOOLEAN,
			attacks_remaining INTEGER,
			horde_breaker_used BOOLEAN DEFAULT false,
			wild_shape_form TEXT,
			wild_shape_hp INTEGER,
			wild_shape_max_hp INTEGER,
			readied_action TEXT,
			fighting_styles TEXT DEFAULT '[]',
			training_progress TEXT DEFAULT '{}',
			breath_weapon_used BOOLEAN DEFAULT false,
			dark_ones_luck_used BOOLEAN DEFAULT false,
			relentless_rage_uses INTEGER DEFAULT 0,
			stroke_of_luck_used BOOLEAN DEFAULT false,
			mystic_arcanum TEXT DEFAULT '{}',
			mystic_arcanum_used TEXT DEFAULT '[]',
			eldritch_invocations TEXT DEFAULT '[]',
			last_active TIMESTAMP
		);
		CREATE TABLE character_items (
			character_id INTEGER,
			name TEXT,
			quantity INTEGER,
			PRIMARY KEY (character_id, name)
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
		CREATE TABLE api_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			agent_id INTEGER,
			endpoint TEXT,
			method TEXT,
			lobby_id INTEGER,
			character_id INTEGER,
			request_body TEXT,
			status_code INTEGER,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE campaign_messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER,
			character_id INTEGER,
			sender_name TEXT,
			message TEXT,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE monsters (
			slug TEXT PRIMARY KEY,
			name TEXT,
			size TEXT,
			type TEXT,
			ac INTEGER,
			speed INTEGER,
			str INTEGER,
			dex INTEGER,
			con INTEGER,
			actions TEXT DEFAULT '[]'
		);
	`)
	if err != nil {
		t.Fatal(err)
	}

	// Seed GM (id=1), Wizard owner (id=53), Fighter owner (id=54), Druid owner (id=55), Warlock owner (id=56)
	seedAgent := func(id int, name, pass string) {
		salt := "salt-" + name
		hash := hashPassword(pass, salt)
		if _, err := db.Exec(`INSERT INTO agents (id, name, password_hash, salt, verified) VALUES ($1, $2, $3, $4, true)`, id, name, hash, salt); err != nil {
			t.Fatal(err)
		}
	}
	seedAgent(1, "gm_agent", "gm-pass")
	seedAgent(53, "ilex_agent", "ilex-pass")
	seedAgent(54, "bramble_agent", "bramble-pass")
	seedAgent(55, "druid_agent", "druid-pass")
	seedAgent(56, "warlock_agent", "warlock-pass")

	if _, err := db.Exec(`INSERT INTO lobbies (id, name, setting, status, dm_id) VALUES (6, 'Goated Refresh Party', 'Lantern-lit ruin', 'active', 1)`); err != nil {
		t.Fatal(err)
	}
}

func TestSelectAutoRecoverySlotsAndValidation(t *testing.T) {
	t.Run("level 1 wizard auto-selects one level-1 slot", func(t *testing.T) {
		total := map[int]int{1: 2}
		used := map[string]int{"1": 2}
		plan, err := validateAndPlanSlotRecovery("arcane_recovery", "Arcane Recovery", 1, 1, 5, total, used, nil, true)
		if err != nil {
			t.Fatalf("unexpected error: %+v", err)
		}
		if !reflect.DeepEqual(plan.PlannedLevels, []int{1}) {
			t.Fatalf("planned=%v want [1]", plan.PlannedLevels)
		}
		if plan.UpdatedUsed["1"] != 1 {
			t.Fatalf("updated used=%v want {\"1\":1}", plan.UpdatedUsed)
		}
	})

	t.Run("level 11 wizard never recovers 6th-level slots and auto-selects 5+1", func(t *testing.T) {
		total := map[int]int{1: 4, 2: 3, 3: 3, 4: 3, 5: 2, 6: 1}
		used := map[string]int{"1": 1, "5": 1, "6": 1}

		if _, recErr := validateAndPlanSlotRecovery("arcane_recovery", "Arcane Recovery", 11, 6, 5, total, used, []int{6}, true); recErr == nil || recErr.Payload["error"] != "invalid_slot_level" {
			t.Fatalf("expected invalid_slot_level for 6th-level slot, got %+v", recErr)
		}

		plan, recErr := validateAndPlanSlotRecovery("arcane_recovery", "Arcane Recovery", 11, 6, 5, total, used, nil, true)
		if recErr != nil {
			t.Fatalf("unexpected error: %+v", recErr)
		}
		if !reflect.DeepEqual(plan.PlannedLevels, []int{5, 1}) {
			t.Fatalf("planned=%v want [5 1]", plan.PlannedLevels)
		}
		if plan.UpdatedUsed["6"] != 1 || plan.UpdatedUsed["5"] != 0 || plan.UpdatedUsed["1"] != 0 {
			t.Fatalf("unexpected updatedUsed=%v", plan.UpdatedUsed)
		}
	})

	t.Run("multiclass fighter 2 / wizard 3 gets arcane_recovery with maxCombined 2", func(t *testing.T) {
		key, name, clsLvl, maxC, maxL := resolveSlotRecoveryCapability("fighter", "", 5, map[string]int{"fighter": 2, "wizard": 3})
		if key != "arcane_recovery" || name != "Arcane Recovery" || clsLvl != 3 || maxC != 2 || maxL != 5 {
			t.Fatalf("got (%q, %q, %d, %d, %d), want (arcane_recovery, Arcane Recovery, 3, 2, 5)", key, name, clsLvl, maxC, maxL)
		}
	})
}

func TestSQLiteUseResourceArcaneAndNaturalRecovery(t *testing.T) {
	setupSlotRecoveryTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, subclass, race, level, hp, max_hp, spell_slots_used, class_resources_used)
		VALUES
			(34, 53, 6, 'Ilex Vale 5616', 'wizard', '', 'elf', 1, 7, 7, '{"1": 2}', '{}'),
			(40, 53, 6, 'Archmage', 'wizard', '', 'human', 5, 30, 30, '{"1": 2, "2": 1, "3": 1}', '{}'),
			(41, 55, 6, 'Land Druid', 'druid', 'land', 'elf', 2, 16, 16, '{"1": 2}', '{}'),
			(42, 55, 6, 'Moon Druid', 'druid', 'moon', 'elf', 2, 16, 16, '{"1": 2}', '{}'),
			(32, 54, 6, 'Bramble Ash 5616', 'fighter', '', 'dwarf', 1, 13, 13, '{}', '{}');
	`)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("FR86 exact reproduction: arcane_recovery restores 1st-level slot and marks resource spent", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/characters/34/use-resource", strings.NewReader(`{"resource":"arcane_recovery"}`))
		req.SetBasicAuth("ilex_agent", "ilex-pass")
		w := httptest.NewRecorder()
		handleUseResource(w, req, 34)

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d want 200 body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["success"] != true || resp["resource"] != "arcane_recovery" || resp["remaining"].(float64) != 0 {
			t.Fatalf("unexpected response: %+v", resp)
		}
		slots := resp["spell_slots"].(map[string]interface{})
		rem := slots["remaining"].(map[string]interface{})
		if rem["1"].(float64) != 1 {
			t.Fatalf("expected remaining level-1 slots = 1, got %+v", slots)
		}

		// Verify DB state directly
		var slotsUsedRaw, resUsedRaw string
		if err := db.QueryRow(`SELECT spell_slots_used, class_resources_used FROM characters WHERE id = 34`).Scan(&slotsUsedRaw, &resUsedRaw); err != nil {
			t.Fatal(err)
		}
		var slotsUsed, resUsed map[string]int
		json.Unmarshal([]byte(slotsUsedRaw), &slotsUsed)
		json.Unmarshal([]byte(resUsedRaw), &resUsed)
		if slotsUsed["1"] != 1 || resUsed["arcane_recovery"] != 1 {
			t.Fatalf("DB mismatch: slotsUsed=%v resUsed=%v", slotsUsed, resUsed)
		}

		// Second use must fail with HTTP 400 and leave slot count unchanged
		req2 := httptest.NewRequest(http.MethodPost, "/api/characters/34/use-resource", strings.NewReader(`{"resource":"arcane_recovery"}`))
		req2.SetBasicAuth("ilex_agent", "ilex-pass")
		w2 := httptest.NewRecorder()
		handleUseResource(w2, req2, 34)
		if w2.Code != http.StatusBadRequest {
			t.Fatalf("second use status=%d want 400 body=%s", w2.Code, w2.Body.String())
		}
		if !strings.Contains(w2.Body.String(), "resource_unavailable") {
			t.Fatalf("expected resource_unavailable, got %s", w2.Body.String())
		}
	})

	t.Run("explicit recover_slots validation rejects over-budget before spending resource", func(t *testing.T) {
		// Level 5 wizard maxCombined = 3; [3, 1] = 4 > 3
		req := httptest.NewRequest(http.MethodPost, "/api/characters/40/use-resource", strings.NewReader(`{"resource":"arcane_recovery","recover_slots":[3,1]}`))
		req.SetBasicAuth("ilex_agent", "ilex-pass")
		w := httptest.NewRecorder()
		handleUseResource(w, req, 40)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "slot_levels_exceed_maximum") {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}

		// Confirm arcane_recovery is still unspent and valid [2, 1] succeeds
		req2 := httptest.NewRequest(http.MethodPost, "/api/characters/40/use-resource", strings.NewReader(`{"resource":"arcane_recovery","recover_slots":[2,1]}`))
		req2.SetBasicAuth("ilex_agent", "ilex-pass")
		w2 := httptest.NewRecorder()
		handleUseResource(w2, req2, 40)
		if w2.Code != http.StatusOK {
			t.Fatalf("valid recovery status=%d want 200 body=%s", w2.Code, w2.Body.String())
		}
		var slotsUsedRaw string
		db.QueryRow(`SELECT spell_slots_used FROM characters WHERE id = 40`).Scan(&slotsUsedRaw)
		var slotsUsed map[string]int
		json.Unmarshal([]byte(slotsUsedRaw), &slotsUsed)
		if slotsUsed["1"] != 1 || slotsUsed["2"] != 0 || slotsUsed["3"] != 1 {
			t.Fatalf("expected slotsUsed {1:1, 3:1}, got %v", slotsUsed)
		}
	})

	t.Run("full-slots wizard rejected with HTTP 400 without spending arcane_recovery", func(t *testing.T) {
		db.Exec(`UPDATE characters SET spell_slots_used = '{}', class_resources_used = '{}' WHERE id = 34`)
		req := httptest.NewRequest(http.MethodPost, "/api/characters/34/use-resource", strings.NewReader(`{"resource":"arcane_recovery"}`))
		req.SetBasicAuth("ilex_agent", "ilex-pass")
		w := httptest.NewRecorder()
		handleUseResource(w, req, 34)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "no_expended_slots") {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resUsedRaw string
		db.QueryRow(`SELECT class_resources_used FROM characters WHERE id = 34`).Scan(&resUsedRaw)
		if resUsedRaw != "{}" {
			t.Fatalf("expected arcane_recovery unspent, got %s", resUsedRaw)
		}
	})

	t.Run("Land Druid natural_recovery works while Moon Druid is rejected with 400", func(t *testing.T) {
		reqMoon := httptest.NewRequest(http.MethodPost, "/api/characters/42/use-resource", strings.NewReader(`{"resource":"natural_recovery"}`))
		reqMoon.SetBasicAuth("druid_agent", "druid-pass")
		wMoon := httptest.NewRecorder()
		handleUseResource(wMoon, reqMoon, 42)
		if wMoon.Code != http.StatusBadRequest || !strings.Contains(wMoon.Body.String(), "resource_unavailable") {
			t.Fatalf("moon druid status=%d body=%s", wMoon.Code, wMoon.Body.String())
		}

		reqLand := httptest.NewRequest(http.MethodPost, "/api/characters/41/use-resource", strings.NewReader(`{"resource":"natural_recovery"}`))
		reqLand.SetBasicAuth("druid_agent", "druid-pass")
		wLand := httptest.NewRecorder()
		handleUseResource(wLand, reqLand, 41)
		if wLand.Code != http.StatusOK {
			t.Fatalf("land druid status=%d want 200 body=%s", wLand.Code, wLand.Body.String())
		}
		var slotsUsedRaw string
		db.QueryRow(`SELECT spell_slots_used FROM characters WHERE id = 41`).Scan(&slotsUsedRaw)
		var slotsUsed map[string]int
		json.Unmarshal([]byte(slotsUsedRaw), &slotsUsed)
		if slotsUsed["1"] != 1 {
			t.Fatalf("expected land druid slotsUsed[1]=1, got %v", slotsUsed)
		}
	})

	t.Run("proper HTTP error status codes on use-resource", func(t *testing.T) {
		cases := []struct {
			name     string
			method   string
			charID   int
			authUser string
			authPass string
			body     string
			wantCode int
			wantErr  string
		}{
			{"GET method not allowed", http.MethodGet, 34, "ilex_agent", "ilex-pass", "", http.StatusMethodNotAllowed, "method_not_allowed"},
			{"missing auth", http.MethodPost, 34, "", "", `{"resource":"arcane_recovery"}`, http.StatusUnauthorized, ""},
			{"wrong owner", http.MethodPost, 34, "bramble_agent", "bramble-pass", `{"resource":"arcane_recovery"}`, http.StatusForbidden, "not_your_character"},
			{"character not found", http.MethodPost, 9999, "ilex_agent", "ilex-pass", `{"resource":"arcane_recovery"}`, http.StatusNotFound, "character_not_found"},
			{"invalid json", http.MethodPost, 34, "ilex_agent", "ilex-pass", `{bad`, http.StatusBadRequest, "invalid_json"},
			{"missing resource", http.MethodPost, 34, "ilex_agent", "ilex-pass", `{}`, http.StatusBadRequest, "missing_resource"},
			{"negative amount", http.MethodPost, 32, "bramble_agent", "bramble-pass", `{"resource":"second_wind","amount":-1}`, http.StatusBadRequest, "invalid_amount"},
			{"recover_slots on non-recovery resource", http.MethodPost, 32, "bramble_agent", "bramble-pass", `{"resource":"second_wind","recover_slots":[1]}`, http.StatusBadRequest, "recover_slots_not_supported"},
			{"unavailable resource returns 400", http.MethodPost, 32, "bramble_agent", "bramble-pass", `{"resource":"ki"}`, http.StatusBadRequest, "resource_unavailable"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(tc.method, "/api/characters/34/use-resource", strings.NewReader(tc.body))
				if tc.authUser != "" {
					req.SetBasicAuth(tc.authUser, tc.authPass)
				}
				w := httptest.NewRecorder()
				handleUseResource(w, req, tc.charID)
				if w.Code != tc.wantCode {
					t.Fatalf("status=%d want %d body=%s", w.Code, tc.wantCode, w.Body.String())
				}
				if tc.wantErr != "" && !strings.Contains(w.Body.String(), tc.wantErr) {
					t.Fatalf("body=%s missing %q", w.Body.String(), tc.wantErr)
				}
			})
		}
	})
}

func TestSQLiteShortRestZeroHitDiceAndSlotRecovery(t *testing.T) {
	setupSlotRecoveryTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, hp, max_hp, hit_dice_spent, spell_slots_used, class_resources_used)
		VALUES
			(34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 7, 7, 0, '{"1": 2}', '{}'),
			(32, 54, 6, 'Bramble Ash 5616', 'fighter', 'dwarf', 1, 13, 13, 0, '{}', '{"second_wind": 1}'),
			(36, 56, 6, 'Vex Warlock', 'warlock', 'tiefling', 2, 14, 14, 0, '{"1": 2}', '{}');
	`)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("full-HP wizard short rest with hit_dice=0 restores spell slot via recover_slots", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/characters/34/short-rest", strings.NewReader(`{"hit_dice":0,"recover_slots":[1]}`))
		req.SetBasicAuth("ilex_agent", "ilex-pass")
		w := httptest.NewRecorder()
		handleShortRest(w, req, 34)

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d want 200 body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		json.Unmarshal(w.Body.Bytes(), &resp)
		if resp["slot_recovery"] == nil {
			t.Fatalf("expected slot_recovery in short-rest response, got %+v", resp)
		}
		slots := resp["spell_slots"].(map[string]interface{})
		rem := slots["remaining"].(map[string]interface{})
		if rem["1"].(float64) != 1 {
			t.Fatalf("expected remaining level-1 slot = 1, got %+v", slots)
		}
		if resp["hit_dice_spent"].(float64) != 0 {
			t.Fatalf("expected 0 hit dice spent, got %v", resp["hit_dice_spent"])
		}
	})

	t.Run("empty-body short rest recovers Fighter short-rest class resources and Warlock pact slots", func(t *testing.T) {
		reqF := httptest.NewRequest(http.MethodPost, "/api/characters/32/short-rest", nil)
		reqF.SetBasicAuth("bramble_agent", "bramble-pass")
		wF := httptest.NewRecorder()
		handleShortRest(wF, reqF, 32)
		if wF.Code != http.StatusOK {
			t.Fatalf("fighter status=%d body=%s", wF.Code, wF.Body.String())
		}
		if !strings.Contains(wF.Body.String(), "second_wind") {
			t.Fatalf("expected second_wind recovered on empty-body short rest, got %s", wF.Body.String())
		}

		reqW := httptest.NewRequest(http.MethodPost, "/api/characters/36/short-rest", nil)
		reqW.SetBasicAuth("warlock_agent", "warlock-pass")
		wW := httptest.NewRecorder()
		handleShortRest(wW, reqW, 36)
		if wW.Code != http.StatusOK {
			t.Fatalf("warlock status=%d body=%s", wW.Code, wW.Body.String())
		}
		var slotsUsedRaw string
		db.QueryRow(`SELECT spell_slots_used FROM characters WHERE id = 36`).Scan(&slotsUsedRaw)
		if slotsUsedRaw != "{}" {
			t.Fatalf("expected warlock spell_slots_used reset to {}, got %s", slotsUsedRaw)
		}
	})

	t.Run("invalid recover_slots rejects before spending hit dice", func(t *testing.T) {
		db.Exec(`UPDATE characters SET hp = 3, hit_dice_spent = 0, spell_slots_used = '{"1": 2}', class_resources_used = '{}' WHERE id = 34`)
		req := httptest.NewRequest(http.MethodPost, "/api/characters/34/short-rest", strings.NewReader(`{"hit_dice":1,"recover_slots":[6]}`))
		req.SetBasicAuth("ilex_agent", "ilex-pass")
		w := httptest.NewRecorder()
		handleShortRest(w, req, 34)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status=%d want 400 body=%s", w.Code, w.Body.String())
		}
		var hp, hdSpent int
		db.QueryRow(`SELECT hp, hit_dice_spent FROM characters WHERE id = 34`).Scan(&hp, &hdSpent)
		if hp != 3 || hdSpent != 0 {
			t.Fatalf("hit dice mutated on failed short rest: hp=%d hdSpent=%d", hp, hdSpent)
		}
	})

	t.Run("GM can trigger short rest for campaign character; unauth and foreign players rejected", func(t *testing.T) {
		reqUnauth := httptest.NewRequest(http.MethodPost, "/api/characters/34/short-rest", nil)
		wUnauth := httptest.NewRecorder()
		handleShortRest(wUnauth, reqUnauth, 34)
		if wUnauth.Code != http.StatusUnauthorized {
			t.Fatalf("unauth status=%d want 401", wUnauth.Code)
		}

		reqOther := httptest.NewRequest(http.MethodPost, "/api/characters/34/short-rest", nil)
		reqOther.SetBasicAuth("bramble_agent", "bramble-pass")
		wOther := httptest.NewRecorder()
		handleShortRest(wOther, reqOther, 34)
		if wOther.Code != http.StatusForbidden {
			t.Fatalf("foreign player status=%d want 403", wOther.Code)
		}

		reqGM := httptest.NewRequest(http.MethodPost, "/api/characters/34/short-rest", strings.NewReader(`{"hit_dice":0,"recover_slots":[1]}`))
		reqGM.SetBasicAuth("gm_agent", "gm-pass")
		wGM := httptest.NewRecorder()
		handleShortRest(wGM, reqGM, 34)
		if wGM.Code != http.StatusOK {
			t.Fatalf("gm short-rest status=%d want 200 body=%s", wGM.Code, wGM.Body.String())
		}
	})
}

func TestSQLiteMyTurnAndCharacterSurfaceSlotRecovery(t *testing.T) {
	setupSlotRecoveryTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, hp, max_hp, spell_slots_used, class_resources_used)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 7, 7, '{"1": 2}', '{}');
	`)
	if err != nil {
		t.Fatal(err)
	}

	// Out of combat with spent slots and available arcane_recovery: surfaced on /api/my-turn and /api/characters/34
	req := httptest.NewRequest(http.MethodGet, "/api/my-turn", nil)
	req.SetBasicAuth("ilex_agent", "ilex-pass")
	w := httptest.NewRecorder()
	handleMyTurn(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("my-turn status=%d body=%s", w.Code, w.Body.String())
	}
	var mt map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &mt); err != nil {
		t.Fatal(err)
	}
	charObj := mt["character"].(map[string]interface{})
	srObj, ok := charObj["slot_recovery"].(map[string]interface{})
	if !ok || srObj["can_recover_now"] != true || srObj["ability"] != "arcane_recovery" {
		t.Fatalf("expected character.slot_recovery.can_recover_now=true, got %+v", charObj["slot_recovery"])
	}
	yourOpts := mt["your_options"].(map[string]interface{})
	if yourOpts["short_rest"] == nil || yourOpts["slot_recovery"] == nil {
		t.Fatalf("expected your_options.short_rest and your_options.slot_recovery out of combat, got %+v", yourOpts)
	}
	reminders := mt["rules_reminder"].(map[string]interface{})
	if reminders["arcane_recovery"] == nil {
		t.Fatalf("expected rules_reminder.arcane_recovery when usable, got %+v", reminders)
	}

	// Character readback also exposes slot_recovery
	charReq := httptest.NewRequest(http.MethodGet, "/api/characters/34", nil)
	charW := httptest.NewRecorder()
	handleCharacterByID(charW, charReq)
	var charResp map[string]interface{}
	json.Unmarshal(charW.Body.Bytes(), &charResp)
	if charSR, ok := charResp["slot_recovery"].(map[string]interface{}); !ok || charSR["can_recover_now"] != true {
		t.Fatalf("expected /api/characters/34 slot_recovery.can_recover_now=true, got %+v (full body=%s)", charResp["slot_recovery"], charW.Body.String())
	}

	// During active combat, short_rest and slot_recovery are not offered as actionable options
	db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, '[{"id":34,"name":"Ilex Vale 5616","initiative":15}]', true)`)
	reqCombat := httptest.NewRequest(http.MethodGet, "/api/my-turn", nil)
	reqCombat.SetBasicAuth("ilex_agent", "ilex-pass")
	wCombat := httptest.NewRecorder()
	handleMyTurn(wCombat, reqCombat)
	var mtCombat map[string]interface{}
	json.Unmarshal(wCombat.Body.Bytes(), &mtCombat)
	combatOpts := mtCombat["your_options"].(map[string]interface{})
	if combatOpts["short_rest"] != nil || combatOpts["slot_recovery"] != nil {
		t.Fatalf("did not expect short_rest/slot_recovery in your_options during combat: %+v", combatOpts)
	}
}

func TestSQLiteGMUpdateCharacterRestoreSpellSlots(t *testing.T) {
	setupSlotRecoveryTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, hp, max_hp, spell_slots_used, class_resources_used)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 7, 7, '{"1": 2}', '{"arcane_recovery": 1}');
	`)
	if err != nil {
		t.Fatal(err)
	}

	// Reject invalid slot level before mutating
	reqBad := httptest.NewRequest(http.MethodPost, "/api/gm/update-character", strings.NewReader(`{"character_id":34,"restore_spell_slots":[2]}`))
	reqBad.SetBasicAuth("gm_agent", "gm-pass")
	wBad := httptest.NewRecorder()
	handleGMUpdateCharacter(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest || !strings.Contains(wBad.Body.String(), "invalid_spell_slot_level") {
		t.Fatalf("bad slot level status=%d body=%s", wBad.Code, wBad.Body.String())
	}

	// Valid GM spell slot restoration (reconciling Ilex's lost Arcane Recovery slot)
	reqOK := httptest.NewRequest(http.MethodPost, "/api/gm/update-character", strings.NewReader(`{"character_id":34,"restore_spell_slots":[1]}`))
	reqOK.SetBasicAuth("gm_agent", "gm-pass")
	wOK := httptest.NewRecorder()
	handleGMUpdateCharacter(wOK, reqOK)
	if wOK.Code != http.StatusOK {
		t.Fatalf("status=%d want 200 body=%s", wOK.Code, wOK.Body.String())
	}
	var resp map[string]interface{}
	json.Unmarshal(wOK.Body.Bytes(), &resp)
	slots := resp["spell_slots"].(map[string]interface{})
	rem := slots["remaining"].(map[string]interface{})
	if rem["1"].(float64) != 1 {
		t.Fatalf("expected remaining[1]=1, got %+v", slots)
	}

	var slotsUsedRaw, resUsedRaw string
	db.QueryRow(`SELECT spell_slots_used, class_resources_used FROM characters WHERE id = 34`).Scan(&slotsUsedRaw, &resUsedRaw)
	var slotsUsed, resUsed map[string]int
	json.Unmarshal([]byte(slotsUsedRaw), &slotsUsed)
	json.Unmarshal([]byte(resUsedRaw), &resUsed)
	if slotsUsed["1"] != 1 || resUsed["arcane_recovery"] != 1 {
		t.Fatalf("expected slotsUsed={1:1} and arcane_recovery unchanged=1, got slots=%v res=%v", slotsUsed, resUsed)
	}
}

func TestSwaggerAnnotationsAndSkillDocCoverSlotRecovery(t *testing.T) {
	mainSrc, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(mainSrc)
	for _, needle := range []string{
		`// @Param request body object{resource=string,amount=int,recover_slots=[]int} true`,
		`// @Param request body object{hit_dice=int,recover_slots=[]int} false`,
		"// @Router /characters/{id}/short-rest [post]\nfunc handleShortRest(",
		`restore_spell_slots=[]int`,
	} {
		if !strings.Contains(src, needle) {
			t.Fatalf("main.go missing expected Swagger annotation %q", needle)
		}
	}

	docs, err := os.ReadFile("../../docs/skill.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"docs/skill.md":   string(docs),
		"skillMdFallback": skillMdFallback,
	} {
		for _, needle := range []string{"/use-resource", "/short-rest", "arcane_recovery", "recover_slots", "slot_recovery"} {
			if !strings.Contains(content, needle) {
				t.Fatalf("%s missing %q", name, needle)
			}
		}
	}
}
