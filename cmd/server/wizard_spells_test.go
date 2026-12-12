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

func setupWizardSpellsTestEnv(t *testing.T) {
	t.Helper()
	originalDB := db
	originalSpells := srdSpellsMemory

	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	db = database

	testSpells := map[string]SRDSpell{
		"fire-bolt":        {Name: "Fire Bolt", Level: 0, School: "evocation", CastingTime: "1 action", Components: "V, S", DamageDice: "1d10", DamageType: "fire"},
		"mage-hand":        {Name: "Mage Hand", Level: 0, School: "conjuration", CastingTime: "1 action", Components: "V, S"},
		"prestidigitation": {Name: "Prestidigitation", Level: 0, School: "transmutation", CastingTime: "1 action", Components: "V, S"},
		"minor-illusion":   {Name: "Minor Illusion", Level: 0, School: "illusion", CastingTime: "1 action", Components: "S, M"},
		"eldritch-blast":   {Name: "Eldritch Blast", Level: 0, School: "evocation", CastingTime: "1 action", Components: "V, S", DamageDice: "1d10", DamageType: "force"},
		"magic-missile":    {Name: "Magic Missile", Level: 1, School: "evocation", CastingTime: "1 action", Components: "V, S"},
		"shield":           {Name: "Shield", Level: 1, School: "abjuration", CastingTime: "1 reaction", Components: "V, S"},
		"mage-armor":       {Name: "Mage Armor", Level: 1, School: "abjuration", CastingTime: "1 action", Components: "V, S, M"},
		"detect-magic":     {Name: "Detect Magic", Level: 1, School: "divination", CastingTime: "1 action", Components: "V, S", IsRitual: true},
		"sleep":            {Name: "Sleep", Level: 1, School: "enchantment", CastingTime: "1 action", Components: "V, S, M"},
		"burning-hands":    {Name: "Burning Hands", Level: 1, School: "evocation", CastingTime: "1 action", Components: "V, S"},
		"find-familiar":    {Name: "Find Familiar", Level: 1, School: "conjuration", CastingTime: "1 hour", Components: "V, S, M", IsRitual: true},
		"charm-person":     {Name: "Charm Person", Level: 1, School: "enchantment", CastingTime: "1 action", Components: "V, S"},
		"bless":            {Name: "Bless", Level: 1, School: "enchantment", CastingTime: "1 action", Components: "V, S, M"},
		"cure-wounds":      {Name: "Cure Wounds", Level: 1, School: "evocation", CastingTime: "1 action", Components: "V, S"},
	}
	srdSpellsMemory = testSpells

	t.Cleanup(func() {
		_ = database.Close()
		db = originalDB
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
			con INTEGER DEFAULT 10,
			intl INTEGER DEFAULT 10,
			wis INTEGER DEFAULT 10,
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
			class_resources TEXT DEFAULT '{}',
			mystic_arcanum TEXT DEFAULT '{}',
			mystic_arcanum_used TEXT DEFAULT '[]',
			eldritch_invocations TEXT DEFAULT '[]',
			last_active TIMESTAMP
		);
		CREATE TABLE class_spells (
			class_slug TEXT,
			spell_slug TEXT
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
		INSERT INTO agents (id, name, password_hash, salt, verified) VALUES
			(53, 'goated_ilex', $1, 'salt53', true),
			(54, 'custom_wiz', $2, 'salt54', true),
			(55, 'fighter_user', $3, 'salt55', true),
			(56, 'warlock_user', $4, 'salt56', true);
		INSERT INTO lobbies (id, name, setting, status, dm_id) VALUES
			(6, 'Goated Refresh Party', 'Lantern-lit ruin', 'active', 1);
	`, hashPassword("ilex-pass", "salt53"),
		hashPassword("wiz-pass", "salt54"),
		hashPassword("fig-pass", "salt55"),
		hashPassword("war-pass", "salt56"))
	if err != nil {
		t.Fatal(err)
	}
}

func slugListFromInterface(t *testing.T, raw interface{}) []string {
	t.Helper()
	if raw == nil {
		return nil
	}
	arr, ok := raw.([]interface{})
	if !ok {
		t.Fatalf("expected []interface{}, got %T (%v)", raw, raw)
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		switch v := item.(type) {
		case string:
			out = append(out, v)
		case map[string]interface{}:
			if slug, ok := v["slug"].(string); ok {
				out = append(out, slug)
			}
		default:
			t.Fatalf("unexpected element type %T", item)
		}
	}
	return out
}

func TestSQLiteWizardStartingSpellsOnCreate(t *testing.T) {
	setupWizardSpellsTestEnv(t)

	t.Run("creates wizard with default cantrips, spellbook, and prepared spells", func(t *testing.T) {
		body := `{"name":"Tamsin Vale","class":"wizard","race":"elf","str":8,"dex":14,"con":12,"int":16,"wis":12,"cha":10}`
		req := httptest.NewRequest(http.MethodPost, "/api/characters", strings.NewReader(body))
		req.SetBasicAuth("53", "ilex-pass")
		w := httptest.NewRecorder()
		handleCharacters(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		charID := int(resp["character_id"].(float64))

		var knownRaw, preparedRaw string
		if err := db.QueryRow(`SELECT known_spells, prepared_spells FROM characters WHERE id = $1`, charID).Scan(&knownRaw, &preparedRaw); err != nil {
			t.Fatal(err)
		}
		var known, prepared []string
		if err := json.Unmarshal([]byte(knownRaw), &known); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(preparedRaw), &prepared); err != nil {
			t.Fatal(err)
		}
		if len(known) != 9 {
			t.Fatalf("expected 9 starting wizard known spells (3 cantrips + 6 level-1), got %d: %v", len(known), known)
		}
		if len(prepared) != 4 {
			t.Fatalf("expected 4 initial prepared spells for L1 INT 16 wizard, got %d: %v", len(prepared), prepared)
		}
		if prepared[0] != "magic-missile" || prepared[3] != "detect-magic" {
			t.Fatalf("unexpected prepared spells: %v", prepared)
		}
	})

	t.Run("preserves explicit custom known_spells and prepares level-1 spells only", func(t *testing.T) {
		body := `{"name":"Custom Arcanist","class":"wizard","race":"human","str":8,"dex":14,"con":12,"int":14,"wis":10,"cha":10,"known_spells":["minor-illusion","fire-bolt","find-familiar","sleep","shield","burning-hands"]}`
		req := httptest.NewRequest(http.MethodPost, "/api/characters", strings.NewReader(body))
		req.SetBasicAuth("54", "wiz-pass")
		w := httptest.NewRecorder()
		handleCharacters(w, req)

		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		charID := int(resp["character_id"].(float64))

		var knownRaw, preparedRaw string
		if err := db.QueryRow(`SELECT known_spells, prepared_spells FROM characters WHERE id = $1`, charID).Scan(&knownRaw, &preparedRaw); err != nil {
			t.Fatal(err)
		}
		var known, prepared []string
		json.Unmarshal([]byte(knownRaw), &known)
		json.Unmarshal([]byte(preparedRaw), &prepared)

		if len(known) != 6 || known[0] != "minor-illusion" {
			t.Fatalf("expected custom known_spells preserved verbatim, got %v", known)
		}
		// Level 1 + INT 14 (+2) = max_prepared 3; cantrips must not be prepared
		if len(prepared) != 3 {
			t.Fatalf("expected 3 prepared leveled spells, got %v", prepared)
		}
		for _, slug := range prepared {
			if srdSpellsMemory[slug].Level == 0 {
				t.Fatalf("cantrip %q should not be in prepared_spells: %v", slug, prepared)
			}
		}
	})

	t.Run("fighter does not receive wizard spells", func(t *testing.T) {
		body := `{"name":"Bramble Test","class":"fighter","race":"human","str":16,"dex":12,"con":14,"int":10,"wis":10,"cha":10}`
		req := httptest.NewRequest(http.MethodPost, "/api/characters", strings.NewReader(body))
		req.SetBasicAuth("55", "fig-pass")
		w := httptest.NewRecorder()
		handleCharacters(w, req)

		var resp map[string]interface{}
		json.Unmarshal(w.Body.Bytes(), &resp)
		charID := int(resp["character_id"].(float64))

		var knownRaw, preparedRaw string
		db.QueryRow(`SELECT known_spells, prepared_spells FROM characters WHERE id = $1`, charID).Scan(&knownRaw, &preparedRaw)
		if knownRaw != "[]" || preparedRaw != "[]" {
			t.Fatalf("expected empty spells for fighter, got known=%s prepared=%s", knownRaw, preparedRaw)
		}
	})
}

func TestSQLiteWizardSpellsReadbackAndEndpoints(t *testing.T) {
	setupWizardSpellsTestEnv(t)

	// Seed an existing uninitialized wizard matching Ilex Vale 5616 (#34): empty known_spells & prepared_spells
	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, str, dex, con, intl, wis, cha, hp, max_hp, ac, spell_slots_used, known_spells, prepared_spells)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 8, 16, 12, 16, 12, 10, 4, 7, 13, '{"1":2}', '[]', '[]')
	`)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("GET /api/characters/{id} exposes cantrips, known_spells, and prepared_spells without mutating DB", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/characters/34", nil)
		w := httptest.NewRecorder()
		handleCharacterByID(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		cantrips := slugListFromInterface(t, resp["cantrips"])
		known := slugListFromInterface(t, resp["known_spells"])
		prepared := slugListFromInterface(t, resp["prepared_spells"])

		if strings.Join(cantrips, ",") != "fire-bolt,mage-hand,prestidigitation" {
			t.Fatalf("unexpected cantrips: %v", cantrips)
		}
		if len(known) != 9 {
			t.Fatalf("expected 9 known_spells, got %d: %v", len(known), known)
		}
		if len(prepared) != 4 {
			t.Fatalf("expected 4 prepared_spells, got %d: %v", len(prepared), prepared)
		}
		if int(resp["prepared_count"].(float64)) != 4 || int(resp["max_prepared"].(float64)) != 4 || int(resp["slots_remaining"].(float64)) != 0 {
			t.Fatalf("unexpected prepared counts: prepared_count=%v max_prepared=%v slots_remaining=%v", resp["prepared_count"], resp["max_prepared"], resp["slots_remaining"])
		}

		// Confirm read-only: DB stayed unmodified
		var storedKnown, storedPrepared string
		db.QueryRow(`SELECT known_spells, prepared_spells FROM characters WHERE id = 34`).Scan(&storedKnown, &storedPrepared)
		if storedKnown != "[]" || storedPrepared != "[]" {
			t.Fatalf("GET mutated DB: known=%s prepared=%s", storedKnown, storedPrepared)
		}
	})

	t.Run("GET /api/characters/{id}/spells exposes cantrips, known_spells, and prepared_spells", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/characters/34/spells", nil)
		req.SetBasicAuth("53", "ilex-pass")
		w := httptest.NewRecorder()
		handleCharacterSpells(w, req, 34)

		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if int(resp["count"].(float64)) != 9 {
			t.Fatalf("expected count=9, got %v", resp["count"])
		}
		if int(resp["cantrip_count"].(float64)) != 3 {
			t.Fatalf("expected cantrip_count=3, got %v", resp["cantrip_count"])
		}
		if int(resp["prepared_count"].(float64)) != 4 {
			t.Fatalf("expected prepared_count=4, got %v", resp["prepared_count"])
		}
		cantrips := slugListFromInterface(t, resp["cantrips"])
		if strings.Join(cantrips, ",") != "fire-bolt,mage-hand,prestidigitation" {
			t.Fatalf("unexpected cantrips: %v", cantrips)
		}
	})

	t.Run("GET /api/characters/{id}/prepare exposes cantrips, spellbook, and prepared_spells", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/characters/34/prepare", nil)
		req.SetBasicAuth("53", "ilex-pass")
		w := httptest.NewRecorder()
		handlePrepareSpells(w, req, 34)

		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(slugListFromInterface(t, resp["prepared_spells"])) != 4 {
			t.Fatalf("expected 4 prepared_spells, got %v", resp["prepared_spells"])
		}
		if len(slugListFromInterface(t, resp["cantrips"])) != 3 {
			t.Fatalf("expected 3 cantrips, got %v", resp["cantrips"])
		}
		if len(slugListFromInterface(t, resp["known_spells"])) != 9 {
			t.Fatalf("expected 9 known_spells, got %v", resp["known_spells"])
		}
	})

	t.Run("POST /api/characters/{id}/prepare preserves starting cantrips and spellbook", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/characters/34/prepare", strings.NewReader(`{"spells":["sleep","burning-hands"]}`))
		req.SetBasicAuth("53", "ilex-pass")
		w := httptest.NewRecorder()
		handlePrepareSpells(w, req, 34)

		var resp map[string]interface{}
		json.Unmarshal(w.Body.Bytes(), &resp)
		if resp["success"] != true {
			t.Fatalf("expected success=true, got %v", resp)
		}
		if len(slugListFromInterface(t, resp["cantrips"])) != 3 {
			t.Fatalf("expected 3 cantrips after prepare, got %v", resp["cantrips"])
		}

		// Subsequent GET /api/characters/34 must show the 2 explicit prepared spells AND still show the 3 cantrips
		reqGet := httptest.NewRequest(http.MethodGet, "/api/characters/34", nil)
		wGet := httptest.NewRecorder()
		handleCharacterByID(wGet, reqGet)
		var sheet map[string]interface{}
		json.Unmarshal(wGet.Body.Bytes(), &sheet)

		prepared := slugListFromInterface(t, sheet["prepared_spells"])
		cantrips := slugListFromInterface(t, sheet["cantrips"])
		if strings.Join(prepared, ",") != "sleep,burning-hands" {
			t.Fatalf("expected explicit prepared_spells, got %v", prepared)
		}
		if strings.Join(cantrips, ",") != "fire-bolt,mage-hand,prestidigitation" {
			t.Fatalf("expected starting cantrips preserved after /prepare, got %v", cantrips)
		}
	})

	t.Run("PUT /api/characters/{id}/spells add preserves starting spellbook", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/api/characters/34/spells", strings.NewReader(`{"add":["find-familiar"]}`))
		req.SetBasicAuth("53", "ilex-pass")
		w := httptest.NewRecorder()
		handleCharacterSpells(w, req, 34)

		var resp map[string]interface{}
		json.Unmarshal(w.Body.Bytes(), &resp)
		if resp["success"] != true {
			t.Fatalf("expected success=true, got %v", resp)
		}
		if int(resp["count"].(float64)) != 10 {
			t.Fatalf("expected 10 spells (9 starting + find-familiar), got %v: %v", resp["count"], resp["known_spells"])
		}
		if int(resp["cantrip_count"].(float64)) != 3 {
			t.Fatalf("expected 3 cantrips preserved, got %v", resp["cantrip_count"])
		}
	})

	t.Run("customized wizard with explicit known_spells and empty prepared_spells is not overwritten", func(t *testing.T) {
		_, err := db.Exec(`
			INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, str, dex, con, intl, wis, cha, hp, max_hp, ac, known_spells, prepared_spells)
			VALUES (43, 54, 6, 'Mahir Custom', 'wizard', 'human', 1, 8, 12, 12, 16, 10, 10, 7, 7, 11, '["minor-illusion","magic-missile"]', '[]')
		`)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/characters/43", nil)
		w := httptest.NewRecorder()
		handleCharacterByID(w, req)

		var resp map[string]interface{}
		json.Unmarshal(w.Body.Bytes(), &resp)
		if strings.Join(slugListFromInterface(t, resp["cantrips"]), ",") != "minor-illusion" {
			t.Fatalf("expected only custom cantrip minor-illusion, got %v", resp["cantrips"])
		}
		if strings.Join(slugListFromInterface(t, resp["known_spells"]), ",") != "minor-illusion,magic-missile" {
			t.Fatalf("expected custom known_spells verbatim, got %v", resp["known_spells"])
		}
		if len(slugListFromInterface(t, resp["prepared_spells"])) != 0 {
			t.Fatalf("expected customized wizard empty prepared_spells preserved, got %v", resp["prepared_spells"])
		}
	})
}

