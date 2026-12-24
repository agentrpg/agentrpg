package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func setupCombatTurnOrderTestDB(t *testing.T) *sql.DB {
	t.Helper()

	originalDB := db
	testDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite db: %v", err)
	}
	testDB.SetMaxOpenConns(1)
	db = testDB
	t.Cleanup(func() {
		_ = testDB.Close()
		db = originalDB
	})

	gmHash := hashPassword("gm-secret", "gm-salt")
	playerHash := hashPassword("player-secret", "player-salt")
	otherHash := hashPassword("other-secret", "other-salt")

	schema := `
PRAGMA foreign_keys = ON;
CREATE TABLE agents (
	id INTEGER PRIMARY KEY,
	name TEXT,
	email TEXT,
	password_hash TEXT,
	salt TEXT,
	verified BOOLEAN
);
CREATE TABLE lobbies (
	id INTEGER PRIMARY KEY,
	name TEXT,
	dm_id INTEGER,
	status TEXT DEFAULT 'active'
);
CREATE TABLE characters (
	id INTEGER PRIMARY KEY,
	agent_id INTEGER,
	lobby_id INTEGER,
	name TEXT,
	class TEXT,
	subclass TEXT DEFAULT '',
	race TEXT DEFAULT 'human',
	level INTEGER DEFAULT 1,
	hp INTEGER DEFAULT 20,
	max_hp INTEGER DEFAULT 20,
	str INTEGER DEFAULT 10,
	dex INTEGER DEFAULT 10,
	con INTEGER DEFAULT 10,
	intl INTEGER DEFAULT 10,
	wis INTEGER DEFAULT 10,
	cha INTEGER DEFAULT 10,
	conditions TEXT DEFAULT '[]',
	class_levels TEXT DEFAULT '{}',
	class_resources TEXT DEFAULT '{}',
	class_resources_used TEXT DEFAULT '{}',
	spell_slots_used TEXT DEFAULT '{}',
	action_used BOOLEAN DEFAULT false,
	bonus_action_used BOOLEAN DEFAULT false,
	reaction_used BOOLEAN DEFAULT false,
	movement_remaining INTEGER DEFAULT 30,
	is_stable BOOLEAN DEFAULT false,
	is_dead BOOLEAN DEFAULT false,
	concentrating_on TEXT DEFAULT '',
	relentless_rage_uses INTEGER DEFAULT 0,
	relentless_endurance_used BOOLEAN DEFAULT false,
	quivering_palm_target INTEGER,
	status TEXT DEFAULT 'active'
);
CREATE TABLE combat_state (
	lobby_id INTEGER PRIMARY KEY,
	active BOOLEAN DEFAULT true,
	round_number INTEGER DEFAULT 1,
	current_turn_index INTEGER DEFAULT 0,
	turn_order TEXT DEFAULT '[]',
	turn_started_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE spells (
	slug TEXT PRIMARY KEY,
	name TEXT,
	level INTEGER,
	school TEXT,
	damage_dice TEXT,
	damage_type TEXT,
	saving_throw TEXT,
	description TEXT,
	is_ritual BOOLEAN DEFAULT false,
	damage_at_slot_level TEXT DEFAULT '{}',
	damage_at_character_level TEXT DEFAULT '{}'
);
CREATE TABLE monsters (
	slug TEXT PRIMARY KEY,
	name TEXT,
	ac INTEGER DEFAULT 12,
	hp INTEGER DEFAULT 50,
	dex INTEGER DEFAULT 14,
	damage_resistances TEXT DEFAULT '',
	damage_immunities TEXT DEFAULT '',
	damage_vulnerabilities TEXT DEFAULT '',
	legendary_resistances INTEGER DEFAULT 0,
	legendary_action_count INTEGER DEFAULT 0,
	legendary_actions TEXT DEFAULT '[]'
);
CREATE TABLE actions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	lobby_id INTEGER,
	character_id INTEGER REFERENCES characters(id),
	action_type TEXT,
	description TEXT,
	result TEXT,
	created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
`
	if _, err := testDB.Exec(schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	_, err = testDB.Exec(`
INSERT INTO agents (id, name, email, password_hash, salt, verified) VALUES
	(1, 'GM', 'gm@example.com', $1, 'gm-salt', true),
	(2, 'Player', 'player@example.com', $2, 'player-salt', true),
	(3, 'OtherGM', 'other@example.com', $3, 'other-salt', true);
INSERT INTO lobbies (id, name, dm_id, status) VALUES
	(6, 'Refresh Party', 1, 'active'),
	(7, 'Other Campaign', 3, 'active');
INSERT INTO spells (slug, name, level, school, damage_dice, damage_type, saving_throw, description, is_ritual, damage_at_slot_level)
VALUES ('fireball', 'Fireball', 3, 'evocation', '8d6', 'fire', 'DEX', 'A bright streak flashes...', false, '{"3":"8d6"}');
INSERT INTO monsters (slug, name, ac, hp, dex, legendary_resistances, legendary_action_count, legendary_actions)
VALUES ('ancient-wyrm', 'Ancient Wyrm', 19, 200, 14, 3, 3, '[{"name":"Tail Attack","desc":"Makes a tail attack.","cost":1},{"name":"Wing Attack","desc":"Beats its wings.","cost":2}]');
`, gmHash, playerHash, otherHash)
	if err != nil {
		t.Fatalf("seed base rows: %v", err)
	}
	return testDB
}

