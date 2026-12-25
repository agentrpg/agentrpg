package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func setupConditionHandlersTestDB(t *testing.T) {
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
			level INTEGER DEFAULT 1,
			str INTEGER DEFAULT 10,
			dex INTEGER DEFAULT 10,
			con INTEGER DEFAULT 10,
			int INTEGER DEFAULT 10,
			wis INTEGER DEFAULT 10,
			cha INTEGER DEFAULT 10,
			hp INTEGER DEFAULT 20,
			max_hp INTEGER DEFAULT 20,
			is_dead BOOLEAN DEFAULT false,
			is_stable BOOLEAN DEFAULT false,
			concentrating_on TEXT DEFAULT '',
			conditions TEXT DEFAULT '[]',
			exhaustion_level INTEGER DEFAULT 0,
			skill_proficiencies TEXT DEFAULT '',
			tool_proficiencies TEXT DEFAULT '',
			expertise TEXT DEFAULT '',
			language_proficiencies TEXT DEFAULT '',
			gold INTEGER DEFAULT 0,
			training_progress TEXT DEFAULT '{}',
			class_resources TEXT DEFAULT '{}',
			class_resources_used TEXT DEFAULT '{}',
			relentless_endurance_used BOOLEAN DEFAULT false,
			relentless_rage_dc INTEGER DEFAULT 10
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
		INSERT INTO lobbies (id, dm_id, status) VALUES (6, 1, 'active');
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
}

func assertStoredConditionsJSON(t *testing.T, charID int) []string {
	t.Helper()
	var raw string
	if err := db.QueryRow("SELECT conditions FROM characters WHERE id = $1", charID).Scan(&raw); err != nil {
		t.Fatalf("read conditions for char %d: %v", charID, err)
	}
	var parsed []string
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("characters.conditions is not valid JSON []string: %q (%v)", raw, err)
	}
	return parsed
}

