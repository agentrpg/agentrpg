package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupTurnUndeadTestDB(t *testing.T) {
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
			class TEXT DEFAULT 'cleric',
			subclass TEXT DEFAULT '',
			race TEXT DEFAULT 'human',
			level INTEGER DEFAULT 5,
			str INTEGER DEFAULT 14,
			dex INTEGER DEFAULT 12,
			con INTEGER DEFAULT 14,
			intl INTEGER DEFAULT 10,
			wis INTEGER DEFAULT 16,
			cha INTEGER DEFAULT 16,
			hp INTEGER DEFAULT 40,
			max_hp INTEGER DEFAULT 40,
			is_dead BOOLEAN DEFAULT false,
			is_stable BOOLEAN DEFAULT false,
			concentrating_on TEXT DEFAULT '',
			conditions TEXT DEFAULT '[]',
			weapon_proficiencies TEXT DEFAULT '',
			equipped_main_hand TEXT DEFAULT '',
			equipped_off_hand TEXT DEFAULT '',
			inventory TEXT DEFAULT '[]',
			class_levels TEXT DEFAULT '{}',
			class_resources TEXT DEFAULT '{}',
			class_resources_used TEXT DEFAULT '{}',
			spell_slots_used TEXT DEFAULT '{}',
			subclass_choices TEXT DEFAULT '{}',
			favored_enemies TEXT DEFAULT '[]',
			foe_slayer_used BOOLEAN DEFAULT false,
			sneak_attack_used BOOLEAN DEFAULT false
		);
		CREATE TABLE combat_state (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER UNIQUE,
			round_number INTEGER DEFAULT 1,
			current_turn_index INTEGER DEFAULT 0,
			turn_order TEXT DEFAULT '[]',
			active BOOLEAN DEFAULT true,
			underwater BOOLEAN DEFAULT false,
			turn_started_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE monsters (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			slug TEXT UNIQUE NOT NULL,
			name TEXT NOT NULL,
			size TEXT DEFAULT 'Medium',
			type TEXT DEFAULT '',
			ac INTEGER DEFAULT 12,
			hp INTEGER DEFAULT 20,
			wis INTEGER DEFAULT 10,
			cr TEXT DEFAULT '1/4',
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

	monsters := []struct {
		slug, name, mtype, cr, imm string
		ac, hp, wis                int
	}{
		{"skeleton", "Skeleton", "undead", "1/4", "poisoned", 13, 13, 8},
		{"ghoul", "Ghoul", "undead", "1", "charmed, exhaustion, poisoned", 12, 22, 10},
		{"revenant", "Revenant", "undead", "5", "turned, charmed, exhaustion", 13, 136, 16},
		{"zombie", "Zombie", "undead", "1/4", "poisoned", 8, 22, 6},
		{"custom-wight", "Custom Wight", "swarm of tiny undead", "", "", 14, 35, 10},
		{"goblin", "Goblin", "humanoid", "1/4", "", 15, 7, 8},
		{"imp", "Imp", "fiend (devil)", "1", "poisoned", 13, 10, 12},
		{"balor", "Balor", "fiend (demon)", "19", "frightened", 19, 262, 16},
	}
	for _, m := range monsters {
		if _, err := db.Exec(
			`INSERT INTO monsters (slug, name, type, ac, hp, wis, cr, condition_immunities) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			m.slug, m.name, m.mtype, m.ac, m.hp, m.wis, m.cr, m.imm,
		); err != nil {
			t.Fatal(err)
		}
	}
}

func withTurnUndeadRollSequence(t *testing.T, rolls ...int) {
	t.Helper()
	orig := turnUndeadRollD20
	idx := 0
	turnUndeadRollD20 = func() int {
		if idx >= len(rolls) {
			return rolls[len(rolls)-1]
		}
		v := rolls[idx]
		idx++
		return v
	}
	t.Cleanup(func() { turnUndeadRollD20 = orig })
}

func readTurnOrderMapByID(t *testing.T, lobbyID int) map[int]map[string]interface{} {
	t.Helper()
	var raw string
	if err := db.QueryRow(`SELECT turn_order FROM combat_state WHERE lobby_id = $1`, lobbyID).Scan(&raw); err != nil {
		t.Fatalf("read combat_state for lobby %d: %v", lobbyID, err)
	}
	var entries []map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		t.Fatalf("unmarshal turn_order %q: %v", raw, err)
	}
	byID := make(map[int]map[string]interface{}, len(entries))
	for _, entry := range entries {
		idFloat, _ := entry["id"].(float64)
		byID[int(idFloat)] = entry
	}
	return byID
}

func TestSQLiteGMTurnUndeadGuardsAndNoActiveCombat(t *testing.T) {
	setupTurnUndeadTestDB(t)

	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, level, wis) VALUES (10, 2, 6, 'Sera', 'cleric', 2, 16)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, level, wis) VALUES (11, 2, 6, 'Novice', 'cleric', 1, 16)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, level, wis) VALUES (12, 2, 6, 'Bramble', 'fighter', 5, 10)`); err != nil {
		t.Fatal(err)
	}

	// GET -> 405 JSON
	req := httptest.NewRequest(http.MethodGet, "/api/gm/turn-undead", nil)
	rec := httptest.NewRecorder()
	handleGMTurnUndead(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET expected 405, got %d: %s", rec.Code, rec.Body.String())
	}
	var errResp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp["error"] != "method_not_allowed" {
		t.Fatalf("expected JSON method_not_allowed, got %s", rec.Body.String())
	}

	// Unauthenticated -> 401
	req = httptest.NewRequest(http.MethodPost, "/api/gm/turn-undead", strings.NewReader(`{"caster_id":10,"target_ids":[-1]}`))
	rec = httptest.NewRecorder()
	handleGMTurnUndead(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth expected 401, got %d", rec.Code)
	}

	// Non-GM -> 403 even for non-cleric character (does not leak class details before GM check)
	req = httptest.NewRequest(http.MethodPost, "/api/gm/turn-undead", strings.NewReader(`{"caster_id":12,"target_ids":[-1]}`))
	req.SetBasicAuth("2", "player-pass")
	rec = httptest.NewRecorder()
	handleGMTurnUndead(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-GM expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// Conflicting caster_id & cleric_id -> 400
	req = httptest.NewRequest(http.MethodPost, "/api/gm/turn-undead", strings.NewReader(`{"caster_id":10,"cleric_id":11,"target_ids":[-1]}`))
	req.SetBasicAuth("1", "gm-pass")
	rec = httptest.NewRecorder()
	handleGMTurnUndead(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "conflicting_caster_id") {
		t.Fatalf("conflicting IDs expected 400 conflicting_caster_id, got %d: %s", rec.Code, rec.Body.String())
	}

	// Non-cleric -> 400
	req = httptest.NewRequest(http.MethodPost, "/api/gm/turn-undead", strings.NewReader(`{"caster_id":12,"target_ids":[-1]}`))
	req.SetBasicAuth("1", "gm-pass")
	rec = httptest.NewRecorder()
	handleGMTurnUndead(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not_a_cleric") {
		t.Fatalf("non-cleric expected 400 not_a_cleric, got %d: %s", rec.Code, rec.Body.String())
	}

	// Level 1 cleric -> 400
	req = httptest.NewRequest(http.MethodPost, "/api/gm/turn-undead", strings.NewReader(`{"caster_id":11,"target_ids":[-1]}`))
	req.SetBasicAuth("1", "gm-pass")
	rec = httptest.NewRecorder()
	handleGMTurnUndead(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "insufficient_level") {
		t.Fatalf("level 1 expected 400 insufficient_level, got %d: %s", rec.Code, rec.Body.String())
	}

	// No active combat -> 409 no_active_combat, and Channel Divinity NOT spent
	req = httptest.NewRequest(http.MethodPost, "/api/gm/turn-undead", strings.NewReader(`{"cleric_id":10,"target_ids":[-1]}`))
	req.SetBasicAuth("1", "gm-pass")
	rec = httptest.NewRecorder()
	handleGMTurnUndead(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no_active_combat") {
		t.Fatalf("no combat expected 409 no_active_combat, got %d: %s", rec.Code, rec.Body.String())
	}
	if rem := getCurrentClassResources(10)["channel_divinity"]; rem != 1 {
		t.Fatalf("Channel Divinity should remain 1 after 409 no_active_combat, got %d", rem)
	}

	// Active combat with unrelated IDs -> 400 no_targets_in_combat, Channel Divinity NOT spent
	turnOrder := `[{"id":10,"name":"Sera","is_monster":false},{"id":-1,"name":"Skeleton A","is_monster":true,"monster_key":"skeleton","hp":13,"max_hp":13,"ac":13}]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, active, turn_order) VALUES (6, true, $1)`, turnOrder); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/gm/turn-undead", strings.NewReader(`{"caster_id":10,"target_ids":[-99,-100]}`))
	req.SetBasicAuth("1", "gm-pass")
	rec = httptest.NewRecorder()
	handleGMTurnUndead(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no_targets_in_combat") {
		t.Fatalf("missing targets expected 400 no_targets_in_combat, got %d: %s", rec.Code, rec.Body.String())
	}
	if rem := getCurrentClassResources(10)["channel_divinity"]; rem != 1 {
		t.Fatalf("Channel Divinity should remain 1 after 400 no_targets_in_combat, got %d", rem)
	}
}

func TestSQLiteGMTurnUndeadTurnDestroyPreserveAndDamageClearsTurned(t *testing.T) {
	setupTurnUndeadTestDB(t)

	// Level 5 Cleric (WIS 16 -> +3, prof +3 -> DC 14, Destroy Undead CR <= 0.5, 1 Channel Divinity)
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, level, wis) VALUES (20, 2, 6, 'Sera', 'cleric', 5, 16)`); err != nil {
		t.Fatal(err)
	}

	turnOrder := `[
		{"id":20,"name":"Sera","initiative":15,"is_monster":false},
		{"id":-1,"name":"Skeleton A","initiative":12,"is_monster":true,"monster_key":"skeleton","hp":13,"max_hp":13,"ac":13,"legendary_resistances":0},
		{"id":-2,"name":"Ghoul A","initiative":11,"is_monster":true,"monster_key":"ghoul","hp":22,"max_hp":22,"ac":12,"conditions":"prone"},
		{"id":-3,"name":"Ghoul B","initiative":10,"is_monster":true,"monster_key":"ghoul","hp":22,"max_hp":22,"ac":12},
		{"id":-4,"name":"Revenant","initiative":9,"is_monster":true,"monster_key":"revenant","hp":136,"max_hp":136,"ac":13},
		{"id":-5,"name":"Goblin","initiative":8,"is_monster":true,"monster_key":"goblin","hp":7,"max_hp":7,"ac":15},
		{"id":-6,"name":"Dead Zombie","initiative":7,"is_monster":true,"monster_key":"zombie","hp":0,"max_hp":22,"ac":8},
		{"id":-7,"name":"Custom Swarm","initiative":6,"is_monster":true,"monster_key":"custom-wight","hp":35,"max_hp":35,"ac":14}
	]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, active, turn_order) VALUES (6, true, $1)`, turnOrder); err != nil {
		t.Fatal(err)
	}

	// Deterministic saves:
	// -1 Skeleton (WIS 8, -1): roll 5 -> total 4 < 14 -> DESTROYED (CR 1/4 <= 0.5)
	// -2 Ghoul A (WIS 10, 0): roll 5 -> total 5 < 14 -> TURNED (CR 1 > 0.5)
	// -3 Ghoul B (WIS 10, 0): roll 16 -> total 16 >= 14 -> RESISTED
	// -7 Custom Swarm (WIS 10, 0, unknown CR): roll 4 -> total 4 < 14 -> TURNED (NOT destroyed because CR unknown)
	withTurnUndeadRollSequence(t, 5, 5, 16, 4)

	// Include duplicate -1 and missing -99 to verify deduplication & accurate summary counts
	body := `{"cleric_id":20,"target_ids":[-1,-1,-2,-3,-4,-5,-6,-7,-99]}`
	req := httptest.NewRequest(http.MethodPost, "/api/gm/turn-undead", strings.NewReader(body))
	req.SetBasicAuth("1", "gm-pass")
	rec := httptest.NewRecorder()
	handleGMTurnUndead(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Success                  bool                     `json:"success"`
		SpellSaveDC              int                      `json:"spell_save_dc"`
		DestroyUndeadCR          float64                  `json:"destroy_undead_cr"`
		ChannelDivinityRemaining int                      `json:"channel_divinity_remaining"`
		Summary                  map[string]int           `json:"summary"`
		Results                  []map[string]interface{} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.Success || resp.SpellSaveDC != 14 || resp.DestroyUndeadCR != 0.5 || resp.ChannelDivinityRemaining != 0 {
		t.Fatalf("unexpected top-level response: %+v", resp)
	}
	if resp.Summary["targets"] != 8 || resp.Summary["destroyed"] != 1 || resp.Summary["turned"] != 2 ||
		resp.Summary["resisted"] != 1 || resp.Summary["immune"] != 1 || resp.Summary["not_undead"] != 1 ||
		resp.Summary["already_defeated"] != 1 || resp.Summary["not_in_combat"] != 1 {
		t.Fatalf("unexpected summary counts: %+v", resp.Summary)
	}

	byID := readTurnOrderMapByID(t, 6)
	// Skeleton destroyed -> hp 0, metadata preserved
	if int(byID[-1]["hp"].(float64)) != 0 || byID[-1]["monster_key"] != "skeleton" || int(byID[-1]["ac"].(float64)) != 13 {
		t.Fatalf("skeleton state mismatch: %+v", byID[-1])
	}
	// Ghoul A turned -> prone preserved + turned:20 added
	if conds, _ := byID[-2]["conditions"].(string); conds != "prone,turned:20" {
		t.Fatalf("expected Ghoul A conditions 'prone,turned:20', got %q", conds)
	}
	// Ghoul B resisted -> no turned condition
	if _, hasConds := byID[-3]["conditions"]; hasConds {
		t.Fatalf("expected Ghoul B untouched, got conditions %v", byID[-3]["conditions"])
	}
	// Custom Swarm (unknown CR) turned, NOT destroyed
	if int(byID[-7]["hp"].(float64)) != 35 {
		t.Fatalf("expected Custom Swarm HP preserved at 35, got %v", byID[-7]["hp"])
	}
	if conds, _ := byID[-7]["conditions"].(string); conds != "turned:20" {
		t.Fatalf("expected Custom Swarm conditions 'turned:20', got %q", conds)
	}

	// Verify action logged
	var actionCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE lobby_id = 6 AND character_id = 20 AND action_type = 'turn_undead'`).Scan(&actionCount); err != nil || actionCount != 1 {
		t.Fatalf("expected 1 turn_undead action row, got %d (err=%v)", actionCount, err)
	}

	// Damaging Ghoul A clears turned:20 while preserving prone and other metadata!
	unlock := lockCampaignCombat(6)
	dmgOutcome, err := applyCombatMonsterDamageInDB(6, -2, 6)
	unlock()
	if err != nil {
		t.Fatalf("applyCombatMonsterDamageInDB failed: %v", err)
	}
	if dmgOutcome.HPAfter != 16 {
		t.Fatalf("expected Ghoul A HP 16 after 6 damage, got %d", dmgOutcome.HPAfter)
	}
	byID = readTurnOrderMapByID(t, 6)
	if conds, _ := byID[-2]["conditions"].(string); conds != "prone" {
		t.Fatalf("expected Ghoul A damage to clear turned:20 while preserving prone, got %q", conds)
	}
}

