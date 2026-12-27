package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func setupFeatureSchemaTestDB(t *testing.T) {
	t.Helper()
	original := db
	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	db = database
	t.Cleanup(func() {
		database.Close()
		db = original
	})

	_, err = db.Exec(`
		CREATE TABLE agents (id INTEGER PRIMARY KEY, password_hash TEXT, salt TEXT, verified BOOLEAN);
		CREATE TABLE lobbies (id INTEGER PRIMARY KEY, dm_id INTEGER, status TEXT DEFAULT 'active');
		CREATE TABLE characters (
			id INTEGER PRIMARY KEY,
			agent_id INTEGER DEFAULT 2,
			lobby_id INTEGER,
			name TEXT,
			class TEXT DEFAULT 'fighter',
			subclass TEXT DEFAULT '',
			race TEXT DEFAULT 'human',
			level INTEGER DEFAULT 5,
			str INTEGER DEFAULT 14,
			dex INTEGER DEFAULT 16,
			con INTEGER DEFAULT 14,
			intl INTEGER DEFAULT 10,
			wis INTEGER DEFAULT 14,
			cha INTEGER DEFAULT 16,
			hp INTEGER DEFAULT 30,
			max_hp INTEGER DEFAULT 40,
			is_dead BOOLEAN DEFAULT false,
			is_stable BOOLEAN DEFAULT true,
			concentrating_on TEXT DEFAULT '',
			conditions TEXT DEFAULT '[]',
			reaction_used BOOLEAN DEFAULT false,
			action_used BOOLEAN DEFAULT false,
			class_levels TEXT DEFAULT '{}',
			class_resources TEXT DEFAULT '{}',
			class_resources_used TEXT DEFAULT '{}',
			spell_slots_used TEXT DEFAULT '{}',
			pact_slots_used TEXT DEFAULT '{}',
			subclass_choices TEXT DEFAULT '{}',
			breath_weapon_used BOOLEAN DEFAULT false,
			draconic_ancestry TEXT DEFAULT '',
			hellish_rebuke_used BOOLEAN DEFAULT false,
			darkness_racial_used BOOLEAN DEFAULT false,
			wholeness_of_body_used BOOLEAN DEFAULT false,
			divine_intervention_failed BOOLEAN DEFAULT false,
			divine_intervention_cooldown_until DATETIME,
			eldritch_master_used BOOLEAN DEFAULT false,
			fiendish_resilience_type TEXT DEFAULT '',
			damage_resistances TEXT DEFAULT '',
			damage_immunities TEXT DEFAULT ''
		);
		CREATE TABLE combat_state (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER UNIQUE,
			round_number INTEGER DEFAULT 1,
			current_turn_index INTEGER DEFAULT 0,
			turn_order TEXT DEFAULT '[]',
			active BOOLEAN DEFAULT true,
			lair_action_used_round INTEGER DEFAULT 0,
			turn_started_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE monsters (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			slug TEXT UNIQUE NOT NULL,
			name TEXT NOT NULL,
			size TEXT DEFAULT 'Medium',
			type TEXT DEFAULT '',
			ac INTEGER DEFAULT 12,
			hp INTEGER DEFAULT 40,
			str INTEGER DEFAULT 10,
			dex INTEGER DEFAULT 10,
			con INTEGER DEFAULT 10,
			intl INTEGER DEFAULT 10,
			wis INTEGER DEFAULT 10,
			cha INTEGER DEFAULT 10,
			cr TEXT DEFAULT '1',
			lair_actions TEXT DEFAULT '[]',
			damage_resistances TEXT DEFAULT '',
			damage_immunities TEXT DEFAULT '',
			damage_vulnerabilities TEXT DEFAULT '',
			condition_immunities TEXT DEFAULT ''
		);
		CREATE TABLE actions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER,
			character_id INTEGER,
			action_type TEXT,
			description TEXT,
			result TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);
		INSERT INTO lobbies (id, dm_id, status) VALUES (6, 1, 'active'), (7, 1, 'active');
	`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO agents VALUES (1, $1, 'salt', true)", hashPassword("gm-pass", "salt")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO agents VALUES (2, $1, 'salt', true)", hashPassword("player-pass", "salt")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO agents VALUES (3, $1, 'salt', true)", hashPassword("other-pass", "salt")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		INSERT INTO monsters (slug, name, type, ac, hp, dex, con, lair_actions, damage_resistances, damage_immunities)
		VALUES
		('adult-red-dragon', 'Adult Red Dragon', 'dragon', 19, 256, 10, 25,
		 '[{"name":"Magma Eruption","desc":"Magma erupts from a point on the ground."}]', '', 'fire'),
		('goblin', 'Goblin', 'humanoid', 15, 25, 14, 10, '[]', '', '')
	`); err != nil {
		t.Fatal(err)
	}
}

func doFeatureReq(t *testing.T, handler http.HandlerFunc, method, target, body, user, pass string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func TestFeatureSchema_GMDeflectMissiles(t *testing.T) {
	setupFeatureSchemaTestDB(t)

	// Multiclass monk in lobby 7 (second active campaign for GM 1)
	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, level, dex, class_levels, class_resources_used)
		VALUES (10, 2, 7, 'Kael', 'fighter', 7, 18, '{"fighter":2,"monk":5}', '{"ki":1,"focus":2}')
	`); err != nil {
		t.Fatal(err)
	}
	// Character without lobby
	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, level)
		VALUES (11, 2, NULL, 'Wanderer', 'monk', 5)
	`); err != nil {
		t.Fatal(err)
	}

	// Method & auth & validation guards
	if rec := doFeatureReq(t, handleGMDeflectMissiles, http.MethodGet, "/api/gm/deflect-missiles", "", "", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET expected 405, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doFeatureReq(t, handleGMDeflectMissiles, http.MethodPost, "/api/gm/deflect-missiles", `{}`, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth expected 401, got %d", rec.Code)
	}
	if rec := doFeatureReq(t, handleGMDeflectMissiles, http.MethodPost, "/api/gm/deflect-missiles", `{bad`, "1", "gm-pass"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json expected 400, got %d", rec.Code)
	}
	if rec := doFeatureReq(t, handleGMDeflectMissiles, http.MethodPost, "/api/gm/deflect-missiles", `{"character_id":11,"damage":2}`, "1", "gm-pass"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "character_not_in_campaign") {
		t.Fatalf("no-campaign expected 400 character_not_in_campaign, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doFeatureReq(t, handleGMDeflectMissiles, http.MethodPost, "/api/gm/deflect-missiles", `{"character_id":10,"damage":2}`, "2", "player-pass"); rec.Code != http.StatusForbidden {
		t.Fatalf("non-GM expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// Catch & throw back: damage 1 is guaranteed <= 1d10 + 4 DEX + 5 monk = [10..19]
	rec := doFeatureReq(t, handleGMDeflectMissiles, http.MethodPost, "/api/gm/deflect-missiles",
		`{"character_id":10,"damage":1,"attacker_name":"Bandit","attacker_ac":12,"throw_back":true}`, "1", "gm-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["caught"] != true || resp["throw_back"] == nil {
		t.Fatalf("expected caught + throw_back, got %+v", resp)
	}

	// Verify ki incremented in class_resources_used JSONB while preserving other keys
	var rawRes string
	if err := db.QueryRow(`SELECT class_resources_used FROM characters WHERE id = 10`).Scan(&rawRes); err != nil {
		t.Fatal(err)
	}
	resMap := parseClassResourcesUsed([]byte(rawRes))
	if resMap["ki"] != 2 || resMap["focus"] != 2 {
		t.Fatalf("expected ki=2, focus=2, got %+v", resMap)
	}
}

func TestFeatureSchema_GMLairAction(t *testing.T) {
	setupFeatureSchemaTestDB(t)

	// No active combat yet on lobby 7 -> 409
	if rec := doFeatureReq(t, handleGMLairAction, http.MethodGet, "/api/gm/lair-action", "", "", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET expected 405, got %d", rec.Code)
	}
	if rec := doFeatureReq(t, handleGMLairAction, http.MethodPost, "/api/gm/lair-action",
		`{"campaign_id":7,"combatant_id":-1,"action_name":"Magma Eruption"}`, "1", "gm-pass"); rec.Code != http.StatusConflict {
		t.Fatalf("no active combat expected 409, got %d: %s", rec.Code, rec.Body.String())
	}

	turnOrder := `[{"id":-1,"name":"Adult Red Dragon","initiative":20,"is_monster":true,"monster_key":"ADULT-RED-DRAGON","hp":256,"max_hp":256}]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, turn_order, active, lair_action_used_round) VALUES (7, 2, $1, true, 0)`, turnOrder); err != nil {
		t.Fatal(err)
	}

	// Non-GM rejected
	if rec := doFeatureReq(t, handleGMLairAction, http.MethodPost, "/api/gm/lair-action",
		`{"campaign_id":7,"combatant_id":-1,"action_name":"Magma Eruption"}`, "2", "player-pass"); rec.Code != http.StatusForbidden {
		t.Fatalf("non-GM expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// Predefined lair action succeeds using round_number and case-insensitive slug lookup
	rec := doFeatureReq(t, handleGMLairAction, http.MethodPost, "/api/gm/lair-action",
		`{"campaign_id":7,"combatant_id":-1,"action_name":"magma eruption"}`, "1", "gm-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("lair action expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var usedRound int
	if err := db.QueryRow(`SELECT lair_action_used_round FROM combat_state WHERE lobby_id = 7`).Scan(&usedRound); err != nil {
		t.Fatal(err)
	}
	if usedRound != 2 {
		t.Fatalf("expected lair_action_used_round=2, got %d", usedRound)
	}

	// Second lair action in same round rejected
	if rec := doFeatureReq(t, handleGMLairAction, http.MethodPost, "/api/gm/lair-action",
		`{"campaign_id":7,"combatant_id":-1,"custom_action":"Tremor"}`, "1", "gm-pass"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "lair_action_used") {
		t.Fatalf("second lair action expected 400 lair_action_used, got %d: %s", rec.Code, rec.Body.String())
	}

	var actionCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE lobby_id = 7 AND action_type = 'lair_action'`).Scan(&actionCount); err != nil || actionCount != 1 {
		t.Fatalf("expected 1 logged lair_action in lobby 7, got %d (err=%v)", actionCount, err)
	}
}