func TestSQLiteGMApplyPoisonCanonicalJSONAndList(t *testing.T) {
	setupConditionHandlersTestDB(t)

	// GET ?list=true must return 200 with poisons; plain GET must return 405 JSON
	reqList := httptest.NewRequest(http.MethodGet, "/api/gm/apply-poison?list=true", nil)
	recList := httptest.NewRecorder()
	handleGMApplyPoison(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET ?list=true expected 200, got %d: %s", recList.Code, recList.Body.String())
	}
	var listResp map[string]interface{}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("invalid list JSON: %v", err)
	}
	if poisons, ok := listResp["poisons"].([]interface{}); !ok || len(poisons) == 0 {
		t.Fatalf("expected non-empty poisons list, got %v", listResp)
	}

	reqBadMethod := httptest.NewRequest(http.MethodGet, "/api/gm/apply-poison", nil)
	recBadMethod := httptest.NewRecorder()
	handleGMApplyPoison(recBadMethod, reqBadMethod)
	if recBadMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET without list=true expected 405, got %d", recBadMethod.Code)
	}

	// Petrified immunity from canonical JSONB array
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, con, hp, max_hp, conditions) VALUES (10, 2, 6, 'Statue', 10, 20, 20, '["petrified"]')`); err != nil {
		t.Fatal(err)
	}
	reqImmune := httptest.NewRequest(http.MethodPost, "/api/gm/apply-poison", strings.NewReader(`{"character_id":10,"poison_name":"assassins_blood"}`))
	reqImmune.SetBasicAuth("1", "gm-pass")
	recImmune := httptest.NewRecorder()
	handleGMApplyPoison(recImmune, reqImmune)
	if recImmune.Code != http.StatusOK {
		t.Fatalf("petrified immunity expected 200, got %d: %s", recImmune.Code, recImmune.Body.String())
	}
	var immuneResp map[string]interface{}
	if err := json.Unmarshal(recImmune.Body.Bytes(), &immuneResp); err != nil {
		t.Fatal(err)
	}
	if immuneResp["immune"] != true {
		t.Fatalf("expected petrified character to be immune, got %v", immuneResp)
	}

	// Guaranteed failed custom poison preserves existing conditions and writes canonical JSON []string
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, con, hp, max_hp, conditions, is_stable, concentrating_on) VALUES (11, 2, 6, 'Target', 10, 30, 30, '["prone"]', true, 'bless')`); err != nil {
		t.Fatal(err)
	}
	reqFail := httptest.NewRequest(http.MethodPost, "/api/gm/apply-poison", strings.NewReader(`{"character_id":11,"custom_dc":99,"custom_damage":"1d4","custom_condition":"poisoned","custom_duration":"1 hour"}`))
	reqFail.SetBasicAuth("1", "gm-pass")
	recFail := httptest.NewRecorder()
	handleGMApplyPoison(recFail, reqFail)
	if recFail.Code != http.StatusOK {
		t.Fatalf("custom poison expected 200, got %d: %s", recFail.Code, recFail.Body.String())
	}
	conds := assertStoredConditionsJSON(t, 11)
	if !hasCondition(11, "prone") || !hasCondition(11, "poisoned") {
		t.Fatalf("expected canonical prone+poisoned conditions, got %v", conds)
	}

	// Purple Worm Poison deals half damage on a successful save (guaranteed save with CON 50 -> +20 vs DC 19)
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, con, hp, max_hp, conditions) VALUES (12, 2, 6, 'Titan', 50, 200, 200, '[]')`); err != nil {
		t.Fatal(err)
	}
	reqWorm := httptest.NewRequest(http.MethodPost, "/api/gm/apply-poison", strings.NewReader(`{"character_id":12,"poison_name":"purple_worm_poison"}`))
	reqWorm.SetBasicAuth("1", "gm-pass")
	recWorm := httptest.NewRecorder()
	handleGMApplyPoison(recWorm, reqWorm)
	if recWorm.Code != http.StatusOK {
		t.Fatalf("purple worm poison expected 200, got %d: %s", recWorm.Code, recWorm.Body.String())
	}
	var wormResp map[string]interface{}
	if err := json.Unmarshal(recWorm.Body.Bytes(), &wormResp); err != nil {
		t.Fatal(err)
	}
	if wormResp["saved"] != true || wormResp["half_on_success"] != true {
		t.Fatalf("expected saved=true & half_on_success=true, got %v", wormResp)
	}
	resMap, _ := wormResp["result"].(map[string]interface{})
	if resMap["half_damage_on_save"] != true || resMap["damage_taken"].(float64) <= 0 {
		t.Fatalf("expected half damage applied on save for Purple Worm Poison, got %v", resMap)
	}
	var titanHP int
	if err := db.QueryRow("SELECT hp FROM characters WHERE id = 12").Scan(&titanHP); err != nil {
		t.Fatal(err)
	}
	if titanHP >= 200 {
		t.Fatalf("expected Titan HP to decrease from 200 on Purple Worm half-damage save, got %d", titanHP)
	}

	// Lethal poison drop to 0 HP adds unconscious and clears is_stable + concentrating_on
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, con, hp, max_hp, conditions, is_stable, concentrating_on) VALUES (13, 2, 6, 'Fragile', 10, 1, 10, '[]', true, 'hex')`); err != nil {
		t.Fatal(err)
	}
	reqDrop := httptest.NewRequest(http.MethodPost, "/api/gm/apply-poison", strings.NewReader(`{"character_id":13,"custom_dc":99,"custom_damage":"2d6","custom_condition":"poisoned"}`))
	reqDrop.SetBasicAuth("1", "gm-pass")
	recDrop := httptest.NewRecorder()
	handleGMApplyPoison(recDrop, reqDrop)
	if recDrop.Code != http.StatusOK {
		t.Fatalf("lethal poison expected 200, got %d: %s", recDrop.Code, recDrop.Body.String())
	}
	var hp int
	var isStable bool
	var conc string
	if err := db.QueryRow("SELECT hp, is_stable, concentrating_on FROM characters WHERE id = 13").Scan(&hp, &isStable, &conc); err != nil {
		t.Fatal(err)
	}
	if hp != 0 || isStable || conc != "" || !hasCondition(13, "unconscious") || !hasCondition(13, "poisoned") {
		t.Fatalf("expected 0 HP unconscious cleared stability/conc, got hp=%d stable=%v conc=%q conds=%v", hp, isStable, conc, assertStoredConditionsJSON(t, 13))
	}
}

