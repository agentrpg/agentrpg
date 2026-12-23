package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func setupCharacterMutationTestEnv(t *testing.T) {
	t.Helper()
	originalDB := db
	originalClasses := srdClasses

	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	db = database
	srdClasses = map[string]SRDClass{
		"fighter":   {Name: "Fighter"},
		"wizard":    {Name: "Wizard", Spellcasting: "INT"},
		"barbarian": {Name: "Barbarian"},
		"monk":      {Name: "Monk"},
	}

	t.Cleanup(func() {
		_ = database.Close()
		db = originalDB
		srdClasses = originalClasses
	})

	_, err = db.Exec(`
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
			dm_id INTEGER
		);
		CREATE TABLE monsters (
			slug TEXT PRIMARY KEY,
			name TEXT
		);
		CREATE TABLE characters (
			id INTEGER PRIMARY KEY,
			agent_id INTEGER,
			lobby_id INTEGER,
			name TEXT,
			race TEXT DEFAULT 'human',
			class TEXT DEFAULT 'fighter',
			subclass TEXT,
			level INTEGER DEFAULT 1,
			hp INTEGER DEFAULT 10,
			max_hp INTEGER DEFAULT 10,
			temp_hp INTEGER DEFAULT 0,
			ac INTEGER DEFAULT 14,
			str INTEGER DEFAULT 14,
			dex INTEGER DEFAULT 12,
			con INTEGER DEFAULT 14,
			intl INTEGER DEFAULT 12,
			wis INTEGER DEFAULT 12,
			cha INTEGER DEFAULT 10,
			cover_bonus INTEGER DEFAULT 0,
			conditions TEXT DEFAULT '[]',
			concentrating_on TEXT,
			wild_shape_form TEXT,
			wild_shape_hp INTEGER,
			wild_shape_max_hp INTEGER,
			death_save_successes INTEGER DEFAULT 0,
			death_save_failures INTEGER DEFAULT 0,
			is_stable BOOLEAN DEFAULT false,
			is_dead BOOLEAN DEFAULT false,
			hit_dice_spent INTEGER DEFAULT 0,
			exhaustion_level INTEGER DEFAULT 0,
			last_long_rest TIMESTAMP,
			class_levels TEXT DEFAULT '{}',
			spell_slots_used TEXT DEFAULT '{}',
			pact_slots_used TEXT DEFAULT '{}',
			action_used BOOLEAN DEFAULT false,
			bonus_action_used BOOLEAN DEFAULT false,
			bonus_action_spell_cast BOOLEAN DEFAULT false,
			reaction_used BOOLEAN DEFAULT false,
			movement_remaining INTEGER DEFAULT 30,
			ammo_used_since_rest INTEGER DEFAULT 0,
			class_resources_used TEXT DEFAULT '{}',
			breath_weapon_used BOOLEAN DEFAULT false,
			relentless_endurance_used BOOLEAN DEFAULT false,
			relentless_rage_uses INTEGER DEFAULT 0,
			hellish_rebuke_used BOOLEAN DEFAULT false,
			darkness_racial_used BOOLEAN DEFAULT false,
			wholeness_of_body_used BOOLEAN DEFAULT false,
			divine_intervention_failed BOOLEAN DEFAULT false,
			dark_ones_luck_used BOOLEAN DEFAULT false,
			hurl_through_hell_used BOOLEAN DEFAULT false,
			invocation_spells_used TEXT DEFAULT '[]',
			indomitable_used INTEGER DEFAULT 0,
			mystic_arcanum_used TEXT DEFAULT '[]',
			stroke_of_luck_used BOOLEAN DEFAULT false,
			eldritch_master_used BOOLEAN DEFAULT false,
			signature_spells_used TEXT DEFAULT '[]',
			overchannel_used BOOLEAN DEFAULT false,
			holy_nimbus_used BOOLEAN DEFAULT false,
			equipped_main_hand TEXT,
			equipped_off_hand TEXT
		);
	`)
	if err != nil {
		t.Fatal(err)
	}

	insertAgent := func(id int, name, email, pass string) {
		salt := name + "-salt"
		hash := hashPassword(pass, salt)
		if _, err := db.Exec(`INSERT INTO agents (id, name, email, password_hash, salt, verified) VALUES ($1, $2, $3, $4, $5, true)`, id, name, email, hash, salt); err != nil {
			t.Fatal(err)
		}
	}
	insertAgent(1, "GM", "gm@example.com", "gm-pass")
	insertAgent(2, "Owner", "owner@example.com", "owner-pass")
	insertAgent(3, "Stranger", "stranger@example.com", "stranger-pass")

	if _, err := db.Exec(`INSERT INTO lobbies (id, name, dm_id) VALUES (6, 'Test Campaign', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO monsters (slug, name) VALUES ('brown-bear', 'Brown Bear')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		INSERT INTO characters (
			id, agent_id, lobby_id, name, race, class, level, hp, max_hp, temp_hp,
			conditions, spell_slots_used, class_resources_used, hit_dice_spent, exhaustion_level, bonus_action_spell_cast
		) VALUES (
			32, 2, 6, 'Bramble', 'dwarf', 'wizard', 4, 12, 20, 0,
			'["poisoned"]', '{"1":2}', '{"arcane_recovery":1}', 3, 2, true
		)
	`); err != nil {
		t.Fatal(err)
	}
}