func TestFeatureSchema_GMDiamondSoul(t *testing.T) {
	setupFeatureSchemaTestDB(t)

	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, level, wis, class_levels, class_resources_used)
		VALUES (20, 2, 6, 'Sora', 'monk', 15, 18, '{"monk":14,"rogue":1}', '{"ki":2,"extra":9}')
	`); err != nil {
		t.Fatal(err)
	}

	if rec := doFeatureReq(t, handleGMDiamondSoul, http.MethodGet, "/api/gm/diamond-soul", "", "", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET expected 405, got %d", rec.Code)
	}
	if rec := doFeatureReq(t, handleGMDiamondSoul, http.MethodPost, "/api/gm/diamond-soul",
		`{"character_id":20,"ability":"wis","dc":15}`, "2", "player-pass"); rec.Code != http.StatusForbidden {
		t.Fatalf("non-GM expected 403, got %d", rec.Code)
	}

	rec := doFeatureReq(t, handleGMDiamondSoul, http.MethodPost, "/api/gm/diamond-soul",
		`{"character_id":20,"ability":"wis","dc":15}`, "1", "gm-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("Diamond Soul expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var rawRes string
	if err := db.QueryRow(`SELECT class_resources_used FROM characters WHERE id = 20`).Scan(&rawRes); err != nil {
		t.Fatal(err)
	}
	resMap := parseClassResourcesUsed([]byte(rawRes))
	if resMap["ki"] != 3 || resMap["extra"] != 9 {
		t.Fatalf("expected ki=3, extra=9, got %+v", resMap)
	}
}

func TestFeatureSchema_BreathWeaponAndInfernalLegacy(t *testing.T) {
	setupFeatureSchemaTestDB(t)

	// Dragonborn (id 30), low-HP target PC (id 31), Tiefling (id 32)
	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, con, cha, hp, max_hp, concentrating_on, is_stable, draconic_ancestry)
		VALUES
		(30, 2, 6, 'Rhogar', 'fighter', 'Dragonborn', 6, 16, 10, 40, 40, '', true, 'red'),
		(31, 3, 6, 'Bram', 'wizard', 'Human', 1, 10, 10, 1, 8, 'bless', true, ''),
		(32, 2, 6, 'Morthos', 'warlock', 'Tiefling', 5, 12, 18, 30, 30, '', true, '')
	`); err != nil {
		t.Fatal(err)
	}

	// Active combat with fire-immune Adult Red Dragon (-1) and Goblin (-2)
	turnOrder := `[{"id":-1,"name":"Adult Red Dragon","initiative":15,"is_monster":true,"monster_key":"adult-red-dragon","hp":256,"max_hp":256},{"id":-2,"name":"Goblin","initiative":12,"is_monster":true,"monster_key":"goblin","hp":25,"max_hp":25}]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, turn_order, active) VALUES (6, 1, $1, true)`, turnOrder); err != nil {
		t.Fatal(err)
	}

	// Breath Weapon method guard + execution against PC (31) and fire-immune monster (-1) and goblin (-2)
	if rec := doFeatureReq(t, handleCharacterBreathWeapon, http.MethodPut, "/api/characters/breath-weapon", "", "", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT breath-weapon expected 405, got %d", rec.Code)
	}
	rec := doFeatureReq(t, handleCharacterBreathWeapon, http.MethodPost, "/api/characters/breath-weapon",
		`{"character_id":30,"target_ids":[31,-1,-2],"description":"Fire cone"}`, "2", "player-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("breath-weapon expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Low-HP PC (1 HP) takes at least floor(3/2)=1 damage -> clamped to 0 HP, unconscious, concentration cleared
	var bramHP int
	var bramConds, bramConc string
	var bramStable bool
	if err := db.QueryRow(`SELECT hp, conditions, is_stable, concentrating_on FROM characters WHERE id = 31`).Scan(&bramHP, &bramConds, &bramStable, &bramConc); err != nil {
		t.Fatal(err)
	}
	if bramHP != 0 || !strings.Contains(bramConds, "unconscious") || bramStable || bramConc != "" {
		t.Fatalf("expected Bram 0 HP unconscious/unstable/no-conc, got hp=%d conds=%s stable=%v conc=%q", bramHP, bramConds, bramStable, bramConc)
	}

	// Second breath weapon call rejected with 409
	if rec := doFeatureReq(t, handleCharacterBreathWeapon, http.MethodPost, "/api/characters/breath-weapon",
		`{"character_id":30,"target_ids":[-2]}`, "2", "player-pass"); rec.Code != http.StatusConflict {
		t.Fatalf("exhausted breath weapon expected 409, got %d", rec.Code)
	}

	// Verify Adult Red Dragon stayed at 256 HP (fire immune) and Goblin dropped below 25 HP
	var updatedTurnOrder string
	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&updatedTurnOrder); err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		ID int `json:"id"`
		HP int `json:"hp"`
	}
	if err := json.Unmarshal([]byte(updatedTurnOrder), &entries); err != nil {
		t.Fatal(err)
	}
	if entries[0].HP != 256 || entries[1].HP >= 25 {
		t.Fatalf("expected dragon HP=256 and goblin HP<25, got %+v", entries)
	}

	// Infernal Legacy: Hellish Rebuke against active-combat monster (-2) + Darkness
	if rec := doFeatureReq(t, handleCharacterInfernalLegacy, http.MethodPut, "/api/characters/infernal-legacy", "", "", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT infernal-legacy expected 405, got %d", rec.Code)
	}
	if rec := doFeatureReq(t, handleCharacterInfernalLegacy, http.MethodPost, "/api/characters/infernal-legacy",
		`{"character_id":32,"spell":"hellish_rebuke","target_id":-999}`, "2", "player-pass"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing monster target expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doFeatureReq(t, handleCharacterInfernalLegacy, http.MethodPost, "/api/characters/infernal-legacy",
		`{"character_id":32,"spell":"hellish_rebuke","target_id":-1}`, "2", "player-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("hellish_rebuke expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var hrResp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &hrResp); err != nil {
		t.Fatal(err)
	}
	if hrResp["final_damage"].(float64) != 0 || hrResp["monster_hp_after"].(float64) != 256 {
		t.Fatalf("expected fire-immune dragon 0 final damage & 256 HP, got %+v", hrResp)
	}
	if rec := doFeatureReq(t, handleCharacterInfernalLegacy, http.MethodPost, "/api/characters/infernal-legacy",
		`{"character_id":32,"spell":"darkness"}`, "2", "player-pass"); rec.Code != http.StatusOK {
		t.Fatalf("darkness expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var actionCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE lobby_id = 6`).Scan(&actionCount); err != nil || actionCount != 3 {
		t.Fatalf("expected 3 logged actions (breath + hellish_rebuke + darkness), got %d (err=%v)", actionCount, err)
	}
}

func TestFeatureSchema_WholenessDivineInterventionEldritchMasterAndShadows(t *testing.T) {
	setupFeatureSchemaTestDB(t)

	// Open Hand Monk multiclass (40), dead Monk (41), Cleric 20 (42), single-class Warlock 20 (43), multiclass Warlock 20 / Wizard 1 (44)
	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, subclass, level, hp, max_hp, is_dead, class_levels, pact_slots_used, spell_slots_used, conditions)
		VALUES
		(40, 2, 6, 'Lin', 'fighter', 'open hand', 8, 10, 40, false, '{"fighter":2,"monk":6}', '{}', '{}', '[]'),
		(41, 2, 6, 'Fallen', 'monk', 'open hand', 6, 0, 30, true, '{}', '{}', '{}', '[]'),
		(42, 2, 6, 'Aurelia', 'cleric', 'life', 20, 100, 100, false, '{}', '{}', '{}', '[]'),
		(43, 2, 6, 'Vexen', 'warlock', 'fiend', 20, 90, 90, false, '{"warlock":20}', '{"5":3}', '{"1":1}', '["invisible:one_with_shadows"]'),
		(44, 2, 6, 'Nyx', 'warlock', 'fiend', 21, 90, 90, false, '{"warlock":20,"wizard":1}', '{"5":2}', '{"1":2}', '[]')
	`); err != nil {
		t.Fatal(err)
	}

	// Wholeness of Body: dead monk rejected 409; multiclass monk heals 3 * 6 = 18 HP (10 -> 28)
	if rec := doFeatureReq(t, handleCharacterWholenessOfBody, http.MethodPost, "/api/characters/wholeness-of-body",
		`{"character_id":41}`, "2", "player-pass"); rec.Code != http.StatusConflict {
		t.Fatalf("dead monk wholeness expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	rec := doFeatureReq(t, handleCharacterWholenessOfBody, http.MethodPost, "/api/characters/wholeness-of-body",
		`{"character_id":40}`, "2", "player-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("wholeness expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var linHP int
	if err := db.QueryRow(`SELECT hp FROM characters WHERE id = 40`).Scan(&linHP); err != nil || linHP != 28 {
		t.Fatalf("expected Lin HP=28 (10 + 3*6), got %d (err=%v)", linHP, err)
	}

	// Divine Intervention level 20 auto-succeeds, sets 7-day cooldown, second call returns 409 on_cooldown
	rec = doFeatureReq(t, handleCharacterDivineIntervention, http.MethodPost, "/api/characters/divine-intervention",
		`{"character_id":42,"plea":"Calm the storm"}`, "2", "player-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("divine intervention expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var cooldown sql.NullTime
	if err := db.QueryRow(`SELECT divine_intervention_cooldown_until FROM characters WHERE id = 42`).Scan(&cooldown); err != nil || !cooldown.Valid || cooldown.Time.Before(time.Now().Add(6*24*time.Hour)) {
		t.Fatalf("expected 7-day cooldown, got valid=%v time=%v err=%v", cooldown.Valid, cooldown.Time, err)
	}
	if rec := doFeatureReq(t, handleCharacterDivineIntervention, http.MethodPost, "/api/characters/divine-intervention",
		`{"character_id":42}`, "2", "player-pass"); rec.Code != http.StatusConflict {
		t.Fatalf("cooldown divine intervention expected 409, got %d", rec.Code)
	}

	// Eldritch Master single-class restores JSONB pact_slots_used + spell_slots_used to '{}'
	rec = doFeatureReq(t, handleCharacterEldritchMaster, http.MethodPost, "/api/characters/eldritch-master",
		`{"character_id":43}`, "2", "player-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("eldritch master single-class expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var pactJSON, spellJSON string
	if err := db.QueryRow(`SELECT pact_slots_used, spell_slots_used FROM characters WHERE id = 43`).Scan(&pactJSON, &spellJSON); err != nil {
		t.Fatal(err)
	}
	if pactJSON != "{}" || spellJSON != "{}" {
		t.Fatalf("single-class expected '{}' / '{}', got %s / %s", pactJSON, spellJSON)
	}

	// Eldritch Master multiclass preserves non-Warlock spell_slots_used
	rec = doFeatureReq(t, handleCharacterEldritchMaster, http.MethodPost, "/api/characters/eldritch-master",
		`{"character_id":44}`, "2", "player-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("eldritch master multiclass expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if err := db.QueryRow(`SELECT pact_slots_used, spell_slots_used FROM characters WHERE id = 44`).Scan(&pactJSON, &spellJSON); err != nil {
		t.Fatal(err)
	}
	if pactJSON != "{}" || spellJSON != `{"1":2}` {
		t.Fatalf("multiclass expected '{}' / '{\"1\":2}', got %s / %s", pactJSON, spellJSON)
	}

	// removeOneWithShadowsInvisibility logs into actions.lobby_id without Postgres-only NOW()
	if !removeOneWithShadowsInvisibility(43) {
		t.Fatalf("expected removeOneWithShadowsInvisibility to return true")
	}
	var actionCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE lobby_id = 6`).Scan(&actionCount); err != nil || actionCount != 5 {
		t.Fatalf("expected 5 logged actions in lobby 6, got %d (err=%v)", actionCount, err)
	}
}