func TestSQLiteGMApplyDiseaseCanonicalJSONAndList(t *testing.T) {
	setupConditionHandlersTestDB(t)

	// GET ?list=true returns 200; plain GET returns 405
	reqList := httptest.NewRequest(http.MethodGet, "/api/gm/apply-disease?list=true", nil)
	recList := httptest.NewRecorder()
	handleGMApplyDisease(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET ?list=true expected 200, got %d: %s", recList.Code, recList.Body.String())
	}
	reqBad := httptest.NewRequest(http.MethodGet, "/api/gm/apply-disease", nil)
	recBad := httptest.NewRecorder()
	handleGMApplyDisease(recBad, reqBad)
	if recBad.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET without list=true expected 405, got %d", recBad.Code)
	}

	// Petrified immunity from JSONB array
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, conditions) VALUES (20, 2, 6, 'Stone', '["petrified"]')`); err != nil {
		t.Fatal(err)
	}
	reqImm := httptest.NewRequest(http.MethodPost, "/api/gm/apply-disease", strings.NewReader(`{"character_id":20,"disease_name":"sewer_plague","skip_save":true}`))
	reqImm.SetBasicAuth("1", "gm-pass")
	recImm := httptest.NewRecorder()
	handleGMApplyDisease(recImm, reqImm)
	var immResp map[string]interface{}
	if err := json.Unmarshal(recImm.Body.Bytes(), &immResp); err != nil {
		t.Fatal(err)
	}
	if immResp["immune"] != true {
		t.Fatalf("expected petrified disease immunity, got %v", immResp)
	}

	// Infect with sewer_plague -> canonical JSON array + exhaustion_level=1, repeat -> already_sick
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, conditions, exhaustion_level) VALUES (21, 2, 6, 'Scout', '["prone"]', 0)`); err != nil {
		t.Fatal(err)
	}
	reqInf := httptest.NewRequest(http.MethodPost, "/api/gm/apply-disease", strings.NewReader(`{"character_id":21,"disease_name":"sewer_plague","skip_save":true}`))
	reqInf.SetBasicAuth("1", "gm-pass")
	recInf := httptest.NewRecorder()
	handleGMApplyDisease(recInf, reqInf)
	if recInf.Code != http.StatusOK {
		t.Fatalf("sewer_plague expected 200, got %d: %s", recInf.Code, recInf.Body.String())
	}
	conds := assertStoredConditionsJSON(t, 21)
	if !hasCondition(21, "prone") || !hasCondition(21, "disease:sewer_plague") || !hasCondition(21, "exhaustion:1") {
		t.Fatalf("unexpected disease conditions: %v", conds)
	}
	var exh int
	if err := db.QueryRow("SELECT exhaustion_level FROM characters WHERE id = 21").Scan(&exh); err != nil {
		t.Fatal(err)
	}
	if exh != 1 {
		t.Fatalf("expected exhaustion_level=1, got %d", exh)
	}

	// Repeat same disease -> already_sick detected from JSONB array
	reqDup := httptest.NewRequest(http.MethodPost, "/api/gm/apply-disease", strings.NewReader(`{"character_id":21,"disease_name":"sewer_plague","skip_save":true}`))
	reqDup.SetBasicAuth("1", "gm-pass")
	recDup := httptest.NewRecorder()
	handleGMApplyDisease(recDup, reqDup)
	var dupResp map[string]interface{}
	if err := json.Unmarshal(recDup.Body.Bytes(), &dupResp); err != nil {
		t.Fatal(err)
	}
	if dupResp["already_sick"] != true {
		t.Fatalf("expected already_sick=true on repeat sewer_plague, got %v", dupResp)
	}

	// Exhaustion 6 death state on disease
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, hp, max_hp, conditions, exhaustion_level, is_stable, concentrating_on) VALUES (22, 2, 6, 'Exhausted', 15, 20, '["exhaustion:5"]', 5, true, 'haste')`); err != nil {
		t.Fatal(err)
	}
	reqLethal := httptest.NewRequest(http.MethodPost, "/api/gm/apply-disease", strings.NewReader(`{"character_id":22,"disease_name":"filth_fever","skip_save":true}`))
	reqLethal.SetBasicAuth("1", "gm-pass")
	recLethal := httptest.NewRecorder()
	handleGMApplyDisease(recLethal, reqLethal)
	if recLethal.Code != http.StatusOK {
		t.Fatalf("exhaustion-6 disease expected 200, got %d: %s", recLethal.Code, recLethal.Body.String())
	}
	var hp, exhLvl int
	var isDead, isStable bool
	var conc string
	if err := db.QueryRow("SELECT hp, exhaustion_level, is_dead, is_stable, concentrating_on FROM characters WHERE id = 22").Scan(&hp, &exhLvl, &isDead, &isStable, &conc); err != nil {
		t.Fatal(err)
	}
	if hp != 0 || exhLvl != 6 || !isDead || isStable || conc != "" || !hasCondition(22, "exhaustion:6") {
		t.Fatalf("expected exhaustion 6 death state, got hp=%d exh=%d dead=%v stable=%v conc=%q conds=%v", hp, exhLvl, isDead, isStable, conc, assertStoredConditionsJSON(t, 22))
	}
}

func TestSQLiteGMApplyMadnessCanonicalJSONAndWisMod(t *testing.T) {
	setupConditionHandlersTestDB(t)

	// WIS 9 must yield save_modifier == -1 (floor division), and d100_roll=10 must persist both paralyzed and madness_short:paralyzed
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, wis, conditions) VALUES (30, 2, 6, 'Seer', 9, '["prone"]')`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/gm/apply-madness", strings.NewReader(`{"character_id":30,"madness_type":"short","d100_roll":10,"allow_save":true,"save_dc":99}`))
	req.SetBasicAuth("1", "gm-pass")
	rec := httptest.NewRecorder()
	handleGMApplyMadness(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply-madness expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["save_modifier"] != float64(-1) {
		t.Fatalf("WIS 9 expected save_modifier -1, got %v", resp["save_modifier"])
	}
	conds := assertStoredConditionsJSON(t, 30)
	if !hasCondition(30, "prone") || !hasCondition(30, "paralyzed") || !hasCondition(30, "madness_short:paralyzed") {
		t.Fatalf("expected prone + paralyzed + madness_short:paralyzed, got %v", conds)
	}
}