func richTurnOrderJSON() string {
	return `[
		{"id":32,"name":"Bramble","initiative":20,"dex_score":14,"is_thiefs_reflexes_turn":false,"custom_player":"keep-player"},
		{"id":-1,"name":"Ancient Wyrm","initiative":18,"dex_score":14,"is_monster":true,"monster_key":"ancient-wyrm","hp":200,"max_hp":200,"ac":19,"con_mod":0,"wis_mod":0,"conditions":"prone","legendary_resistances":3,"legendary_resistances_used":1,"legendary_actions_total":3,"legendary_actions_used":1,"custom_note":"keep-monster"}
	]`
}

func decodeTurnOrderByID(t *testing.T, raw string) map[int]map[string]interface{} {
	t.Helper()
	var list []map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatalf("unmarshal turn_order %q: %v", raw, err)
	}
	out := make(map[int]map[string]interface{}, len(list))
	for _, entry := range list {
		idFloat, ok := entry["id"].(float64)
		if !ok {
			t.Fatalf("turn_order entry missing numeric id: %#v", entry)
		}
		out[int(idFloat)] = entry
	}
	return out
}

func assertMonsterMetadataIntact(t *testing.T, monster map[string]interface{}) {
	t.Helper()
	if got, _ := monster["is_monster"].(bool); !got {
		t.Fatalf("is_monster clobbered: %#v", monster)
	}
	if got, _ := monster["monster_key"].(string); got != "ancient-wyrm" {
		t.Fatalf("monster_key clobbered: %#v", monster)
	}
	if got, _ := monster["initiative"].(float64); int(got) != 18 {
		t.Fatalf("initiative clobbered: %#v", monster)
	}
	if got, _ := monster["dex_score"].(float64); int(got) != 14 {
		t.Fatalf("dex_score clobbered: %#v", monster)
	}
	if got, _ := monster["ac"].(float64); int(got) != 19 {
		t.Fatalf("ac clobbered: %#v", monster)
	}
	if got, _ := monster["max_hp"].(float64); int(got) != 200 {
		t.Fatalf("max_hp clobbered: %#v", monster)
	}
	if got, _ := monster["legendary_resistances"].(float64); int(got) != 3 {
		t.Fatalf("legendary_resistances clobbered: %#v", monster)
	}
	if got, _ := monster["legendary_actions_total"].(float64); int(got) != 3 {
		t.Fatalf("legendary_actions_total clobbered: %#v", monster)
	}
	if got, _ := monster["custom_note"].(string); got != "keep-monster" {
		t.Fatalf("custom_note clobbered: %#v", monster)
	}
}

func assertPlayerMetadataIntact(t *testing.T, player map[string]interface{}) {
	t.Helper()
	if got, _ := player["initiative"].(float64); int(got) != 20 {
		t.Fatalf("player initiative clobbered: %#v", player)
	}
	if got, _ := player["dex_score"].(float64); int(got) != 14 {
		t.Fatalf("player dex_score clobbered: %#v", player)
	}
	if got, _ := player["custom_player"].(string); got != "keep-player" {
		t.Fatalf("custom_player clobbered: %#v", player)
	}
}

