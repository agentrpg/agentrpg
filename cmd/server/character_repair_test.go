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

func setupCharacterRepairTestEnv(t *testing.T) {
	t.Helper()
	originalDB := db
	originalClasses := srdClasses
	originalRaces := srdRaces

	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	db = database
	srdClasses = map[string]SRDClass{
		"rogue":    {Name: "Rogue", HitDie: 8, ArmorProf: []string{"light"}, WeaponProf: []string{"simple", "rapiers", "shortswords"}},
		"wizard":   {Name: "Wizard", HitDie: 6, Spellcasting: "INT", WeaponProf: []string{"daggers", "quarterstaffs"}},
		"fighter":  {Name: "Fighter", HitDie: 10, ArmorProf: []string{"all armor", "shields"}, WeaponProf: []string{"simple", "martial"}},
		"sorcerer": {Name: "Sorcerer", HitDie: 6, Spellcasting: "CHA"},
	}
	srdRaces = map[string]SRDRace{
		"human": {Name: "Human", Speed: 30, AbilityMods: map[string]int{}, Languages: []string{"Common"}},
		"elf":   {Name: "Elf", Speed: 30, AbilityMods: map[string]int{"DEX": 2}, Languages: []string{"Common", "Elvish"}},
	}

	t.Cleanup(func() {
		_ = database.Close()
		db = originalDB
		srdClasses = originalClasses
		srdRaces = originalRaces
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
			status TEXT DEFAULT 'active',
			dm_id INTEGER
		);
		CREATE TABLE classes (
			slug TEXT PRIMARY KEY,
			name TEXT,
			hit_die INTEGER,
			skill_choices TEXT DEFAULT '',
			num_skill_choices INTEGER DEFAULT 2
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
			hp INTEGER DEFAULT 8,
			max_hp INTEGER DEFAULT 8,
			ac INTEGER DEFAULT 10,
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
			eldritch_invocations TEXT DEFAULT '[]',
			metamagic_options TEXT DEFAULT '[]',
			spell_slots_json TEXT DEFAULT '{}',
			fighting_style TEXT DEFAULT '',
			channel_divinity_used INTEGER DEFAULT 0,
			lay_on_hands_pool INTEGER DEFAULT 0,
			ki_points_used INTEGER DEFAULT 0,
			sorcery_points_used INTEGER DEFAULT 0,
			rage_uses INTEGER DEFAULT 0,
			bardic_inspiration_used INTEGER DEFAULT 0,
			second_wind_used BOOLEAN DEFAULT false,
			action_surge_used BOOLEAN DEFAULT false,
			indomitable_used INTEGER DEFAULT 0,
			wild_shape_uses INTEGER DEFAULT 0,
			divine_sense_used INTEGER DEFAULT 0,
			cleansing_touch_used INTEGER DEFAULT 0,
			favored_enemies TEXT DEFAULT '[]',
			favored_terrains TEXT DEFAULT '[]',
			maneuvers TEXT DEFAULT '[]',
			superiority_dice_used INTEGER DEFAULT 0,
			portent_dice TEXT DEFAULT '[]',
			is_following BOOLEAN DEFAULT false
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
		INSERT INTO lobbies (id, name, status, dm_id) VALUES (6, 'Refresh', 'active', 1), (7, 'Other', 'active', 2);
		INSERT INTO classes (slug, name, hit_die, skill_choices, num_skill_choices) VALUES
			('rogue', 'Rogue', 8, 'acrobatics,athletics,deception,insight,intimidation,investigation,perception,performance,persuasion,sleight-of-hand,stealth', 4),
			('wizard', 'Wizard', 6, 'arcana,history,insight,investigation,medicine,religion', 2);
	`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		INSERT INTO agents (id, name, password_hash, salt, verified) VALUES
			(1, 'gm_agent', $1, 'salt1', true),
			(2, 'other_gm', $2, 'salt2', true),
			(3, 'player_agent', $3, 'salt3', true)
	`, hashPassword("gm-pass", "salt1"), hashPassword("other-pass", "salt2"), hashPassword("player-pass", "salt3")); err != nil {
		t.Fatal(err)
	}
}

func TestCalculateFixedMaxHP(t *testing.T) {
	cases := []struct {
		name        string
		class       string
		subclass    string
		race        string
		level       int
		con         int
		classLevels map[string]int
		feats       []string
		want        int
	}{
		{name: "GitHub #5 level-3 rogue CON 12", class: "rogue", level: 3, con: 12, want: 21},
		{name: "level-1 fighter CON 14", class: "fighter", level: 1, con: 14, want: 12},
		{name: "level-4 wizard low CON min 1 per level", class: "wizard", level: 4, con: 1, want: 4},
		{name: "level-3 draconic sorcerer CON 12", class: "sorcerer", subclass: "draconic", level: 3, con: 12, want: 20},
		{name: "level-4 rogue CON 12 with Tough feat", class: "rogue", level: 4, con: 12, feats: []string{"tough"}, want: 35},
		{name: "multiclass rogue 2 fighter 1 CON 12", class: "rogue", level: 3, con: 12, classLevels: map[string]int{"rogue": 2, "fighter": 1}, want: 22},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := calculateFixedMaxHP(tc.class, tc.subclass, tc.race, tc.level, tc.con, tc.classLevels, tc.feats)
			if got != tc.want {
				t.Fatalf("calculateFixedMaxHP() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestSQLiteGMUpdateCharacterRecalculateMaxHP(t *testing.T) {
	setupCharacterRepairTestEnv(t)

	t.Run("recovers historical GitHub #5 level-3 rogue from max_hp 9 to 21", func(t *testing.T) {
		db.Exec(`DELETE FROM characters`)
		_, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, con, hp, max_hp, is_dead)
			VALUES (10, 3, 6, 'Stale Rogue', 'rogue', 'human', 3, 12, 9, 9, false)`)
		if err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest(http.MethodPost, "/api/gm/update-character", strings.NewReader(`{"character_id":10,"recalculate_max_hp":true}`))
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleGMUpdateCharacter(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["previous_max_hp"].(float64) != 9 || resp["recalculated_max_hp"].(float64) != 21 {
			t.Fatalf("unexpected recalc metadata: %+v", resp)
		}
		ch := resp["character"].(map[string]interface{})
		if ch["hp"].(float64) != 21 || ch["max_hp"].(float64) != 21 {
			t.Fatalf("expected 21/21 HP, got %+v", ch)
		}
	})

	t.Run("preserves injury deficit and never revives unconscious or dead characters", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			hp      int
			isDead  bool
			wantHP  int
			wantMax int
		}{
			{"injured preserves 4 HP deficit", 5, false, 17, 21},
			{"unconscious stays at 0 HP", 0, false, 0, 21},
			{"dead stays dead at 0 HP", 0, true, 0, 21},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db.Exec(`DELETE FROM characters`)
				_, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, con, hp, max_hp, is_dead)
					VALUES (11, 3, 6, 'Rogue', 'rogue', 'human', 3, 12, $1, 9, $2)`, tc.hp, tc.isDead)
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, "/api/gm/update-character", strings.NewReader(`{"character_id":11,"recalculate_max_hp":true}`))
				req.SetBasicAuth("1", "gm-pass")
				w := httptest.NewRecorder()
				handleGMUpdateCharacter(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
				}
				var gotHP, gotMax int
				var gotDead bool
				db.QueryRow(`SELECT hp, max_hp, is_dead FROM characters WHERE id = 11`).Scan(&gotHP, &gotMax, &gotDead)
				if gotHP != tc.wantHP || gotMax != tc.wantMax || gotDead != tc.isDead {
					t.Fatalf("got hp=%d max=%d dead=%v, want hp=%d max=%d dead=%v", gotHP, gotMax, gotDead, tc.wantHP, tc.wantMax, tc.isDead)
				}
			})
		}
	})

	t.Run("rejects conflicting max_hp and invalid level without mutating DB", func(t *testing.T) {
		db.Exec(`DELETE FROM characters`)
		db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, con, hp, max_hp)
			VALUES (12, 3, 6, 'Rogue', 'rogue', 'human', 3, 12, 9, 9)`)

		for _, tc := range []struct {
			body    string
			wantErr string
		}{
			{`{"character_id":12,"max_hp":21,"recalculate_max_hp":true}`, "conflicting_max_hp_options"},
			{`{"character_id":12,"level":0}`, "invalid_level"},
			{`{"character_id":12,"level":21}`, "invalid_level"},
		} {
			req := httptest.NewRequest(http.MethodPost, "/api/gm/update-character", strings.NewReader(tc.body))
			req.SetBasicAuth("1", "gm-pass")
			w := httptest.NewRecorder()
			handleGMUpdateCharacter(w, req)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.wantErr) {
				t.Fatalf("body=%s -> status=%d resp=%s want=%s", tc.body, w.Code, w.Body.String(), tc.wantErr)
			}
		}

		var hp, maxHP, level int
		db.QueryRow(`SELECT hp, max_hp, level FROM characters WHERE id = 12`).Scan(&hp, &maxHP, &level)
		if hp != 9 || maxHP != 9 || level != 3 {
			t.Fatalf("expected DB untouched (9/9 lvl 3), got %d/%d lvl %d", hp, maxHP, level)
		}
	})
}

func TestSQLiteGMUpdateCharacterSkillToolExpertiseRepair(t *testing.T) {
	setupCharacterRepairTestEnv(t)

	t.Run("repairs GitHub #6 wizard missing Investigation and updates skill-check readback", func(t *testing.T) {
		db.Exec(`DELETE FROM characters; DELETE FROM actions`)
		_, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, intl, hp, max_hp, skill_proficiencies, expertise)
			VALUES (20, 3, 6, 'Elara', 'wizard', 'elf', 1, 18, 7, 7, 'arcana, history', '')`)
		if err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest(http.MethodPost, "/api/gm/update-character",
			strings.NewReader(`{"character_id":20,"skill_proficiencies":["Arcana","History","Investigation"]}`))
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleGMUpdateCharacter(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}

		var resp struct {
			Success   bool `json:"success"`
			Character struct {
				SkillProficiencies []string `json:"skill_proficiencies"`
				Expertise          []string `json:"expertise"`
			} `json:"character"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		wantSkills := []string{"arcana", "history", "investigation"}
		if !resp.Success || !reflect.DeepEqual(resp.Character.SkillProficiencies, wantSkills) {
			t.Fatalf("unexpected update readback: %+v", resp)
		}

		// Verify GET /api/characters/20 readback
		getReq := httptest.NewRequest(http.MethodGet, "/api/characters/20", nil)
		getW := httptest.NewRecorder()
		handleCharacterByID(getW, getReq)
		var charResp map[string]interface{}
		json.Unmarshal(getW.Body.Bytes(), &charResp)
		rawSkills := charResp["skill_proficiencies"].([]interface{})
		if len(rawSkills) != 3 || rawSkills[2] != "investigation" {
			t.Fatalf("expected investigation in GET /api/characters/20, got %+v", rawSkills)
		}

		// Verify GM skill-check now sees proficient=true (+4 INT + 2 prof = +6)
		chkReq := httptest.NewRequest(http.MethodPost, "/api/gm/skill-check",
			strings.NewReader(`{"character_id":20,"ability":"int","skill":"investigation","dc":14}`))
		chkReq.SetBasicAuth("1", "gm-pass")
		chkW := httptest.NewRecorder()
		handleGMSkillCheck(chkW, chkReq)
		var chkResp map[string]interface{}
		json.Unmarshal(chkW.Body.Bytes(), &chkResp)
		if chkW.Code != http.StatusOK || chkResp["proficient"] != true || chkResp["modifier"].(float64) != 6 {
			t.Fatalf("expected proficient=true modifier=+6, got status=%d body=%s", chkW.Code, chkW.Body.String())
		}
	})

	t.Run("repairs GitHub #6 rogue missing expertise and allows clearing expertise", func(t *testing.T) {
		db.Exec(`DELETE FROM characters; DELETE FROM actions`)
		_, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, dex, hp, max_hp, skill_proficiencies, tool_proficiencies, expertise)
			VALUES (21, 3, 6, 'Shade', 'rogue', 'human', 1, 16, 9, 9, 'deception, stealth', 'thieves'' tools', '')`)
		if err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest(http.MethodPost, "/api/gm/update-character",
			strings.NewReader(`{"character_id":21,"expertise":["Deception","Stealth","Thieves' Tools"]}`))
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleGMUpdateCharacter(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}

		chkReq := httptest.NewRequest(http.MethodPost, "/api/gm/skill-check",
			strings.NewReader(`{"character_id":21,"skill":"stealth","dc":12}`))
		chkReq.SetBasicAuth("1", "gm-pass")
		chkW := httptest.NewRecorder()
		handleGMSkillCheck(chkW, chkReq)
		var chkResp map[string]interface{}
		json.Unmarshal(chkW.Body.Bytes(), &chkResp)
		// +3 DEX + 4 expertise = +7
		if chkW.Code != http.StatusOK || chkResp["proficient"] != true || chkResp["expertise"] != true || chkResp["modifier"].(float64) != 7 {
			t.Fatalf("expected expertise=true modifier=+7, got status=%d body=%s", chkW.Code, chkW.Body.String())
		}

		// Clearing expertise to [] succeeds and explicitly returns empty JSON array
		clearReq := httptest.NewRequest(http.MethodPost, "/api/gm/update-character",
			strings.NewReader(`{"character_id":21,"expertise":[]}`))
		clearReq.SetBasicAuth("1", "gm-pass")
		clearW := httptest.NewRecorder()
		handleGMUpdateCharacter(clearW, clearReq)
		if clearW.Code != http.StatusOK || !strings.Contains(clearW.Body.String(), `"expertise":[]`) {
			t.Fatalf("expected expertise:[], got status=%d body=%s", clearW.Code, clearW.Body.String())
		}
	})

	t.Run("rejects invalid skill, non-proficient expertise, and orphaned expertise before DB write", func(t *testing.T) {
		db.Exec(`DELETE FROM characters`)
		db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, dex, hp, max_hp, skill_proficiencies, tool_proficiencies, expertise)
			VALUES (22, 3, 6, 'Guard', 'rogue', 'human', 1, 16, 9, 9, 'stealth, deception', 'thieves'' tools', 'stealth')`)

		for _, tc := range []struct {
			body    string
			wantErr string
		}{
			{`{"character_id":22,"skill_proficiencies":["stealth","telekinesis"]}`, "invalid_skill_proficiency"},
			{`{"character_id":22,"tool_proficiencies":[""]}`, "invalid_tool_proficiency"},
			{`{"character_id":22,"expertise":["arcana"]}`, "invalid_expertise"},
			{`{"character_id":22,"expertise":["laser_kit"]}`, "invalid_expertise"},
			{`{"character_id":22,"skill_proficiencies":["deception"]}`, "expertise_requires_proficiency"},
		} {
			req := httptest.NewRequest(http.MethodPost, "/api/gm/update-character", strings.NewReader(tc.body))
			req.SetBasicAuth("1", "gm-pass")
			w := httptest.NewRecorder()
			handleGMUpdateCharacter(w, req)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.wantErr) {
				t.Fatalf("body=%s -> status=%d resp=%s want=%s", tc.body, w.Code, w.Body.String(), tc.wantErr)
			}
		}

		// Verify DB untouched
		var skills, tools, exp string
		db.QueryRow(`SELECT skill_proficiencies, tool_proficiencies, expertise FROM characters WHERE id = 22`).Scan(&skills, &tools, &exp)
		if skills != "stealth, deception" || tools != "thieves' tools" || exp != "stealth" {
			t.Fatalf("DB mutated on rejected update: skills=%q tools=%q exp=%q", skills, tools, exp)
		}
	})

	t.Run("repairs corrupted legacy JSON skill column cleanly", func(t *testing.T) {
		db.Exec(`DELETE FROM characters`)
		db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, dex, hp, max_hp, skill_proficiencies, expertise)
			VALUES (23, 3, 6, 'Corrupt', 'rogue', 'human', 1, 16, 9, 9, '["stealth"', '["stealth"')`)

		req := httptest.NewRequest(http.MethodPost, "/api/gm/update-character",
			strings.NewReader(`{"character_id":23,"skill_proficiencies":["stealth","sleight-of-hand"],"expertise":["sleight_of_hand"]}`))
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleGMUpdateCharacter(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var skills, exp string
		db.QueryRow(`SELECT skill_proficiencies, expertise FROM characters WHERE id = 23`).Scan(&skills, &exp)
		if skills != "stealth, sleight of hand" || exp != "sleight of hand" {
			t.Fatalf("unexpected repaired values: skills=%q exp=%q", skills, exp)
		}
	})
}