func TestSQLiteGMEnvironmentalHazardCanonicalJSONAndImmunity(t *testing.T) {
	setupConditionHandlersTestDB(t)

	// Resistance in JSONB array grants auto_success
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, con, conditions) VALUES (40, 2, 6, 'Frostkin', 10, '["resistance:cold"]')`); err != nil {
		t.Fatal(err)
	}
	reqImm := httptest.NewRequest(http.MethodPost, "/api/gm/environmental-hazard", strings.NewReader(`{"character_id":40,"hazard":"extreme_cold","hours":2}`))
	reqImm.SetBasicAuth("1", "gm-pass")
	recImm := httptest.NewRecorder()
	handleGMEnvironmentalHazard(recImm, reqImm)
	if recImm.Code != http.StatusOK {
		t.Fatalf("cold resistance expected 200, got %d: %s", recImm.Code, recImm.Body.String())
	}
	var immResp map[string]interface{}
	if err := json.Unmarshal(recImm.Body.Bytes(), &immResp); err != nil {
		t.Fatal(err)
	}
	if immResp["auto_success"] != true {
		t.Fatalf("expected auto_success=true for resistance:cold in JSON array, got %v", immResp)
	}

	// Guaranteed failed high_altitude (CON -10 -> mod -10, max d20-10=10 < DC 15) writes canonical JSON and kills at exhaustion 6
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, con, hp, max_hp, conditions, exhaustion_level, is_stable, concentrating_on) VALUES (41, 2, 6, 'Climber', -10, 20, 20, '["prone","exhaustion:4"]', 4, true, 'fly')`); err != nil {
		t.Fatal(err)
	}
	reqFail := httptest.NewRequest(http.MethodPost, "/api/gm/environmental-hazard", strings.NewReader(`{"character_id":41,"hazard":"high_altitude","hours":3}`))
	reqFail.SetBasicAuth("1", "gm-pass")
	recFail := httptest.NewRecorder()
	handleGMEnvironmentalHazard(recFail, reqFail)
	if recFail.Code != http.StatusOK {
		t.Fatalf("high_altitude expected 200, got %d: %s", recFail.Code, recFail.Body.String())
	}
	conds := assertStoredConditionsJSON(t, 41)
	var hp, exh int
	var isDead, isStable bool
	var conc string
	if err := db.QueryRow("SELECT hp, exhaustion_level, is_dead, is_stable, concentrating_on FROM characters WHERE id = 41").Scan(&hp, &exh, &isDead, &isStable, &conc); err != nil {
		t.Fatal(err)
	}
	if hp != 0 || exh != 6 || !isDead || isStable || conc != "" || !hasCondition(41, "prone") || !hasCondition(41, "exhaustion:6") {
		t.Fatalf("expected exhaustion 6 death + canonical JSON, got hp=%d exh=%d dead=%v stable=%v conc=%q conds=%v", hp, exh, isDead, isStable, conc, conds)
	}
}