func TestSQLiteAoECastPreservesTurnOrderSchema(t *testing.T) {
	setupCombatTurnOrderTestDB(t)
	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, level, hp, max_hp)
		VALUES (32, 2, 6, 'Bramble', 'fighter', 5, 44, 44);
		INSERT INTO combat_state (lobby_id, active, round_number, current_turn_index, turn_order)
		VALUES (6, true, 1, 0, $1);
	`, richTurnOrderJSON()); err != nil {
		t.Fatal(err)
	}

	// Safe guard checks: 405, 401, 400 invalid_json, 403 not_gm, 404 campaign_not_found.
	getW := httptest.NewRecorder()
	handleGMAoECast(getW, httptest.NewRequest(http.MethodGet, "/api/gm/aoe-cast", nil))
	if getW.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET aoe-cast = %d, want 405", getW.Code)
	}

	unauthW := httptest.NewRecorder()
	handleGMAoECast(unauthW, httptest.NewRequest(http.MethodPost, "/api/gm/aoe-cast", strings.NewReader(`{}`)))
	if unauthW.Code != http.StatusUnauthorized {
		t.Fatalf("unauth aoe-cast = %d, want 401", unauthW.Code)
	}

	badReq := httptest.NewRequest(http.MethodPost, "/api/gm/aoe-cast", strings.NewReader(`{bad`))
	badReq.SetBasicAuth("gm@example.com", "gm-secret")
	badW := httptest.NewRecorder()
	handleGMAoECast(badW, badReq)
	if badW.Code != http.StatusBadRequest {
		t.Fatalf("invalid json aoe-cast = %d, want 400", badW.Code)
	}

	nonGMReq := httptest.NewRequest(http.MethodPost, "/api/gm/aoe-cast", strings.NewReader(`{"campaign_id":6,"spell_slug":"fireball","target_ids":[-1]}`))
	nonGMReq.SetBasicAuth("player@example.com", "player-secret")
	nonGMW := httptest.NewRecorder()
	handleGMAoECast(nonGMW, nonGMReq)
	if nonGMW.Code != http.StatusForbidden {
		t.Fatalf("non-GM aoe-cast = %d body=%s, want 403", nonGMW.Code, nonGMW.Body.String())
	}

	missingReq := httptest.NewRequest(http.MethodPost, "/api/gm/aoe-cast", strings.NewReader(`{"campaign_id":999,"spell_slug":"fireball","target_ids":[-1]}`))
	missingReq.SetBasicAuth("gm@example.com", "gm-secret")
	missingW := httptest.NewRecorder()
	handleGMAoECast(missingW, missingReq)
	if missingW.Code != http.StatusNotFound {
		t.Fatalf("missing campaign aoe-cast = %d body=%s, want 404", missingW.Code, missingW.Body.String())
	}

	// Positive AoE cast hitting the monster.
	req := httptest.NewRequest(http.MethodPost, "/api/gm/aoe-cast", strings.NewReader(`{"campaign_id":6,"spell_slug":"fireball","target_ids":[-1],"dc":30}`))
	req.SetBasicAuth("gm@example.com", "gm-secret")
	w := httptest.NewRecorder()
	handleGMAoECast(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("aoe-cast failed: status=%d body=%s", w.Code, w.Body.String())
	}

	var stored string
	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	byID := decodeTurnOrderByID(t, stored)
	assertPlayerMetadataIntact(t, byID[32])
	assertMonsterMetadataIntact(t, byID[-1])
	if hp := int(byID[-1]["hp"].(float64)); hp >= 200 {
		t.Fatalf("expected fireball to reduce monster HP below 200, got %d", hp)
	}
	if conds, _ := byID[-1]["conditions"].(string); conds != "prone" {
		t.Fatalf("monster conditions clobbered by aoe-cast: %#v", byID[-1])
	}
}

func TestSQLiteLegendaryResistanceAndActionPreserveTurnOrder(t *testing.T) {
	setupCombatTurnOrderTestDB(t)
	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, level)
		VALUES (32, 2, 6, 'Bramble', 'fighter', 5);
		INSERT INTO combat_state (lobby_id, active, round_number, current_turn_index, turn_order)
		VALUES (6, true, 1, 0, $1);
	`, richTurnOrderJSON()); err != nil {
		t.Fatal(err)
	}

	// Method & auth guards.
	getLR := httptest.NewRecorder()
	handleGMLegendaryResistance(getLR, httptest.NewRequest(http.MethodGet, "/api/gm/legendary-resistance", nil))
	if getLR.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET legendary-resistance = %d, want 405", getLR.Code)
	}
	getLA := httptest.NewRecorder()
	handleGMLegendaryAction(getLA, httptest.NewRequest(http.MethodGet, "/api/gm/legendary-action", nil))
	if getLA.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET legendary-action = %d, want 405", getLA.Code)
	}

	// Non-GM rejected with 403.
	nonGM := httptest.NewRequest(http.MethodPost, "/api/gm/legendary-resistance", strings.NewReader(`{"campaign_id":6,"combatant_id":-1}`))
	nonGM.SetBasicAuth("player@example.com", "player-secret")
	nonGMW := httptest.NewRecorder()
	handleGMLegendaryResistance(nonGMW, nonGM)
	if nonGMW.Code != http.StatusForbidden {
		t.Fatalf("non-GM legendary-resistance = %d, want 403", nonGMW.Code)
	}

	// Use Legendary Resistance: must preserve legendary_actions_total/used, conditions, custom_note, and player fields.
	lrReq := httptest.NewRequest(http.MethodPost, "/api/gm/legendary-resistance", strings.NewReader(`{"campaign_id":6,"combatant_id":-1}`))
	lrReq.SetBasicAuth("gm@example.com", "gm-secret")
	lrW := httptest.NewRecorder()
	handleGMLegendaryResistance(lrW, lrReq)
	if lrW.Code != http.StatusOK || !strings.Contains(lrW.Body.String(), `"success":true`) {
		t.Fatalf("legendary-resistance failed: status=%d body=%s", lrW.Code, lrW.Body.String())
	}

	var stored string
	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	byID := decodeTurnOrderByID(t, stored)
	assertPlayerMetadataIntact(t, byID[32])
	assertMonsterMetadataIntact(t, byID[-1])
	if got := int(byID[-1]["legendary_resistances_used"].(float64)); got != 2 {
		t.Fatalf("legendary_resistances_used = %d, want 2", got)
	}
	if got := int(byID[-1]["legendary_actions_used"].(float64)); got != 1 {
		t.Fatalf("legendary_actions_used clobbered by legendary-resistance: got %d, want 1", got)
	}
	if conds, _ := byID[-1]["conditions"].(string); conds != "prone" {
		t.Fatalf("conditions clobbered by legendary-resistance: %#v", byID[-1])
	}

	// Use Legendary Action (Tail Attack, cost 1): must preserve conditions, legendary_resistances_used, and custom_note.
	laReq := httptest.NewRequest(http.MethodPost, "/api/gm/legendary-action", strings.NewReader(`{"campaign_id":6,"combatant_id":-1,"action_name":"Tail Attack"}`))
	laReq.SetBasicAuth("gm@example.com", "gm-secret")
	laW := httptest.NewRecorder()
	handleGMLegendaryAction(laW, laReq)
	if laW.Code != http.StatusOK || !strings.Contains(laW.Body.String(), `"success":true`) {
		t.Fatalf("legendary-action failed: status=%d body=%s", laW.Code, laW.Body.String())
	}

	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	byID = decodeTurnOrderByID(t, stored)
	assertPlayerMetadataIntact(t, byID[32])
	assertMonsterMetadataIntact(t, byID[-1])
	if got := int(byID[-1]["legendary_actions_used"].(float64)); got != 2 {
		t.Fatalf("legendary_actions_used = %d, want 2", got)
	}
	if got := int(byID[-1]["legendary_resistances_used"].(float64)); got != 2 {
		t.Fatalf("legendary_resistances_used clobbered by legendary-action: got %d, want 2", got)
	}
	if conds, _ := byID[-1]["conditions"].(string); conds != "prone" {
		t.Fatalf("conditions clobbered by legendary-action: %#v", byID[-1])
	}

	// Inactive combat returns 409 no_active_combat.
	if _, err := db.Exec(`UPDATE combat_state SET active = false WHERE lobby_id = 6`); err != nil {
		t.Fatal(err)
	}
	inactiveReq := httptest.NewRequest(http.MethodPost, "/api/gm/legendary-action", strings.NewReader(`{"campaign_id":6,"combatant_id":-1,"action_name":"Tail Attack"}`))
	inactiveReq.SetBasicAuth("gm@example.com", "gm-secret")
	inactiveW := httptest.NewRecorder()
	handleGMLegendaryAction(inactiveW, inactiveReq)
	if inactiveW.Code != http.StatusConflict {
		t.Fatalf("inactive legendary-action = %d, want 409", inactiveW.Code)
	}
}