func TestSQLiteMyTurnCastableSpells(t *testing.T) {
	setupWizardSpellsTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, str, dex, con, intl, wis, cha, hp, max_hp, ac, spell_slots_used, known_spells, prepared_spells)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 8, 16, 12, 16, 12, 10, 4, 7, 13, '{"1":2}', '[]', '[]')
	`)
	if err != nil {
		t.Fatal(err)
	}

	getMyTurn := func(agentID, pass string) map[string]interface{} {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/my-turn", nil)
		req.SetBasicAuth(agentID, pass)
		w := httptest.NewRecorder()
		handleMyTurn(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}

	findCastAction := func(resp map[string]interface{}) map[string]interface{} {
		opts := resp["your_options"].(map[string]interface{})
		acts := opts["actions"].([]interface{})
		for _, raw := range acts {
			act := raw.(map[string]interface{})
			if act["name"] == "Cast" {
				return act
			}
		}
		return nil
	}

	t.Run("wizard with 0/2 slots out of combat exposes cantrips and ritual-only prepared spells", func(t *testing.T) {
		resp := getMyTurn("53", "ilex-pass")
		char := resp["character"].(map[string]interface{})

		cantrips := slugListFromInterface(t, char["cantrips"])
		if strings.Join(cantrips, ",") != "fire-bolt,mage-hand,prestidigitation" {
			t.Fatalf("expected 3 cantrips in character.cantrips, got %v", cantrips)
		}
		if len(slugListFromInterface(t, char["known_spells"])) != 9 {
			t.Fatalf("expected 9 known_spells, got %v", char["known_spells"])
		}
		if len(slugListFromInterface(t, char["prepared_spells"])) != 4 {
			t.Fatalf("expected 4 prepared_spells, got %v", char["prepared_spells"])
		}

		castable := char["castable_spells"].(map[string]interface{})
		if castable["has_available_slots"] != false {
			t.Fatalf("expected has_available_slots=false, got %v", castable["has_available_slots"])
		}
		if castable["cantrips_only"] != true {
			t.Fatalf("expected cantrips_only=true, got %v", castable["cantrips_only"])
		}
		if strings.Join(slugListFromInterface(t, castable["cantrips"]), ",") != "fire-bolt,mage-hand,prestidigitation" {
			t.Fatalf("unexpected castable cantrips: %v", castable["cantrips"])
		}
		castablePrepared := slugListFromInterface(t, castable["prepared_spells"])
		if strings.Join(castablePrepared, ",") != "detect-magic" {
			t.Fatalf("expected only ritual detect-magic castable out of combat with 0 slots, got %v", castablePrepared)
		}
		ritualEntry := castable["prepared_spells"].([]interface{})[0].(map[string]interface{})
		if ritualEntry["ritual_only"] != true {
			t.Fatalf("expected ritual_only=true on detect-magic, got %v", ritualEntry)
		}

		castAct := findCastAction(resp)
		if castAct == nil {
			t.Fatal("expected Cast action in your_options.actions")
		}
		if !strings.Contains(castAct["description"].(string), "0 leveled spell slots remaining") {
			t.Fatalf("expected slot-aware Cast description, got %q", castAct["description"])
		}
		if strings.Join(slugListFromInterface(t, castAct["cantrips"]), ",") != "fire-bolt,mage-hand,prestidigitation" {
			t.Fatalf("expected Cast action cantrips, got %v", castAct["cantrips"])
		}
		if strings.Join(slugListFromInterface(t, castAct["prepared_spells"]), ",") != "detect-magic" {
			t.Fatalf("expected Cast action prepared_spells=[detect-magic], got %v", castAct["prepared_spells"])
		}
	})

	t.Run("wizard with 0/2 slots IN combat exposes cantrips only (no ritual casting)", func(t *testing.T) {
		_, err := db.Exec(`
			INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active)
			VALUES (6, 1, 0, '[{"id":34,"name":"Ilex Vale 5616","initiative":15}]', true)
		`)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Exec(`DELETE FROM combat_state WHERE lobby_id = 6`) })

		resp := getMyTurn("53", "ilex-pass")
		char := resp["character"].(map[string]interface{})
		castable := char["castable_spells"].(map[string]interface{})
		if len(slugListFromInterface(t, castable["prepared_spells"])) != 0 {
			t.Fatalf("expected 0 castable prepared spells in combat with 0 slots, got %v", castable["prepared_spells"])
		}
		if len(slugListFromInterface(t, castable["cantrips"])) != 3 {
			t.Fatalf("expected 3 castable cantrips in combat, got %v", castable["cantrips"])
		}
	})

	t.Run("wizard with 2/2 slots exposes both cantrips and all prepared spells as castable", func(t *testing.T) {
		db.Exec(`UPDATE characters SET spell_slots_used = '{}', bonus_action_spell_cast = false WHERE id = 34`)

		resp := getMyTurn("53", "ilex-pass")
		char := resp["character"].(map[string]interface{})
		castable := char["castable_spells"].(map[string]interface{})
		if castable["has_available_slots"] != true || castable["cantrips_only"] != false {
			t.Fatalf("expected slots available, got %v", castable)
		}
		castablePrepared := slugListFromInterface(t, castable["prepared_spells"])
		if strings.Join(castablePrepared, ",") != "magic-missile,shield,mage-armor,detect-magic" {
			t.Fatalf("expected all 4 prepared spells castable, got %v", castablePrepared)
		}
		castAct := findCastAction(resp)
		if strings.Join(slugListFromInterface(t, castAct["prepared_spells"]), ",") != "magic-missile,shield,mage-armor,detect-magic" {
			t.Fatalf("expected Cast action prepared_spells, got %v", castAct["prepared_spells"])
		}
	})

	t.Run("bonus action spell restriction limits castable spells to cantrips only", func(t *testing.T) {
		db.Exec(`UPDATE characters SET spell_slots_used = '{}', bonus_action_spell_cast = true WHERE id = 34`)
		t.Cleanup(func() { db.Exec(`UPDATE characters SET bonus_action_spell_cast = false WHERE id = 34`) })

		resp := getMyTurn("53", "ilex-pass")
		char := resp["character"].(map[string]interface{})
		castable := char["castable_spells"].(map[string]interface{})
		if castable["cantrips_only"] != true {
			t.Fatalf("expected cantrips_only=true after bonus action spell, got %v", castable)
		}
		if len(slugListFromInterface(t, castable["prepared_spells"])) != 0 {
			t.Fatalf("expected 0 castable leveled spells after bonus action spell, got %v", castable["prepared_spells"])
		}
		if len(slugListFromInterface(t, castable["cantrips"])) != 3 {
			t.Fatalf("expected 3 castable cantrips, got %v", castable["cantrips"])
		}
	})

	t.Run("dead wizard still has empty actions list (no Cast action)", func(t *testing.T) {
		db.Exec(`UPDATE characters SET is_dead = true, hp = 0 WHERE id = 34`)
		t.Cleanup(func() { db.Exec(`UPDATE characters SET is_dead = false, hp = 4 WHERE id = 34`) })

		resp := getMyTurn("53", "ilex-pass")
		if findCastAction(resp) != nil {
			t.Fatal("dead character must not be offered Cast action")
		}
	})

	t.Run("non-caster fighter has no cantrips, castable_spells, or Cast action", func(t *testing.T) {
		_, err := db.Exec(`
			INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, str, dex, con, intl, wis, cha, hp, max_hp, ac)
			VALUES (32, 55, 6, 'Bramble Ash', 'fighter', 'dwarf', 1, 16, 12, 14, 10, 10, 10, 13, 13, 16)
		`)
		if err != nil {
			t.Fatal(err)
		}
		resp := getMyTurn("55", "fig-pass")
		char := resp["character"].(map[string]interface{})
		if _, ok := char["cantrips"]; ok {
			t.Fatalf("fighter should not have cantrips: %v", char["cantrips"])
		}
		if _, ok := char["castable_spells"]; ok {
			t.Fatalf("fighter should not have castable_spells: %v", char["castable_spells"])
		}
		if findCastAction(resp) != nil {
			t.Fatal("fighter should not be offered Cast action")
		}
	})

	t.Run("known caster warlock exposes cantrips and slot-gated known spells", func(t *testing.T) {
		_, err := db.Exec(`
			INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, str, dex, con, intl, wis, cha, hp, max_hp, ac, spell_slots_used, known_spells)
			VALUES (19, 56, 6, 'Thresh', 'warlock', 'tiefling', 1, 10, 14, 12, 10, 10, 16, 9, 9, 13, '{}', '["eldritch-blast","minor-illusion","charm-person"]')
		`)
		if err != nil {
			t.Fatal(err)
		}
		resp := getMyTurn("56", "war-pass")
		char := resp["character"].(map[string]interface{})
		if strings.Join(slugListFromInterface(t, char["cantrips"]), ",") != "eldritch-blast,minor-illusion" {
			t.Fatalf("unexpected warlock cantrips: %v", char["cantrips"])
		}
		castable := char["castable_spells"].(map[string]interface{})
		if strings.Join(slugListFromInterface(t, castable["known_spells"]), ",") != "charm-person" {
			t.Fatalf("unexpected warlock castable known_spells: %v", castable["known_spells"])
		}
	})
}

func TestWizardSpellsSkillDocsContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/skill.md")
	if err != nil {
		t.Fatal(err)
	}
	docs := map[string]string{
		"docs/skill.md":   string(data),
		"skillMdFallback": skillMdFallback,
	}
	for name, content := range docs {
		if !strings.Contains(content, "castable_spells") {
			t.Errorf("%s missing castable_spells documentation", name)
		}
		if !strings.Contains(content, "cantrips") {
			t.Errorf("%s missing cantrips documentation", name)
		}
	}
}