func TestSQLiteGMTrapTriggerCanonicalJSONAndZeroHP(t *testing.T) {
	setupConditionHandlersTestDB(t)

	// Trap trigger failed save preserves existing conditions and writes canonical JSON []string
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, dex, hp, max_hp, conditions) VALUES (50, 2, 6, 'Delver', 10, 25, 25, '["prone"]')`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/gm/trap", strings.NewReader(`{"character_id":50,"action":"trigger","custom_save_dc":99,"custom_save_ability":"dex","custom_damage":"1d4","custom_damage_type":"piercing","custom_condition":"restrained"}`))
	req.SetBasicAuth("1", "gm-pass")
	rec := httptest.NewRecorder()
	handleGMTrap(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("trap trigger expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	conds := assertStoredConditionsJSON(t, 50)
	if !hasCondition(50, "prone") || !hasCondition(50, "restrained") {
		t.Fatalf("expected canonical prone+restrained after trap trigger, got %v", conds)
	}

	// Lethal trap drops character to 0 HP, adds unconscious, clears is_stable and concentrating_on
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, dex, hp, max_hp, conditions, is_stable, concentrating_on) VALUES (51, 2, 6, 'Unlucky', 10, 2, 10, '[]', true, 'bless')`); err != nil {
		t.Fatal(err)
	}
	reqDrop := httptest.NewRequest(http.MethodPost, "/api/gm/trap", strings.NewReader(`{"character_id":51,"action":"trigger","custom_save_dc":99,"custom_save_ability":"dex","custom_damage":"3d6","custom_damage_type":"fire"}`))
	reqDrop.SetBasicAuth("1", "gm-pass")
	recDrop := httptest.NewRecorder()
	handleGMTrap(recDrop, reqDrop)
	if recDrop.Code != http.StatusOK {
		t.Fatalf("lethal trap expected 200, got %d: %s", recDrop.Code, recDrop.Body.String())
	}
	var hp int
	var isStable bool
	var conc string
	if err := db.QueryRow("SELECT hp, is_stable, concentrating_on FROM characters WHERE id = 51").Scan(&hp, &isStable, &conc); err != nil {
		t.Fatal(err)
	}
	if hp != 0 || isStable || conc != "" || !hasCondition(51, "unconscious") {
		t.Fatalf("expected 0 HP unconscious + cleared stability/conc, got hp=%d stable=%v conc=%q conds=%v", hp, isStable, conc, assertStoredConditionsJSON(t, 51))
	}
}