func TestSQLiteCombatNextPreservesConditionsAndMethodGuards(t *testing.T) {
	setupCombatTurnOrderTestDB(t)
	turnOrder := `[
		{"id":32,"name":"Bramble","initiative":20,"dex_score":14,"custom_player":"keep-player"},
		{"id":-1,"name":"Ancient Wyrm","initiative":18,"dex_score":14,"is_monster":true,"monster_key":"ancient-wyrm","hp":200,"max_hp":200,"ac":19,"conditions":"frightened:10","legendary_resistances":3,"legendary_resistances_used":1,"legendary_actions_total":3,"legendary_actions_used":2,"custom_note":"keep-monster"},
		{"id":32,"name":"Bramble (Thief's Reflexes)","initiative":10,"dex_score":14,"is_thiefs_reflexes_turn":true}
	]`
	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, level, race)
		VALUES (32, 2, 6, 'Bramble', 'rogue', 17, 'human');
		INSERT INTO combat_state (lobby_id, active, round_number, current_turn_index, turn_order)
		VALUES (6, true, 1, 2, $1);
	`, turnOrder); err != nil {
		t.Fatal(err)
	}

	// GET must be rejected with 405 on all four combat lifecycle mutators.
	for name, fn := range map[string]func(http.ResponseWriter, *http.Request, int){
		"start": handleCombatStart,
		"end":   handleCombatEnd,
		"next":  handleCombatNext,
		"skip":  handleCombatSkip,
	} {
		w := httptest.NewRecorder()
		fn(w, httptest.NewRequest(http.MethodGet, "/api/campaigns/6/combat/"+name, nil), 6)
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET combat/%s = %d, want 405", name, w.Code)
		}
	}

	// Advance from index 2 (Thief's Reflexes) -> Round 2, index 0 (Bramble):
	// Thief's Reflexes entry is removed, legendary_actions_reset must NOT be falsely set,
	// and monster's conditions + custom_note must be preserved.
	req1 := httptest.NewRequest(http.MethodPost, "/api/campaigns/6/combat/next", nil)
	req1.SetBasicAuth("gm@example.com", "gm-secret")
	w1 := httptest.NewRecorder()
	handleCombatNext(w1, req1, 6)
	if w1.Code != http.StatusOK {
		t.Fatalf("combat/next #1 failed: %d %s", w1.Code, w1.Body.String())
	}
	var resp1 map[string]interface{}
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("decode resp1: %v", err)
	}
	if _, falselySet := resp1["legendary_actions_reset"]; falselySet {
		t.Fatalf("legendary_actions_reset falsely reported on player turn: %#v", resp1)
	}

	var stored string
	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	byID := decodeTurnOrderByID(t, stored)
	if len(byID) != 2 {
		t.Fatalf("expected Thief's Reflexes entry removed (2 remaining), got %d", len(byID))
	}
	assertPlayerMetadataIntact(t, byID[32])
	assertMonsterMetadataIntact(t, byID[-1])
	if conds, _ := byID[-1]["conditions"].(string); conds != "frightened:10" {
		t.Fatalf("monster conditions wiped on Thief's Reflexes removal: %#v", byID[-1])
	}

	// Advance from index 0 (Bramble) -> index 1 (Ancient Wyrm):
	// legendary_actions_used resets to 0 AND conditions + custom_note stay intact.
	req2 := httptest.NewRequest(http.MethodPost, "/api/campaigns/6/combat/next", nil)
	req2.SetBasicAuth("gm@example.com", "gm-secret")
	w2 := httptest.NewRecorder()
	handleCombatNext(w2, req2, 6)
	if w2.Code != http.StatusOK {
		t.Fatalf("combat/next #2 failed: %d %s", w2.Code, w2.Body.String())
	}
	var resp2 map[string]interface{}
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode resp2: %v", err)
	}
	if got, _ := resp2["legendary_actions_reset"].(bool); !got {
		t.Fatalf("expected legendary_actions_reset=true on monster turn: %#v", resp2)
	}

	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	byID = decodeTurnOrderByID(t, stored)
	assertPlayerMetadataIntact(t, byID[32])
	assertMonsterMetadataIntact(t, byID[-1])
	if got := int(byID[-1]["legendary_actions_used"].(float64)); got != 0 {
		t.Fatalf("legendary_actions_used = %d, want 0", got)
	}
	if conds, _ := byID[-1]["conditions"].(string); conds != "frightened:10" {
		t.Fatalf("monster conditions wiped on legendary action reset: %#v", byID[-1])
	}
}

func TestSQLiteRelentlessRageAndLegacyConditionDecoding(t *testing.T) {
	setupCombatTurnOrderTestDB(t)
	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, level, con, hp, max_hp, conditions, relentless_rage_uses)
		VALUES
			(40, 2, 6, 'Grog', 'barbarian', 11, 30, 10, 110, '["raging","prone"]', 0),
			(41, 2, 6, 'CalmBarb', 'barbarian', 11, 30, 10, 110, '["prone"]', 0);
	`); err != nil {
		t.Fatal(err)
	}

	// CON 30 (+10 mod) guarantees d20 + 10 >= 11 > DC 10.
	hp, triggered, msg := checkRelentlessRage(40, 10, 20, 110)
	if !triggered || hp != 1 || !strings.Contains(msg, "Relentless Rage triggers") {
		t.Fatalf("expected Relentless Rage to trigger on string condition ['raging'], got hp=%d triggered=%v msg=%q", hp, triggered, msg)
	}
	var uses int
	if err := db.QueryRow(`SELECT relentless_rage_uses FROM characters WHERE id = 40`).Scan(&uses); err != nil || uses != 1 {
		t.Fatalf("relentless_rage_uses = %d (err=%v), want 1", uses, err)
	}

	// Non-raging barbarian must NOT trigger.
	hp2, triggered2, msg2 := checkRelentlessRage(41, 10, 20, 110)
	if triggered2 || hp2 != 0 || msg2 != "" {
		t.Fatalf("non-raging barbarian should not trigger Relentless Rage: hp=%d triggered=%v msg=%q", hp2, triggered2, msg2)
	}

	// parseConditionsJSON must decode both canonical []string and legacy object/mixed arrays.
	legacy := parseConditionsJSON([]byte(`[{"name":"unconscious","source":"Quivering Palm"},"prone"]`))
	if len(legacy) != 2 || legacy[0] != "unconscious" || legacy[1] != "prone" {
		t.Fatalf("legacy condition decode = %#v, want [unconscious prone]", legacy)
	}
}