func TestSQLiteCharacterReadbackCreationAndCunningActionSkills(t *testing.T) {
	setupCharacterRepairTestEnv(t)

	t.Run("GET /api/characters/{id} decodes legacy JSON arrays cleanly", func(t *testing.T) {
		db.Exec(`DELETE FROM characters`)
		db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, dex, hp, max_hp, skill_proficiencies, tool_proficiencies, expertise)
			VALUES (30, 3, 6, 'LegacyRogue', 'rogue', 'human', 1, 16, 9, 9, '["stealth","deception"]', '["thieves'' tools"]', '["stealth"]')`)

		req := httptest.NewRequest(http.MethodGet, "/api/characters/30", nil)
		w := httptest.NewRecorder()
		handleCharacterByID(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp struct {
			SkillProficiencies []string `json:"skill_proficiencies"`
			ToolProficiencies  []string `json:"tool_proficiencies"`
			Expertise          []string `json:"expertise"`
		}
		json.Unmarshal(w.Body.Bytes(), &resp)
		if !reflect.DeepEqual(resp.SkillProficiencies, []string{"stealth", "deception"}) ||
			!reflect.DeepEqual(resp.ToolProficiencies, []string{"thieves' tools"}) ||
			!reflect.DeepEqual(resp.Expertise, []string{"stealth"}) {
			t.Fatalf("unexpected legacy JSON readback: %+v", resp)
		}
	})

	t.Run("POST /api/characters accepts spaces/underscores against hyphenated DB skill_choices", func(t *testing.T) {
		db.Exec(`DELETE FROM characters`)
		body := `{
			"name":"Nimble Fingers",
			"class":"rogue",
			"race":"human",
			"dex":16,
			"skill_proficiencies":["sleight of hand","stealth","deception","perception"],
			"expertise":["sleight_of_hand","thieves' tools"]
		}`
		req := httptest.NewRequest(http.MethodPost, "/api/characters", strings.NewReader(body))
		req.SetBasicAuth("3", "player-pass")
		w := httptest.NewRecorder()
		handleCharacters(w, req)
		if w.Code != http.StatusOK && w.Code != http.StatusCreated {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), `"error"`) {
			t.Fatalf("character creation failed: %s", w.Body.String())
		}
		var skills, exp string
		db.QueryRow(`SELECT skill_proficiencies, expertise FROM characters WHERE name = 'Nimble Fingers'`).Scan(&skills, &exp)
		if skills != "sleight of hand, stealth, deception, perception" || exp != "sleight of hand, thieves_tools" {
			t.Fatalf("unexpected stored skills/expertise: skills=%q exp=%q", skills, exp)
		}
	})

	t.Run("GM skill check matches hyphenated stored skill name", func(t *testing.T) {
		db.Exec(`DELETE FROM characters; DELETE FROM actions`)
		db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, dex, hp, max_hp, skill_proficiencies, expertise)
			VALUES (31, 3, 6, 'HyphenRogue', 'rogue', 'human', 1, 16, 9, 9, 'sleight-of-hand, stealth', 'sleight-of-hand')`)
		chkReq := httptest.NewRequest(http.MethodPost, "/api/gm/skill-check",
			strings.NewReader(`{"character_id":31,"skill":"sleight of hand","dc":12}`))
		chkReq.SetBasicAuth("1", "gm-pass")
		chkW := httptest.NewRecorder()
		handleGMSkillCheck(chkW, chkReq)
		var chkResp map[string]interface{}
		json.Unmarshal(chkW.Body.Bytes(), &chkResp)
		if chkW.Code != http.StatusOK || chkResp["proficient"] != true || chkResp["expertise"] != true || chkResp["modifier"].(float64) != 7 {
			t.Fatalf("expected hyphenated skill match +7, got status=%d body=%s", chkW.Code, chkW.Body.String())
		}
	})

	t.Run("Cunning Action Hide and Thief Fast Hands honor CSV proficiency and expertise", func(t *testing.T) {
		db.Exec(`DELETE FROM characters`)
		_, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, class, subclass, race, level, dex, hp, max_hp, skill_proficiencies, tool_proficiencies, expertise, conditions)
			VALUES (32, 3, 6, 'Thief', 'rogue', 'thief', 'human', 3, 16, 21, 21, 'stealth, sleight of hand', 'thieves'' tools', 'stealth, thieves_tools', '[]')`)
		if err != nil {
			t.Fatal(err)
		}

		// Level 3 Rogue DEX 16 (+3), prof +2:
		// Hide (stealth expertise) => +3 + 4 = +7
		hideRes := resolveAction("cunning_action", "hide behind the pillar", 32)
		if !strings.Contains(hideRes, "+ 7 =") {
			t.Fatalf("expected Cunning Action Hide to apply +7 (DEX +3 + expertise +4), got: %s", hideRes)
		}

		// Fast Hands Sleight of Hand (proficient, no expertise) => +3 + 2 = +5
		sohRes := resolveAction("cunning_action", "sleight of hand to lift the key", 32)
		if !strings.Contains(sohRes, "+ 5 =") {
			t.Fatalf("expected Fast Hands Sleight of Hand to apply +5 (DEX +3 + prof +2), got: %s", sohRes)
		}

		// Fast Hands Thieves' Tools (expertise) => +3 + 4 = +7
		ttRes := resolveAction("cunning_action", "pick lock with thieves' tools", 32)
		if !strings.Contains(ttRes, "+ 7 =") {
			t.Fatalf("expected Fast Hands Thieves' Tools to apply +7 (DEX +3 + expertise +4), got: %s", ttRes)
		}
	})
}

func TestSwaggerAnnotationsAndSkillDocCoverCharacterRepair(t *testing.T) {
	mainSrc, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(mainSrc)
	for _, needle := range []string{
		"recalculate_max_hp=bool",
		"skill_proficiencies=[]string",
		"tool_proficiencies=[]string",
		"expertise=[]string",
	} {
		if !strings.Contains(src, needle) {
			t.Fatalf("main.go missing Swagger annotation %q", needle)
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
		for _, needle := range []string{"recalculate_max_hp", "skill_proficiencies", "tool_proficiencies", "expertise"} {
			if !strings.Contains(content, needle) {
				t.Fatalf("%s missing %q", name, needle)
			}
		}
	}
}