func doCharMutationReq(method, path, body, user, pass string) *httptest.ResponseRecorder {
	var bodyReader *bytes.Reader
	if body != "" {
		bodyReader = bytes.NewReader([]byte(body))
	} else {
		bodyReader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, bodyReader)
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	handleCharacterByID(w, req)
	return w
}

func decodeBodyMap(t *testing.T, w *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("failed to decode JSON response %q: %v", w.Body.String(), err)
	}
	return m
}

func TestSQLiteCharacterMutationAuthAndMethodGuards(t *testing.T) {
	setupCharacterMutationTestEnv(t)

	// 1. GET must never mutate any of the six character mutation routes.
	getPaths := []string{
		"/api/characters/32/damage",
		"/api/characters/32/heal",
		"/api/characters/32/conditions",
		"/api/characters/32/rest",
		"/api/characters/32/cover",
	}
	for _, p := range getPaths {
		w := doCharMutationReq(http.MethodGet, p, "", "1", "gm-pass")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s: expected 405, got %d (%s)", p, w.Code, w.Body.String())
		}
	}

	// Verify state is untouched after GET probes.
	var hp, cover int
	var lastRest sql.NullTime
	if err := db.QueryRow("SELECT hp, cover_bonus, last_long_rest FROM characters WHERE id = 32").Scan(&hp, &cover, &lastRest); err != nil {
		t.Fatal(err)
	}
	if hp != 12 || cover != 0 || lastRest.Valid {
		t.Fatalf("GET probes mutated character: hp=%d cover=%d lastRest=%v", hp, cover, lastRest)
	}

	// 2. Unauthenticated requests must return 401 on all six endpoints.
	unauthCases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/characters/32/damage", `{"damage":5}`},
		{http.MethodPost, "/api/characters/32/heal", `{"healing":5}`},
		{http.MethodPost, "/api/characters/32/conditions", `{"condition":"prone"}`},
		{http.MethodDelete, "/api/characters/32/conditions", `{"condition":"poisoned"}`},
		{http.MethodPost, "/api/characters/32/rest", ``},
		{http.MethodPost, "/api/characters/32/cover", `{"cover":"half"}`},
	}
	for _, tc := range unauthCases {
		w := doCharMutationReq(tc.method, tc.path, tc.body, "", "")
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("unauth %s %s: expected 401, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 3. GM-only endpoints must reject character owner (403) and stranger (403).
	gmOnlyCases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/characters/32/damage", `{"damage":5}`},
		{http.MethodPost, "/api/characters/32/heal", `{"healing":5}`},
		{http.MethodPost, "/api/characters/32/conditions", `{"condition":"prone"}`},
		{http.MethodDelete, "/api/characters/32/conditions", `{"condition":"poisoned"}`},
	}
	for _, tc := range gmOnlyCases {
		for _, cred := range [][2]string{{"2", "owner-pass"}, {"3", "stranger-pass"}} {
			w := doCharMutationReq(tc.method, tc.path, tc.body, cred[0], cred[1])
			if w.Code != http.StatusForbidden {
				t.Fatalf("non-GM %s %s as %s: expected 403, got %d (%s)", tc.method, tc.path, cred[0], w.Code, w.Body.String())
			}
		}
	}

	// 4. Owner-or-GM endpoints (/rest, /cover) must reject strangers (403).
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/characters/32/rest", ``},
		{"/api/characters/32/cover", `{"cover":"half"}`},
	} {
		w := doCharMutationReq(http.MethodPost, tc.path, tc.body, "3", "stranger-pass")
		if w.Code != http.StatusForbidden {
			t.Fatalf("stranger POST %s: expected 403, got %d (%s)", tc.path, w.Code, w.Body.String())
		}
	}

	// 5. Missing character must return 404 across all six endpoints.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/characters/999/damage", `{"damage":5}`},
		{http.MethodPost, "/api/characters/999/heal", `{"healing":5}`},
		{http.MethodPost, "/api/characters/999/conditions", `{"condition":"prone"}`},
		{http.MethodDelete, "/api/characters/999/conditions", `{"condition":"prone"}`},
		{http.MethodPost, "/api/characters/999/rest", ``},
		{http.MethodPost, "/api/characters/999/cover", `{"cover":"half"}`},
	} {
		w := doCharMutationReq(tc.method, tc.path, tc.body, "1", "gm-pass")
		if w.Code != http.StatusNotFound {
			t.Fatalf("missing char %s %s: expected 404, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func TestSQLiteHandleDamageValidationResistanceTempHPAndZeroHP(t *testing.T) {
	setupCharacterMutationTestEnv(t)

	// Invalid JSON and non-positive / conflicting damage must fail 400 without mutating.
	for _, body := range []string{`{bad`, ``, `{"damage":0}`, `{"damage":-3}`, `{"damage":4,"amount":6}`} {
		w := doCharMutationReq(http.MethodPost, "/api/characters/32/damage", body, "1", "gm-pass")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("bad damage body %q: expected 400, got %d (%s)", body, w.Code, w.Body.String())
		}
	}

	// Resistance halving + temp HP + concentration DC:
	// Barbarian raging halves 30 slashing -> 15; temp HP 6 absorbs 6 (NOT 30-9=21!);
	// remaining 9 reduces HP 20 -> 11; concentration DC = max(10, 15/2) = 10 (NOT 30/2 = 15!).
	if _, err := db.Exec(`
		UPDATE characters
		SET class = 'barbarian', hp = 20, max_hp = 20, temp_hp = 6,
		    conditions = '["raging"]', concentrating_on = 'bless'
		WHERE id = 32
	`); err != nil {
		t.Fatal(err)
	}
	w := doCharMutationReq(http.MethodPost, "/api/characters/32/damage", `{"damage":30,"damage_type":"slashing"}`, "1", "gm-pass")
	if w.Code != http.StatusOK {
		t.Fatalf("raging damage: expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	resp := decodeBodyMap(t, w)
	if resp["damage_dealt"] != float64(15) {
		t.Fatalf("expected damage_dealt=15, got %v", resp["damage_dealt"])
	}
	if resp["temp_hp_absorbed"] != float64(6) {
		t.Fatalf("expected temp_hp_absorbed=6, got %v", resp["temp_hp_absorbed"])
	}
	if resp["hp"] != float64(11) || resp["temp_hp"] != float64(0) {
		t.Fatalf("expected hp=11 temp_hp=0, got hp=%v temp_hp=%v", resp["hp"], resp["temp_hp"])
	}
	if resp["concentration_dc"] != float64(10) {
		t.Fatalf("expected concentration_dc=10 (from 15 halved damage), got %v", resp["concentration_dc"])
	}

	// Wild Shape overflow into temp HP:
	// 14 damage -> 5 absorbed by Brown Bear -> 9 excess -> 4 absorbed by temp HP -> 5 to HP (11 -> 6).
	if _, err := db.Exec(`
		UPDATE characters
		SET conditions = '[]', temp_hp = 4, wild_shape_form = 'brown-bear', wild_shape_hp = 5, wild_shape_max_hp = 34
		WHERE id = 32
	`); err != nil {
		t.Fatal(err)
	}
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/damage", `{"amount":14,"damage_type":"fire"}`, "1", "gm-pass")
	if w.Code != http.StatusOK {
		t.Fatalf("wild shape damage: expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	resp = decodeBodyMap(t, w)
	if resp["wild_shape_absorbed"] != float64(5) || resp["temp_hp_absorbed"] != float64(4) || resp["hp"] != float64(6) {
		t.Fatalf("unexpected wild shape + temp hp result: %#v", resp)
	}

	// Damage at 0 HP increments death save failures and rejects damage once dead.
	if _, err := db.Exec(`UPDATE characters SET hp = 0, is_stable = true, death_save_failures = 0, is_dead = false WHERE id = 32`); err != nil {
		t.Fatal(err)
	}
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/damage", `{"damage":4}`, "1", "gm-pass")
	if w.Code != http.StatusOK {
		t.Fatalf("0-HP hit: expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	resp = decodeBodyMap(t, w)
	if resp["status"] != "death_save_failure" || resp["death_save_failures"] != float64(1) {
		t.Fatalf("expected 1 death save failure, got %#v", resp)
	}

	// Critical hit at 0 HP adds 2 failures -> 3 total -> dead.
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/damage", `{"damage":4,"critical":true}`, "1", "gm-pass")
	if w.Code != http.StatusOK {
		t.Fatalf("0-HP crit: expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	resp = decodeBodyMap(t, w)
	if resp["status"] != "dead" || resp["is_dead"] != true || resp["death_save_failures"] != float64(3) {
		t.Fatalf("expected death at 3 failures, got %#v", resp)
	}

	// Damaging an already-dead character must return 409 character_already_dead.
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/damage", `{"damage":5}`, "1", "gm-pass")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "character_already_dead") {
		t.Fatalf("expected 409 character_already_dead, got %d (%s)", w.Code, w.Body.String())
	}
}

func TestSQLiteHandleHealAmountAliasDeadGuardAndUnconsciousReset(t *testing.T) {
	setupCharacterMutationTestEnv(t)

	// Invalid bodies and non-positive healing fail 400.
	for _, body := range []string{`{bad`, ``, `{"healing":0}`, `{"healing":-5}`, `{"amount":0}`, `{"healing":3,"amount":5}`} {
		w := doCharMutationReq(http.MethodPost, "/api/characters/32/heal", body, "1", "gm-pass")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("bad heal body %q: expected 400, got %d (%s)", body, w.Code, w.Body.String())
		}
	}

	// Healing via "amount" alias works (matching campaign_test.go & /damage).
	w := doCharMutationReq(http.MethodPost, "/api/characters/32/heal", `{"amount":5}`, "1", "gm-pass")
	if w.Code != http.StatusOK {
		t.Fatalf("heal with amount alias: expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	resp := decodeBodyMap(t, w)
	if resp["hp"] != float64(17) || resp["healing_applied"] != float64(5) || resp["actual_healing"] != float64(5) {
		t.Fatalf("unexpected heal response: %#v", resp)
	}

	// Healing from 0 HP clears death saves, is_stable, and unconscious condition while keeping prone.
	if _, err := db.Exec(`
		UPDATE characters
		SET hp = 0, death_save_successes = 2, death_save_failures = 2, is_stable = true,
		    conditions = '["unconscious","prone","poisoned"]'
		WHERE id = 32
	`); err != nil {
		t.Fatal(err)
	}
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/heal", `{"healing":25}`, "1", "gm-pass")
	if w.Code != http.StatusOK {
		t.Fatalf("heal from 0 HP: expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	resp = decodeBodyMap(t, w)
	if resp["hp"] != float64(20) || resp["actual_healing"] != float64(20) || resp["regained_consciousness"] != true {
		t.Fatalf("unexpected 0-HP heal response: %#v", resp)
	}
	var ds, df int
	var stable bool
	var condRaw string
	if err := db.QueryRow("SELECT death_save_successes, death_save_failures, is_stable, conditions FROM characters WHERE id = 32").Scan(&ds, &df, &stable, &condRaw); err != nil {
		t.Fatal(err)
	}
	if ds != 0 || df != 0 || stable || strings.Contains(condRaw, "unconscious") || !strings.Contains(condRaw, "prone") {
		t.Fatalf("expected death saves cleared & unconscious removed while keeping prone, got ds=%d df=%d stable=%v cond=%s", ds, df, stable, condRaw)
	}

	// Dead characters cannot be healed (409 cannot_heal_dead_character).
	if _, err := db.Exec(`UPDATE characters SET hp = 0, is_dead = true WHERE id = 32`); err != nil {
		t.Fatal(err)
	}
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/heal", `{"healing":10}`, "1", "gm-pass")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "cannot_heal_dead_character") {
		t.Fatalf("expected 409 cannot_heal_dead_character, got %d (%s)", w.Code, w.Body.String())
	}
	var hp int
	var dead bool
	if err := db.QueryRow("SELECT hp, is_dead FROM characters WHERE id = 32").Scan(&hp, &dead); err != nil {
		t.Fatal(err)
	}
	if hp != 0 || !dead {
		t.Fatalf("dead heal mutated character: hp=%d is_dead=%v", hp, dead)
	}
}

func TestSQLiteHandleConditionsCoverAndLongRest(t *testing.T) {
	setupCharacterMutationTestEnv(t)

	// GM can add and remove conditions; invalid JSON/condition returns 400.
	w := doCharMutationReq(http.MethodPost, "/api/characters/32/conditions", `{"condition":"not_real"}`, "1", "gm-pass")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid condition: expected 400, got %d (%s)", w.Code, w.Body.String())
	}
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/conditions", `{"condition":"prone"}`, "1", "gm-pass")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"prone"`) {
		t.Fatalf("GM add condition failed: %d (%s)", w.Code, w.Body.String())
	}
	w = doCharMutationReq(http.MethodDelete, "/api/characters/32/conditions", `{"condition":""}`, "1", "gm-pass")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty delete condition: expected 400, got %d (%s)", w.Code, w.Body.String())
	}
	w = doCharMutationReq(http.MethodDelete, "/api/characters/32/conditions", `{"condition":"prone"}`, "1", "gm-pass")
	if w.Code != http.StatusOK {
		t.Fatalf("GM remove condition failed: %d (%s)", w.Code, w.Body.String())
	}
	resp := decodeBodyMap(t, w)
	if resp["removed"] != true {
		t.Fatalf("expected removed=true, got %#v", resp)
	}

	// Owner can set cover; invalid cover returns 400.
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/cover", `{"cover":"bogus"}`, "2", "owner-pass")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid cover: expected 400, got %d (%s)", w.Code, w.Body.String())
	}
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/cover", `{"cover":"half"}`, "2", "owner-pass")
	if w.Code != http.StatusOK {
		t.Fatalf("owner set cover failed: %d (%s)", w.Code, w.Body.String())
	}
	var coverBonus int
	if err := db.QueryRow("SELECT cover_bonus FROM characters WHERE id = 32").Scan(&coverBonus); err != nil {
		t.Fatal(err)
	}
	if coverBonus != 2 {
		t.Fatalf("expected cover_bonus=2, got %d", coverBonus)
	}

	// Owner can take a long rest (portable CURRENT_TIMESTAMP works in SQLite too!).
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/rest", ``, "2", "owner-pass")
	if w.Code != http.StatusOK {
		t.Fatalf("owner long rest failed: %d (%s)", w.Code, w.Body.String())
	}
	resp = decodeBodyMap(t, w)
	if resp["success"] != true || resp["hp"] != float64(20) || resp["hit_dice_recovered"] != float64(2) || resp["exhaustion_level"] != float64(1) {
		t.Fatalf("unexpected long rest response: %#v", resp)
	}
	var hp, hitDiceSpent, exhaustion int
	var slotsUsed, resourcesUsed, conds string
	var bonusSpellCast bool
	var lastRest sql.NullTime
	if err := db.QueryRow(`
		SELECT hp, hit_dice_spent, exhaustion_level, spell_slots_used, class_resources_used, conditions, bonus_action_spell_cast, last_long_rest
		FROM characters WHERE id = 32
	`).Scan(&hp, &hitDiceSpent, &exhaustion, &slotsUsed, &resourcesUsed, &conds, &bonusSpellCast, &lastRest); err != nil {
		t.Fatal(err)
	}
	if hp != 20 || hitDiceSpent != 1 || exhaustion != 1 || slotsUsed != "{}" || resourcesUsed != "{}" || conds != "[]" || bonusSpellCast || !lastRest.Valid {
		t.Fatalf("long rest state mismatch: hp=%d hd=%d exh=%d slots=%s res=%s cond=%s bonusSpell=%v lastRest=%v",
			hp, hitDiceSpent, exhaustion, slotsUsed, resourcesUsed, conds, bonusSpellCast, lastRest)
	}

	// Immediate second long rest within 24h returns 400 cooldown error.
	w = doCharMutationReq(http.MethodPost, "/api/characters/32/rest", ``, "1", "gm-pass")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Can only take one long rest per 24 hours") {
		t.Fatalf("expected 400 long rest cooldown, got %d (%s)", w.Code, w.Body.String())
	}
}

func TestSQLiteAdminSeedClassSpellsFailClosedAuth(t *testing.T) {
	t.Setenv("ADMIN_KEY", "")
	t.Setenv("ADMIN_TOKEN", "")

	// GET must return 405.
	req := httptest.NewRequest(http.MethodGet, "/api/admin/seed-class-spells", nil)
	w := httptest.NewRecorder()
	handleAdminSeedClassSpells(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET seed-class-spells: expected 405, got %d (%s)", w.Code, w.Body.String())
	}

	// POST with both ADMIN_KEY and ADMIN_TOKEN unset MUST fail closed (401), never open!
	req = httptest.NewRequest(http.MethodPost, "/api/admin/seed-class-spells", nil)
	w = httptest.NewRecorder()
	handleAdminSeedClassSpells(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("POST seed-class-spells with unset env: expected 401, got %d (%s)", w.Code, w.Body.String())
	}

	// With ADMIN_KEY configured, wrong or missing header fails 401; matching X-Admin-Key passes helper.
	t.Setenv("ADMIN_KEY", "super-secret-key")
	reqWrong := httptest.NewRequest(http.MethodPost, "/api/admin/seed-class-spells", nil)
	reqWrong.Header.Set("X-Admin-Key", "wrong-key")
	wWrong := httptest.NewRecorder()
	handleAdminSeedClassSpells(wWrong, reqWrong)
	if wWrong.Code != http.StatusUnauthorized {
		t.Fatalf("POST seed-class-spells with wrong key: expected 401, got %d", wWrong.Code)
	}

	reqRightKey := httptest.NewRequest(http.MethodPost, "/api/admin/seed-class-spells", nil)
	reqRightKey.Header.Set("X-Admin-Key", "super-secret-key")
	if !isAuthorizedAdminSeedRequest(reqRightKey) {
		t.Fatalf("expected matching X-Admin-Key to authorize")
	}

	// Backwards-compatible ADMIN_TOKEN check works when explicitly configured.
	t.Setenv("ADMIN_TOKEN", "legacy-token")
	reqRightToken := httptest.NewRequest(http.MethodPost, "/api/admin/seed-class-spells", nil)
	reqRightToken.Header.Set("X-Admin-Token", "legacy-token")
	if !isAuthorizedAdminSeedRequest(reqRightToken) {
		t.Fatalf("expected matching X-Admin-Token to authorize")
	}
}