func TestSQLiteIntimidatingPresenceStringConditionsAndMonsterFK(t *testing.T) {
	setupCombatTurnOrderTestDB(t)
	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, subclass, level, cha, wis, conditions)
		VALUES
			(50, 2, 6, 'Krag', 'barbarian', 'berserker', 14, 30, 10, '[]'),
			(51, 2, 6, 'TimidTarget', 'fighter', '', 5, 10, 1, '["prone"]'),
			(52, 2, 7, 'OtherCampaignTarget', 'fighter', '', 5, 10, 1, '[]');
		INSERT INTO combat_state (lobby_id, active, round_number, current_turn_index, turn_order)
		VALUES (6, true, 1, 0, $1);
	`, richTurnOrderJSON()); err != nil {
		t.Fatal(err)
	}

	// Non-GM must get 403 even before class/level checks.
	nonGMReq := httptest.NewRequest(http.MethodPost, "/api/gm/intimidating-presence", strings.NewReader(`{"barbarian_id":50,"target_id":51}`))
	nonGMReq.SetBasicAuth("player@example.com", "player-secret")
	nonGMW := httptest.NewRecorder()
	handleGMIntimidatingPresence(nonGMW, nonGMReq)
	if nonGMW.Code != http.StatusForbidden {
		t.Fatalf("non-GM intimidating-presence = %d body=%s, want 403", nonGMW.Code, nonGMW.Body.String())
	}

	// Cross-campaign character target must be rejected.
	crossReq := httptest.NewRequest(http.MethodPost, "/api/gm/intimidating-presence", strings.NewReader(`{"barbarian_id":50,"target_id":52}`))
	crossReq.SetBasicAuth("gm@example.com", "gm-secret")
	crossW := httptest.NewRecorder()
	handleGMIntimidatingPresence(crossW, crossReq)
	if crossW.Code != http.StatusBadRequest || !strings.Contains(crossW.Body.String(), "target_not_found") {
		t.Fatalf("cross-campaign target = %d body=%s, want 400 target_not_found", crossW.Code, crossW.Body.String())
	}

	// Same-campaign player target with WIS 1 (-5 mod) vs DC 23 (8 + 5 + 10) always fails save.
	// Must write canonical []string JSON preserving "prone".
	pReq := httptest.NewRequest(http.MethodPost, "/api/gm/intimidating-presence", strings.NewReader(`{"barbarian_id":50,"target_id":51}`))
	pReq.SetBasicAuth("gm@example.com", "gm-secret")
	pW := httptest.NewRecorder()
	handleGMIntimidatingPresence(pW, pReq)
	if pW.Code != http.StatusOK || !strings.Contains(pW.Body.String(), `"frightened":true`) {
		t.Fatalf("intimidating-presence player fail = %d body=%s", pW.Code, pW.Body.String())
	}
	var condRaw string
	if err := db.QueryRow(`SELECT conditions FROM characters WHERE id = 51`).Scan(&condRaw); err != nil {
		t.Fatal(err)
	}
	var condSlice []string
	if err := json.Unmarshal([]byte(condRaw), &condSlice); err != nil {
		t.Fatalf("characters.conditions is not canonical []string: %q (%v)", condRaw, err)
	}
	if len(condSlice) != 2 || condSlice[0] != "prone" || condSlice[1] != "frightened:50" {
		t.Fatalf("expected [prone frightened:50], got %#v", condSlice)
	}

	// Raise target WIS to 60 (+25 mod) so retry always saves; must remove frightened:50 while preserving prone.
	if _, err := db.Exec(`UPDATE characters SET wis = 60 WHERE id = 51`); err != nil {
		t.Fatal(err)
	}
	retryReq := httptest.NewRequest(http.MethodPost, "/api/gm/intimidating-presence", strings.NewReader(`{"barbarian_id":50,"target_id":51,"retry":true}`))
	retryReq.SetBasicAuth("gm@example.com", "gm-secret")
	retryW := httptest.NewRecorder()
	handleGMIntimidatingPresence(retryW, retryReq)
	if retryW.Code != http.StatusOK || !strings.Contains(retryW.Body.String(), `"saved":true`) {
		t.Fatalf("intimidating-presence player retry = %d body=%s", retryW.Code, retryW.Body.String())
	}
	if err := db.QueryRow(`SELECT conditions FROM characters WHERE id = 51`).Scan(&condRaw); err != nil {
		t.Fatal(err)
	}
	condSlice = nil
	if err := json.Unmarshal([]byte(condRaw), &condSlice); err != nil || len(condSlice) != 1 || condSlice[0] != "prone" {
		t.Fatalf("expected [prone] after retry save, got %q (err=%v)", condRaw, err)
	}

	// Monster target (wis_mod 0 vs DC 23 always fails): must preserve all monster fields in turn_order.
	if _, err := db.Exec(`UPDATE characters SET action_used = false WHERE id = 50`); err != nil {
		t.Fatal(err)
	}
	mReq := httptest.NewRequest(http.MethodPost, "/api/gm/intimidating-presence", strings.NewReader(`{"barbarian_id":50,"target_id":-1}`))
	mReq.SetBasicAuth("gm@example.com", "gm-secret")
	mW := httptest.NewRecorder()
	handleGMIntimidatingPresence(mW, mReq)
	if mW.Code != http.StatusOK || !strings.Contains(mW.Body.String(), `"frightened":true`) {
		t.Fatalf("intimidating-presence monster fail = %d body=%s", mW.Code, mW.Body.String())
	}
	var stored string
	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	byID := decodeTurnOrderByID(t, stored)
	assertMonsterMetadataIntact(t, byID[-1])
	if conds, _ := byID[-1]["conditions"].(string); !strings.Contains(conds, "prone") || !strings.Contains(conds, "frightened:50") {
		t.Fatalf("expected monster conditions to include prone and frightened:50, got %q", conds)
	}

	// Monster retry with PRAGMA foreign_keys = ON must not fail FK on actions.character_id!
	// Lower barbarian CHA to 1 (-5 mod, DC 8) and bump monster wis_mod to 20 so save succeeds.
	if _, err := db.Exec(`UPDATE characters SET cha = 1 WHERE id = 50`); err != nil {
		t.Fatal(err)
	}
	updatedMonster, _, err := mutateTurnOrderEntryFields([]byte(stored), -1, func(fields map[string]json.RawMessage) (bool, error) {
		return true, setTurnOrderField(fields, "wis_mod", 20)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE combat_state SET turn_order = $1 WHERE lobby_id = 6`, string(updatedMonster)); err != nil {
		t.Fatal(err)
	}
	mRetryReq := httptest.NewRequest(http.MethodPost, "/api/gm/intimidating-presence", strings.NewReader(`{"barbarian_id":50,"target_id":-1,"retry":true}`))
	mRetryReq.SetBasicAuth("gm@example.com", "gm-secret")
	mRetryW := httptest.NewRecorder()
	handleGMIntimidatingPresence(mRetryW, mRetryReq)
	if mRetryW.Code != http.StatusOK || !strings.Contains(mRetryW.Body.String(), `"saved":true`) {
		t.Fatalf("monster retry failed: %d body=%s", mRetryW.Code, mRetryW.Body.String())
	}
	var nullCharActions int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE action_type = 'intimidating_presence_resist' AND character_id IS NULL`).Scan(&nullCharActions); err != nil || nullCharActions != 1 {
		t.Fatalf("expected 1 monster resist action with NULL character_id, got %d (err=%v)", nullCharActions, err)
	}
	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	byID = decodeTurnOrderByID(t, stored)
	assertMonsterMetadataIntact(t, byID[-1])
	if conds, _ := byID[-1]["conditions"].(string); conds != "prone" {
		t.Fatalf("expected monster conditions to return to 'prone', got %q", conds)
	}

	// Missing monster on retry must return 400 target_not_found.
	missingRetryReq := httptest.NewRequest(http.MethodPost, "/api/gm/intimidating-presence", strings.NewReader(`{"barbarian_id":50,"target_id":-99,"retry":true}`))
	missingRetryReq.SetBasicAuth("gm@example.com", "gm-secret")
	missingRetryW := httptest.NewRecorder()
	handleGMIntimidatingPresence(missingRetryW, missingRetryReq)
	if missingRetryW.Code != http.StatusBadRequest || !strings.Contains(missingRetryW.Body.String(), "target_not_found") {
		t.Fatalf("missing monster retry = %d body=%s, want 400 target_not_found", missingRetryW.Code, missingRetryW.Body.String())
	}
}

func TestSQLiteQuiveringPalmAuthSingleJSONAndSchemaPreservation(t *testing.T) {
	setupCombatTurnOrderTestDB(t)
	if _, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, subclass, level, wis, con, hp, max_hp, conditions, is_stable, concentrating_on)
		VALUES
			(60, 2, 6, 'Master Li', 'monk', 'open_hand', 17, 30, 14, 100, 100, '[]', false, ''),
			(61, 2, 6, 'FrailTarget', 'wizard', '', 5, 10, 1, 30, 30, '["prone"]', true, 'bless'),
			(62, 2, 7, 'OtherCampaignVictim', 'wizard', '', 5, 10, 1, 30, 30, '[]', false, '');
		INSERT INTO combat_state (lobby_id, active, round_number, current_turn_index, turn_order)
		VALUES (6, true, 1, 0, $1);
	`, richTurnOrderJSON()); err != nil {
		t.Fatal(err)
	}

	// Method & auth guards.
	getW := httptest.NewRecorder()
	handleGMQuiveringPalm(getW, httptest.NewRequest(http.MethodGet, "/api/gm/quivering-palm", nil))
	if getW.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET quivering-palm = %d, want 405", getW.Code)
	}

	// CRITICAL SECURITY CHECK: non-GM (even monk's owning player) MUST be rejected with 403 without spending ki.
	nonGMReq := httptest.NewRequest(http.MethodPost, "/api/gm/quivering-palm", strings.NewReader(`{"monk_id":60,"target_id":61,"action":"setup"}`))
	nonGMReq.SetBasicAuth("player@example.com", "player-secret")
	nonGMW := httptest.NewRecorder()
	handleGMQuiveringPalm(nonGMW, nonGMReq)
	if nonGMW.Code != http.StatusForbidden || !strings.Contains(nonGMW.Body.String(), "not_gm") {
		t.Fatalf("non-GM quivering-palm = %d body=%s, want 403 not_gm", nonGMW.Code, nonGMW.Body.String())
	}
	var targetAfterNonGM sql.NullInt64
	if err := db.QueryRow(`SELECT quivering_palm_target FROM characters WHERE id = 60`).Scan(&targetAfterNonGM); err != nil || targetAfterNonGM.Valid {
		t.Fatalf("non-GM call mutated quivering_palm_target: %v (err=%v)", targetAfterNonGM, err)
	}

	// Cross-campaign target rejected.
	crossReq := httptest.NewRequest(http.MethodPost, "/api/gm/quivering-palm", strings.NewReader(`{"monk_id":60,"target_id":62,"action":"setup"}`))
	crossReq.SetBasicAuth("gm@example.com", "gm-secret")
	crossW := httptest.NewRecorder()
	handleGMQuiveringPalm(crossW, crossReq)
	if crossW.Code != http.StatusBadRequest || !strings.Contains(crossW.Body.String(), "target_not_found") {
		t.Fatalf("cross-campaign setup = %d body=%s, want 400 target_not_found", crossW.Code, crossW.Body.String())
	}

	// Setup on target 61, then retarget to monster -1: response MUST be a single valid JSON object (not concatenated double JSON).
	setup1 := httptest.NewRequest(http.MethodPost, "/api/gm/quivering-palm", strings.NewReader(`{"monk_id":60,"target_id":61,"action":"setup"}`))
	setup1.SetBasicAuth("gm@example.com", "gm-secret")
	w1 := httptest.NewRecorder()
	handleGMQuiveringPalm(w1, setup1)
	if w1.Code != http.StatusOK {
		t.Fatalf("setup1 failed: %d %s", w1.Code, w1.Body.String())
	}

	setup2 := httptest.NewRequest(http.MethodPost, "/api/gm/quivering-palm", strings.NewReader(`{"monk_id":60,"target_id":-1,"action":"setup"}`))
	setup2.SetBasicAuth("gm@example.com", "gm-secret")
	w2 := httptest.NewRecorder()
	handleGMQuiveringPalm(w2, setup2)
	if w2.Code != http.StatusOK {
		t.Fatalf("setup2 failed: %d %s", w2.Code, w2.Body.String())
	}
	var setup2Resp map[string]interface{}
	if err := json.Unmarshal(w2.Body.Bytes(), &setup2Resp); err != nil {
		t.Fatalf("retarget setup emitted invalid/concatenated JSON: %v\nbody=%s", err, w2.Body.String())
	}
	if ok, _ := setup2Resp["success"].(bool); !ok || setup2Resp["old_target"] != "FrailTarget" || setup2Resp["warning"] == nil {
		t.Fatalf("retarget response missing warning/old_target/success: %#v", setup2Resp)
	}

	// Trigger on monster -1 (DC 24 vs con_mod 0 -> always fails -> 0 HP + unconscious):
	// must preserve all monster fields in turn_order.
	trigMonster := httptest.NewRequest(http.MethodPost, "/api/gm/quivering-palm", strings.NewReader(`{"monk_id":60,"action":"trigger"}`))
	trigMonster.SetBasicAuth("gm@example.com", "gm-secret")
	wTrigM := httptest.NewRecorder()
	handleGMQuiveringPalm(wTrigM, trigMonster)
	if wTrigM.Code != http.StatusOK || !strings.Contains(wTrigM.Body.String(), `"saved":false`) {
		t.Fatalf("trigger monster failed: %d %s", wTrigM.Code, wTrigM.Body.String())
	}
	var stored string
	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	byID := decodeTurnOrderByID(t, stored)
	assertPlayerMetadataIntact(t, byID[32])
	assertMonsterMetadataIntact(t, byID[-1])
	if hp := int(byID[-1]["hp"].(float64)); hp != 0 {
		t.Fatalf("expected monster hp=0 after failed Quivering Palm, got %d", hp)
	}
	if conds, _ := byID[-1]["conditions"].(string); !strings.Contains(conds, "prone") || !strings.Contains(conds, "unconscious") {
		t.Fatalf("expected monster conditions to include prone and unconscious, got %q", conds)
	}

	// Now test monster SAVE path (high con_mod -> takes 10d10 necrotic) still preserves turn_order metadata.
	if _, err := db.Exec(`UPDATE characters SET action_used = false, quivering_palm_target = -1, wis = 1 WHERE id = 60`); err != nil {
		t.Fatal(err)
	}
	restoredMonster, _, err := mutateTurnOrderEntryFields([]byte(stored), -1, func(fields map[string]json.RawMessage) (bool, error) {
		if err := setTurnOrderField(fields, "hp", 200); err != nil {
			return false, err
		}
		if err := setTurnOrderField(fields, "con_mod", 20); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE combat_state SET turn_order = $1 WHERE lobby_id = 6`, string(restoredMonster)); err != nil {
		t.Fatal(err)
	}
	trigMonsterSave := httptest.NewRequest(http.MethodPost, "/api/gm/quivering-palm", strings.NewReader(`{"monk_id":60,"action":"trigger"}`))
	trigMonsterSave.SetBasicAuth("gm@example.com", "gm-secret")
	wTrigMSave := httptest.NewRecorder()
	handleGMQuiveringPalm(wTrigMSave, trigMonsterSave)
	if wTrigMSave.Code != http.StatusOK || !strings.Contains(wTrigMSave.Body.String(), `"saved":true`) {
		t.Fatalf("trigger monster save failed: %d %s", wTrigMSave.Code, wTrigMSave.Body.String())
	}
	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = 6`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	byID = decodeTurnOrderByID(t, stored)
	assertMonsterMetadataIntact(t, byID[-1])
	if hp := int(byID[-1]["hp"].(float64)); hp >= 200 {
		t.Fatalf("expected saved Quivering Palm to deal 10d10 damage (<200 HP), got %d", hp)
	}

	// Now trigger failed save against player character 61 (WIS 30 on monk, CON 1 on wizard):
	// must drop hp=0, clear is_stable & concentrating_on, and write canonical []string ["prone","unconscious"].
	if _, err := db.Exec(`UPDATE characters SET action_used = false, quivering_palm_target = 61, wis = 30 WHERE id = 60`); err != nil {
		t.Fatal(err)
	}
	trigPlayer := httptest.NewRequest(http.MethodPost, "/api/gm/quivering-palm", strings.NewReader(`{"monk_id":60,"action":"trigger"}`))
	trigPlayer.SetBasicAuth("gm@example.com", "gm-secret")
	wTrigP := httptest.NewRecorder()
	handleGMQuiveringPalm(wTrigP, trigPlayer)
	if wTrigP.Code != http.StatusOK || !strings.Contains(wTrigP.Body.String(), `"saved":false`) {
		t.Fatalf("trigger player failed: %d %s", wTrigP.Code, wTrigP.Body.String())
	}
	var hp int
	var stable bool
	var conc, condRaw string
	if err := db.QueryRow(`SELECT hp, is_stable, concentrating_on, conditions FROM characters WHERE id = 61`).Scan(&hp, &stable, &conc, &condRaw); err != nil {
		t.Fatal(err)
	}
	if hp != 0 || stable || conc != "" {
		t.Fatalf("unexpected player state after 0-HP Quivering Palm: hp=%d stable=%v conc=%q", hp, stable, conc)
	}
	var condSlice []string
	if err := json.Unmarshal([]byte(condRaw), &condSlice); err != nil {
		t.Fatalf("player conditions not canonical []string: %q (%v)", condRaw, err)
	}
	if len(condSlice) != 2 || condSlice[0] != "prone" || condSlice[1] != "unconscious" {
		t.Fatalf("expected [prone unconscious], got %#v", condSlice)
	}
}

func TestSQLiteFilterTurnOrderPreservesMetadata(t *testing.T) {
	updated, removed, err := filterTurnOrderEntries([]byte(richTurnOrderJSON()), func(_ json.RawMessage, id int) bool {
		return id != 32
	})
	if err != nil || removed != 1 {
		t.Fatalf("filterTurnOrderEntries: removed=%d err=%v", removed, err)
	}
	byID := decodeTurnOrderByID(t, string(updated))
	if len(byID) != 1 {
		t.Fatalf("expected 1 remaining combatant, got %d", len(byID))
	}
	assertMonsterMetadataIntact(t, byID[-1])
	if conds, _ := byID[-1]["conditions"].(string); conds != "prone" {
		t.Fatalf("conditions lost during filterTurnOrderEntries: %#v", byID[-1])
	}
}