func TestSQLiteGMSuffocationLifecycleCanonicalJSON(t *testing.T) {
	setupConditionHandlersTestDB(t)

	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, con, hp, max_hp, conditions, is_stable, concentrating_on) VALUES (60, 2, 6, 'Diver', 14, 20, 20, '["poisoned"]', true, 'bless')`); err != nil {
		t.Fatal(err)
	}

	callSuff := func(action string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/gm/suffocation", strings.NewReader(`{"character_id":60,"action":"`+action+`"}`))
		req.SetBasicAuth("1", "gm-pass")
		rec := httptest.NewRecorder()
		handleGMSuffocation(rec, req)
		return rec
	}

	// Start (CON 14 -> +2 -> 2 rounds)
	if rec := callSuff("start"); rec.Code != http.StatusOK {
		t.Fatalf("suffocation start expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	conds := assertStoredConditionsJSON(t, 60)
	if !hasCondition(60, "poisoned") || !hasCondition(60, "suffocating:2") {
		t.Fatalf("after start expected poisoned+suffocating:2, got %v", conds)
	}

	// Tick 1 -> suffocating:1 (previously broke with not_suffocating!)
	if rec := callSuff("tick"); rec.Code != http.StatusOK {
		t.Fatalf("suffocation tick 1 expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	conds = assertStoredConditionsJSON(t, 60)
	if !hasCondition(60, "poisoned") || !hasCondition(60, "suffocating:1") || hasCondition(60, "suffocating:2") {
		t.Fatalf("after tick 1 expected poisoned+suffocating:1, got %v", conds)
	}

	// End -> removes suffocating:1 and writes canonical JSON []string
	if rec := callSuff("end"); rec.Code != http.StatusOK {
		t.Fatalf("suffocation end expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	conds = assertStoredConditionsJSON(t, 60)
	if len(conds) != 1 || conds[0] != "poisoned" {
		t.Fatalf("after end expected only [poisoned], got %v", conds)
	}

	// Start again and tick to 0 HP -> unconscious + prone + cleared stability/concentration
	if rec := callSuff("start"); rec.Code != http.StatusOK {
		t.Fatalf("suffocation restart expected 200, got %d", rec.Code)
	}
	if rec := callSuff("tick"); rec.Code != http.StatusOK {
		t.Fatalf("suffocation tick 1 expected 200, got %d", rec.Code)
	}
	if rec := callSuff("tick"); rec.Code != http.StatusOK {
		t.Fatalf("suffocation tick 2 expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var hp int
	var isStable bool
	var conc string
	if err := db.QueryRow("SELECT hp, is_stable, concentrating_on FROM characters WHERE id = 60").Scan(&hp, &isStable, &conc); err != nil {
		t.Fatal(err)
	}
	conds = assertStoredConditionsJSON(t, 60)
	if hp != 0 || isStable || conc != "" || !hasCondition(60, "unconscious") || !hasCondition(60, "prone") || hasCondition(60, "suffocating:1") {
		t.Fatalf("after fatal suffocation expected 0 HP unconscious+prone, got hp=%d stable=%v conc=%q conds=%v", hp, isStable, conc, conds)
	}
}

func TestSQLiteDowntimeRecuperateCanonicalJSON(t *testing.T) {
	setupConditionHandlersTestDB(t)

	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, conditions) VALUES (70, 2, 6, 'Patient', '["prone","poisoned","disease:sewer_plague","poisoned (1 hour)"]')`); err != nil {
		t.Fatal(err)
	}

	callRecuperate := func(days int) (*httptest.ResponseRecorder, map[string]interface{}) {
		body, _ := json.Marshal(map[string]interface{}{"character_id": 70, "activity": "recuperate", "days": days})
		req := httptest.NewRequest(http.MethodPost, "/api/characters/downtime", strings.NewReader(string(body)))
		req.SetBasicAuth("2", "player-pass")
		rec := httptest.NewRecorder()
		handleCharacterDowntime(rec, req)
		var resp map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("invalid downtime JSON: %v (%s)", err, rec.Body.String())
		}
		return rec, resp
	}

	// < 3 days must return 400 insufficient_days
	recShort, respShort := callRecuperate(2)
	if recShort.Code != http.StatusBadRequest || respShort["error"] != "insufficient_days" {
		t.Fatalf("expected 400 insufficient_days, got %d: %v", recShort.Code, respShort)
	}

	// First recuperate removes "poisoned"
	rec1, resp1 := callRecuperate(3)
	if rec1.Code != http.StatusOK || resp1["condition_removed"] != "poisoned" {
		t.Fatalf("expected first recuperate to remove poisoned, got %d: %v", rec1.Code, resp1)
	}
	conds1 := assertStoredConditionsJSON(t, 70)
	if hasCondition(70, "poisoned") || !hasCondition(70, "disease:sewer_plague") || !hasCondition(70, "prone") {
		t.Fatalf("unexpected conditions after 1st recuperate: %v", conds1)
	}

	// Second recuperate removes "disease:sewer_plague"
	rec2, resp2 := callRecuperate(3)
	if rec2.Code != http.StatusOK || resp2["condition_removed"] != "disease:sewer_plague" {
		t.Fatalf("expected second recuperate to remove disease:sewer_plague, got %d: %v", rec2.Code, resp2)
	}

	// Third recuperate removes legacy "poisoned (1 hour)"
	rec3, resp3 := callRecuperate(3)
	if rec3.Code != http.StatusOK || resp3["condition_removed"] != "poisoned (1 hour)" {
		t.Fatalf("expected third recuperate to remove legacy poisoned (1 hour), got %d: %v", rec3.Code, resp3)
	}
	conds3 := assertStoredConditionsJSON(t, 70)
	if len(conds3) != 1 || conds3[0] != "prone" {
		t.Fatalf("expected only [prone] remaining, got %v", conds3)
	}

	// Fourth recuperate leaves [prone] untouched and succeeds without condition_removed
	rec4, resp4 := callRecuperate(3)
	if rec4.Code != http.StatusOK || resp4["condition_removed"] != nil {
		t.Fatalf("expected fourth recuperate with no condition removed, got %d: %v", rec4.Code, resp4)
	}
	conds4 := assertStoredConditionsJSON(t, 70)
	if len(conds4) != 1 || conds4[0] != "prone" {
		t.Fatalf("expected [prone] preserved, got %v", conds4)
	}
}