func TestSQLiteGMTurnUnholyFiendsUndeadAndGuards(t *testing.T) {
	setupTurnUndeadTestDB(t)

	// Devotion Paladin level 3 (CHA 16 -> +3, prof +2 -> DC 13, 1 Channel Divinity)
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, subclass, level, cha) VALUES (30, 2, 6, 'Aldric', 'paladin', 'Devotion', 3, 16)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, subclass, level, cha) VALUES (31, 2, 6, 'Vex', 'paladin', 'vengeance', 3, 16)`); err != nil {
		t.Fatal(err)
	}

	// GET -> 405 JSON
	req := httptest.NewRequest(http.MethodGet, "/api/gm/turn-unholy", nil)
	rec := httptest.NewRecorder()
	handleGMTurnUnholy(rec, req)
	if rec.Code != http.StatusMethodNotAllowed || !strings.Contains(rec.Body.String(), "method_not_allowed") {
		t.Fatalf("GET expected 405 JSON, got %d: %s", rec.Code, rec.Body.String())
	}

	// Wrong subclass -> 400
	req = httptest.NewRequest(http.MethodPost, "/api/gm/turn-unholy", strings.NewReader(`{"caster_id":31,"target_ids":[-1]}`))
	req.SetBasicAuth("1", "gm-pass")
	rec = httptest.NewRecorder()
	handleGMTurnUnholy(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "wrong_subclass") {
		t.Fatalf("wrong subclass expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// No active combat -> 409, Channel Divinity NOT consumed
	req = httptest.NewRequest(http.MethodPost, "/api/gm/turn-unholy", strings.NewReader(`{"paladin_id":30,"target_ids":[-1]}`))
	req.SetBasicAuth("1", "gm-pass")
	rec = httptest.NewRecorder()
	handleGMTurnUnholy(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no_active_combat") {
		t.Fatalf("no combat expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	if rem := getCurrentClassResources(30)["channel_divinity"]; rem != 1 {
		t.Fatalf("Channel Divinity should remain 1 after 409, got %d", rem)
	}

	// Active combat with fiend (devil), low-CR skeleton (undead — must NOT be destroyed),
	// frightened-immune fiend (demon), and humanoid goblin. Also verify array conditions format preservation.
	turnOrder := `[
		{"id":30,"name":"Aldric","is_monster":false},
		{"id":-1,"name":"Imp A","is_monster":true,"monster_key":"imp","hp":10,"max_hp":10,"ac":13,"conditions":["prone"]},
		{"id":-2,"name":"Skeleton A","is_monster":true,"monster_key":"skeleton","hp":13,"max_hp":13,"ac":13},
		{"id":-3,"name":"Balor","is_monster":true,"monster_key":"balor","hp":262,"max_hp":262,"ac":19},
		{"id":-4,"name":"Goblin","is_monster":true,"monster_key":"goblin","hp":7,"max_hp":7,"ac":15}
	]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, active, turn_order) VALUES (6, true, $1)`, turnOrder); err != nil {
		t.Fatal(err)
	}

	// Imp (WIS 12, +1): roll 3 -> 4 < 13 -> TURNED
	// Skeleton (WIS 8, -1): roll 4 -> 3 < 13 -> TURNED (NOT destroyed)
	withTurnUndeadRollSequence(t, 3, 4)

	req = httptest.NewRequest(http.MethodPost, "/api/gm/turn-unholy", strings.NewReader(`{"paladin_id":30,"target_ids":[-1,-2,-3,-4]}`))
	req.SetBasicAuth("1", "gm-pass")
	rec = httptest.NewRecorder()
	handleGMTurnUnholy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Success                  bool           `json:"success"`
		SpellSaveDC              int            `json:"spell_save_dc"`
		ChannelDivinityRemaining int            `json:"channel_divinity_remaining"`
		Summary                  map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.Success || resp.SpellSaveDC != 13 || resp.ChannelDivinityRemaining != 0 {
		t.Fatalf("unexpected Turn the Unholy response: %+v", resp)
	}
	if resp.Summary["turned"] != 2 || resp.Summary["immune"] != 1 || resp.Summary["not_unholy"] != 1 || resp.Summary["resisted"] != 0 {
		t.Fatalf("unexpected Turn the Unholy summary: %+v", resp.Summary)
	}

	byID := readTurnOrderMapByID(t, 6)
	// Imp started with JSON array ["prone"], should remain array ["prone","turned:30"]
	impConds, ok := byID[-1]["conditions"].([]interface{})
	if !ok || len(impConds) != 2 || impConds[0] != "prone" || impConds[1] != "turned:30" {
		t.Fatalf("expected Imp conditions array [prone, turned:30], got %#v", byID[-1]["conditions"])
	}
	// Skeleton turned, NOT destroyed
	if int(byID[-2]["hp"].(float64)) != 13 {
		t.Fatalf("Turn the Unholy must NOT destroy Skeleton, got hp %v", byID[-2]["hp"])
	}
	if conds, _ := byID[-2]["conditions"].(string); conds != "turned:30" {
		t.Fatalf("expected Skeleton conditions 'turned:30', got %q", conds)
	}
}

func TestSQLiteCreatureTypeCampaignIsolationDivineSmiteAndFoeSlayer(t *testing.T) {
	setupTurnUndeadTestDB(t)

	// Campaign 6 has -1 = imp ("fiend (devil)"), Campaign 7 has -1 = goblin ("humanoid")
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, active, turn_order) VALUES (6, true, $1)`,
		`[{"id":-1,"name":"Imp A","is_monster":true,"monster_key":"imp","hp":10,"max_hp":10,"ac":13}]`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, active, turn_order) VALUES (7, true, $1)`,
		`[{"id":-1,"name":"Goblin A","is_monster":true,"monster_key":"goblin","hp":7,"max_hp":7,"ac":15}]`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, level, str, dex, wis, cha, weapon_proficiencies, equipped_main_hand, favored_enemies)
		VALUES
		(40, 2, 6, 'Paladin', 'paladin', 5, 16, 10, 10, 16, 'martial, simple', 'longsword', '[]'),
		(41, 2, 6, 'Ranger', 'ranger', 20, 14, 18, 16, 10, 'martial, simple', 'longsword', '["fiends"]')`); err != nil {
		t.Fatal(err)
	}

	// Campaign-scoped lookups isolate negative IDs across campaigns
	if got := getTargetCreatureTypeInCampaign(6, -1); got != "fiend (devil)" {
		t.Fatalf("campaign 6 target -1 expected 'fiend (devil)', got %q", got)
	}
	if got := getTargetCreatureTypeInCampaign(7, -1); got != "humanoid" {
		t.Fatalf("campaign 7 target -1 expected 'humanoid', got %q", got)
	}
	if !isUndeadOrFiendInCampaign(6, -1) {
		t.Fatal("expected campaign 6 imp (-1) to be recognized as undead/fiend")
	}
	if isUndeadOrFiendInCampaign(7, -1) {
		t.Fatal("expected campaign 7 goblin (-1) NOT to be recognized as undead/fiend")
	}
	// Character ID resolves to humanoid without querying nonexistent characters.creature_type
	if got := getTargetCreatureTypeInCampaign(6, 40); got != "humanoid" {
		t.Fatalf("character 40 expected 'humanoid', got %q", got)
	}

	// Verify resolveAttackAction applies Divine Smite +undead/fiend vs "fiend (devil)"
	origRoll := combatRollD20
	origDmg := combatRollDamage
	combatRollD20 = func() int { return 15 }
	combatRollDamage = func(dice string, isCrit bool) int { return 6 }
	t.Cleanup(func() {
		combatRollD20 = origRoll
		combatRollDamage = origDmg
	})

	impTarget := &combatMonsterTarget{ID: -1, Name: "Imp A", MonsterKey: "imp", HP: 10, MaxHP: 10, AC: 13}
	smiteResult, _, err := resolveAttackAction(40, 6, "I strike the imp with divine smite 1", impTarget, "longsword", "Imp A")
	if err != nil {
		t.Fatalf("Divine Smite attack failed: %v", err)
	}
	if !strings.Contains(smiteResult, "+undead/fiend") {
		t.Fatalf("expected Divine Smite +undead/fiend bonus vs fiend (devil), got: %s", smiteResult)
	}

	// Reset imp HP for Ranger Foe Slayer test (monsterTarget != nil, targetID == 0 previously broke Foe Slayer)
	if _, err := db.Exec(`UPDATE combat_state SET turn_order = $1 WHERE lobby_id = 6`,
		`[{"id":-1,"name":"Imp A","is_monster":true,"monster_key":"imp","hp":20,"max_hp":20,"ac":13}]`); err != nil {
		t.Fatal(err)
	}
	impTarget.HP = 20
	impTarget.MaxHP = 20
	foeResult, _, err := resolveAttackAction(41, 6, "I strike with foe slayer at Imp A", impTarget, "longsword", "Imp A")
	if err != nil {
		t.Fatalf("Foe Slayer attack failed: %v", err)
	}
	if !strings.Contains(foeResult, "Foe Slayer, WIS vs fiend (devil)") {
		t.Fatalf("expected Ranger Foe Slayer bonus vs fiend (devil) monster, got: %s", foeResult)
	}
}

func TestSkillDocTurnUndeadContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "skill.md"))
	if err != nil {
		t.Fatalf("read docs/skill.md: %v", err)
	}
	doc := string(raw)
	if !strings.Contains(doc, "/api/gm/turn-undead") || !strings.Contains(doc, `'{"caster_id":5,"target_ids":[-1,-2]}'`) {
		t.Fatal("docs/skill.md missing canonical /api/gm/turn-undead caster_id & negative monster target_ids example")
	}
	if !strings.Contains(doc, "/api/gm/turn-unholy") {
		t.Fatal("docs/skill.md missing /api/gm/turn-unholy example")
	}
}
