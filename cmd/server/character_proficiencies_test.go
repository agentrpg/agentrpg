package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestEffectiveArmorAndWeaponProficiencies(t *testing.T) {
	t.Run("legacy classes with empty stored columns", func(t *testing.T) {
		cases := []struct {
			name        string
			class       string
			subclass    string
			level       int
			classLevels map[string]int
			storedArmor string
			storedWeap  string
			wantArmor   []string
			wantWeap    []string
		}{
			{
				name:      "legacy fighter",
				class:     "fighter",
				level:     1,
				wantArmor: []string{"all armor", "shields"},
				wantWeap:  []string{"simple", "martial"},
			},
			{
				name:      "legacy paladin",
				class:     "Paladin",
				level:     3,
				wantArmor: []string{"all armor", "shields"},
				wantWeap:  []string{"simple", "martial"},
			},
			{
				name:      "legacy rogue",
				class:     "rogue",
				level:     1,
				wantArmor: []string{"light"},
				wantWeap:  []string{"simple", "hand crossbows", "longswords", "rapiers", "shortswords"},
			},
			{
				name:      "legacy wizard",
				class:     "wizard",
				level:     1,
				wantArmor: []string{},
				wantWeap:  []string{"daggers", "darts", "slings", "quarterstaffs", "light crossbows"},
			},
			{
				name:        "legacy life cleric with only subclass heavy stored",
				class:       "Cleric",
				subclass:    "life",
				level:       1,
				storedArmor: "heavy",
				wantArmor:   []string{"light", "medium", "shields", "heavy"},
				wantWeap:    []string{"simple"},
			},
			{
				name:        "multiclass wizard into fighter gains multiclass armor and weapons without heavy",
				class:       "wizard",
				level:       2,
				classLevels: map[string]int{"wizard": 1, "fighter": 1},
				wantArmor:   []string{"light", "medium", "shields"},
				wantWeap:    []string{"daggers", "darts", "slings", "quarterstaffs", "light crossbows", "simple", "martial"},
			},
			{
				name:        "legacy JSON stored override merges without duplicates",
				class:       "rogue",
				level:       2,
				storedArmor: `["light", "medium"]`,
				storedWeap:  `["rapiers", "scimitars"]`,
				wantArmor:   []string{"light", "medium"},
				wantWeap:    []string{"simple", "hand crossbows", "longswords", "rapiers", "shortswords", "scimitars"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				gotArmor := effectiveArmorProficiencies(tc.class, tc.subclass, tc.level, tc.classLevels, tc.storedArmor)
				gotWeap := effectiveWeaponProficiencies(tc.class, tc.classLevels, tc.storedWeap)
				if gotArmor == nil || !reflect.DeepEqual(gotArmor, tc.wantArmor) {
					t.Errorf("armor mismatch: got %#v, want %#v", gotArmor, tc.wantArmor)
				}
				if gotWeap == nil || !reflect.DeepEqual(gotWeap, tc.wantWeap) {
					t.Errorf("weapon mismatch: got %#v, want %#v", gotWeap, tc.wantWeap)
				}
			})
		}
	})
}

func TestWeaponAndArmorProficiencyMatching(t *testing.T) {
	withExtendedSRDWeapons(t)

	rogueProfs := strings.Join(srdClasses["rogue"].WeaponProf, ", ")
	for _, w := range []string{"dagger", "rapier", "Rapier", "shortsword", "longsword", "hand_crossbow", "crossbow-hand", "Hand Crossbow", "shortbow"} {
		if !isWeaponProficient(rogueProfs, w) {
			t.Errorf("expected rogue to be proficient with %q", w)
		}
	}
	for _, w := range []string{"battleaxe", "greatsword", "longbow"} {
		if isWeaponProficient(rogueProfs, w) {
			t.Errorf("did not expect rogue to be proficient with %q", w)
		}
	}

	wizardProfs := strings.Join(srdClasses["wizard"].WeaponProf, ", ")
	for _, w := range []string{"dagger", "dart", "sling", "quarterstaff", "light_crossbow", "crossbow-light", "Light Crossbow"} {
		if !isWeaponProficient(wizardProfs, w) {
			t.Errorf("expected wizard to be proficient with %q", w)
		}
	}
	for _, w := range []string{"rapier", "longsword", "battleaxe"} {
		if isWeaponProficient(wizardProfs, w) {
			t.Errorf("did not expect wizard to be proficient with %q", w)
		}
	}

	for _, profStr := range []string{"simple, martial", "simple weapons, martial weapons", `["simple","martial"]`} {
		for _, w := range []string{"battleaxe", "Battleaxe", "dagger", "longbow"} {
			if !isWeaponProficient(profStr, w) {
				t.Errorf("expected %q to grant proficiency with %q", profStr, w)
			}
		}
	}

	if !isArmorProficient("all armor, shields", "heavy") || !isArmorProficient("all armor, shields", "shield") {
		t.Errorf("expected all armor + shields to cover heavy and shield")
	}
	if isArmorProficient("all armor", "shield") {
		t.Errorf("all armor alone should not cover shield")
	}
	if !isArmorProficient(`["light","medium"]`, "medium armor") || isArmorProficient(`["light","medium"]`, "heavy") {
		t.Errorf("unexpected armor proficiency check for JSON light/medium")
	}
}

func TestSQLiteSRDLoadParsesWeaponCategoryAndType(t *testing.T) {
	originalDB := db
	originalWeapons := make(map[string]SRDWeapon, len(srdWeapons))
	for k, v := range srdWeapons {
		originalWeapons[k] = v
	}
	t.Cleanup(func() {
		db = originalDB
		srdWeapons = originalWeapons
	})

	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	db = database

	_, err = db.Exec(`
		CREATE TABLE weapons (
			slug TEXT PRIMARY KEY,
			name TEXT,
			type TEXT,
			damage TEXT,
			damage_type TEXT,
			properties TEXT
		);
		INSERT INTO weapons (slug, name, type, damage, damage_type, properties) VALUES
			('battleaxe', 'Battleaxe', 'martial melee', '1d8', 'slashing', 'Versatile (1d10)'),
			('dagger', 'Dagger', 'simple melee', '1d4', 'piercing', 'Finesse, Light, Thrown (20/60)'),
			('crossbow-light', 'Crossbow, light', 'simple ranged', '1d8', 'piercing', 'Ammunition (80/320), Loading, Two-Handed'),
			('crossbow-hand', 'Crossbow, hand', 'martial ranged', '1d6', 'piercing', 'Ammunition (30/120), Light, Loading'),
			('rapier', 'Rapier', 'martial melee', '1d8', 'piercing', 'Finesse'),
			('flail', 'Flail', 'martial melee', '1d8', 'bludgeoning', '');
	`)
	if err != nil {
		t.Fatal(err)
	}

	// Reload twice to confirm idempotency.
	loadSRDFromDB()
	loadSRDFromDB()

	checks := []struct {
		slug     string
		wantCat  string
		wantType string
	}{
		{"battleaxe", "martial", "melee"},
		{"dagger", "simple", "melee"},
		{"crossbow-light", "simple", "ranged"},
		{"crossbow-hand", "martial", "ranged"},
		{"rapier", "martial", "melee"},
		{"flail", "martial", "melee"},
	}
	for _, tc := range checks {
		w, ok := srdWeapons[tc.slug]
		if !ok {
			t.Fatalf("missing weapon %q after loadSRDFromDB", tc.slug)
		}
		if w.Category != tc.wantCat || w.Type != tc.wantType {
			t.Errorf("%s: got Category=%q Type=%q, want Category=%q Type=%q", tc.slug, w.Category, w.Type, tc.wantCat, tc.wantType)
		}
	}
	if len(srdWeapons["flail"].Properties) != 0 {
		t.Errorf("expected empty Properties slice for flail, got %#v", srdWeapons["flail"].Properties)
	}
	if !isWeaponProficient("simple, martial", "battleaxe") {
		t.Errorf("expected simple, martial to match DB-loaded battleaxe")
	}
	if !isWeaponProficient("daggers, darts, slings, quarterstaffs, light crossbows", "crossbow-light") {
		t.Errorf("expected wizard proficiencies to match DB-loaded crossbow-light")
	}
}

func setupEffectiveProficiencyTestDB(t *testing.T) {
	t.Helper()
	origDB := db
	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db = database
	t.Cleanup(func() {
		database.Close()
		db = origDB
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
			status TEXT DEFAULT 'active'
		);
		CREATE TABLE combat_state (
			lobby_id INTEGER PRIMARY KEY,
			turn_order TEXT DEFAULT '[]',
			current_turn INTEGER DEFAULT 0,
			round INTEGER DEFAULT 1
		);
		CREATE TABLE armor (
			slug TEXT PRIMARY KEY,
			name TEXT,
			type TEXT,
			ac INTEGER,
			stealth_disadvantage BOOLEAN DEFAULT false,
			str_req INTEGER DEFAULT 0
		);
		CREATE TABLE weapons (
			slug TEXT PRIMARY KEY,
			name TEXT,
			type TEXT,
			damage TEXT,
			damage_type TEXT,
			properties TEXT
		);
		CREATE TABLE characters (
			id INTEGER PRIMARY KEY,
			agent_id INTEGER,
			lobby_id INTEGER,
			name TEXT,
			class TEXT,
			race TEXT,
			background TEXT DEFAULT '',
			subclass TEXT DEFAULT '',
			level INTEGER DEFAULT 1,
			hp INTEGER DEFAULT 10,
			max_hp INTEGER DEFAULT 10,
			ac INTEGER DEFAULT 10,
			str INTEGER DEFAULT 10,
			dex INTEGER DEFAULT 10,
			con INTEGER DEFAULT 10,
			intl INTEGER DEFAULT 10,
			wis INTEGER DEFAULT 10,
			cha INTEGER DEFAULT 10,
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
			gold INTEGER DEFAULT 0,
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
			weapon_proficiencies TEXT,
			armor_proficiencies TEXT,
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
			feats TEXT DEFAULT '[]',
			subclass_choices TEXT DEFAULT '{}',
			pact_boon TEXT,
			fighting_style TEXT DEFAULT '',
			sneak_attack_used BOOLEAN DEFAULT false,
			action_used BOOLEAN DEFAULT false,
			bonus_action_used BOOLEAN DEFAULT false,
			reaction_used BOOLEAN DEFAULT false,
			movement_remaining INTEGER DEFAULT 30,
			wild_shape_active BOOLEAN DEFAULT false,
			sacred_weapon_active BOOLEAN DEFAULT false,
			rage_active BOOLEAN DEFAULT false
		);
		CREATE TABLE character_items (
			character_id INTEGER,
			name TEXT,
			quantity INTEGER DEFAULT 1
		);
		CREATE TABLE character_training (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			character_id INTEGER,
			proficiency_type TEXT,
			proficiency_name TEXT,
			days_completed INTEGER DEFAULT 0,
			days_required INTEGER DEFAULT 250,
			completed BOOLEAN DEFAULT false
		);
		CREATE TABLE character_mounts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			character_id INTEGER,
			mount_name TEXT,
			mount_type TEXT,
			mount_hp INTEGER,
			mount_max_hp INTEGER,
			mount_ac INTEGER,
			mount_speed INTEGER,
			is_mounted BOOLEAN DEFAULT false,
			control_type TEXT DEFAULT 'controlled'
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
		INSERT INTO agents (id, name, email, password_hash, salt, verified) VALUES
			(1, 'dm', 'dm@example.com', $1, 's1', true),
			(2, 'paladin_agent', 'paladin@example.com', $2, 's2', true),
			(3, 'wizard_agent', 'wizard@example.com', $3, 's3', true),
			(4, 'rogue_agent', 'rogue@example.com', $4, 's4', true),
			(5, 'fighter_agent', 'fighter@example.com', $5, 's5', true);
		INSERT INTO lobbies (id, name, setting, dm_id, status) VALUES
			(6, 'Test Table', 'Stone keep', 1, 'active');
		INSERT INTO armor (slug, name, type, ac, stealth_disadvantage, str_req) VALUES
			('chain-mail', 'Chain Mail', 'heavy', 16, true, 13),
			('leather-armor', 'Leather Armor', 'light', 11, false, 0);
		INSERT INTO weapons (slug, name, type, damage, damage_type, properties) VALUES
			('battleaxe', 'Battleaxe', 'martial melee', '1d8', 'slashing', 'Versatile (1d10)'),
			('rapier', 'Rapier', 'martial melee', '1d8', 'piercing', 'Finesse'),
			('dagger', 'Dagger', 'simple melee', '1d4', 'piercing', 'Finesse, Light');
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, subclass, level, hp, max_hp, ac, str, dex, con, intl, wis, cha, weapon_proficiencies, armor_proficiencies, equipped_armor, equipped_shield, inventory, known_spells, prepared_spells) VALUES
			(10, 2, 6, 'Sir Aldric', 'paladin', 'human', '', 2, 18, 18, 18, 16, 10, 14, 10, 12, 14, '', NULL, 'chain-mail', true, '[{"name":"Chain Mail"},{"name":"Shield"}]', '["bless"]', '["bless"]'),
			(11, 3, 6, 'Ilex Legacy', 'wizard', 'elf', '', 1, 7, 7, 16, 8, 14, 12, 16, 12, 10, '', '', 'chain-mail', false, '[{"name":"Dagger"}]', '["fire-bolt"]', '["fire-bolt"]'),
			(12, 4, 6, 'Mira Legacy', 'rogue', 'halfling', '', 1, 9, 9, 14, 10, 16, 12, 12, 12, 10, '', '', 'leather-armor', false, '[{"name":"Rapier"},{"name":"Dagger"}]', '[]', '[]'),
			(13, 5, 6, 'Bramble Legacy', 'fighter', 'dwarf', '', 1, 13, 13, 16, 16, 12, 14, 10, 12, 10, '', '', NULL, false, '[{"name":"Battleaxe"}]', '[]', '[]'),
			(14, 1, 6, 'Fable Legacy', 'Cleric', 'Unicorn', 'life', 1, 8, 8, 10, 10, 10, 10, 10, 14, 12, '', 'heavy', NULL, false, '[]', '[]', '[]');
	`, hashPassword("dm-pass", "s1"), hashPassword("pal-pass", "s2"), hashPassword("wiz-pass", "s3"), hashPassword("rog-pass", "s4"), hashPassword("fit-pass", "s5"))
	if err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteCharacterReadbackExposesEffectiveProficiencies(t *testing.T) {
	setupEffectiveProficiencyTestDB(t)

	cases := []struct {
		id        string
		wantArmor []string
		wantWeap  []string
	}{
		{"10", []string{"all armor", "shields"}, []string{"simple", "martial"}},
		{"11", []string{}, []string{"daggers", "darts", "slings", "quarterstaffs", "light crossbows"}},
		{"12", []string{"light"}, []string{"simple", "hand crossbows", "longswords", "rapiers", "shortswords"}},
		{"13", []string{"all armor", "shields"}, []string{"simple", "martial"}},
		{"14", []string{"light", "medium", "shields", "heavy"}, []string{"simple"}},
	}

	for _, tc := range cases {
		t.Run("char_"+tc.id, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/characters/"+tc.id, nil)
			w := httptest.NewRecorder()
			handleCharacterByID(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			var resp struct {
				Armor   []string `json:"armor_proficiencies"`
				Weapons []string `json:"weapon_proficiencies"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
			}
			if resp.Armor == nil || !reflect.DeepEqual(resp.Armor, tc.wantArmor) {
				t.Errorf("armor_proficiencies got %#v, want %#v", resp.Armor, tc.wantArmor)
			}
			if resp.Weapons == nil || !reflect.DeepEqual(resp.Weapons, tc.wantWeap) {
				t.Errorf("weapon_proficiencies got %#v, want %#v", resp.Weapons, tc.wantWeap)
			}
		})
	}

	// Reading character sheets must never mutate stored DB columns.
	var storedArmor sql.NullString
	var storedWeap string
	if err := db.QueryRow("SELECT armor_proficiencies, COALESCE(weapon_proficiencies, '') FROM characters WHERE id = 10").Scan(&storedArmor, &storedWeap); err != nil {
		t.Fatal(err)
	}
	if storedArmor.Valid || storedWeap != "" {
		t.Fatalf("expected GET /api/characters/10 not to mutate stored proficiencies, got armor=%v weap=%q", storedArmor, storedWeap)
	}
}

func TestSQLiteLegacyPaladinArmorSpellcastingAndEquip(t *testing.T) {
	setupEffectiveProficiencyTestDB(t)
	withExtendedSRDWeapons(t)

	origSpells := srdSpellsMemory
	srdSpellsMemory = map[string]SRDSpell{
		"bless": {
			Name:        "Bless",
			Level:       1,
			School:      "Enchantment",
			CastingTime: "1 action",
			Description: "You bless up to three creatures of your choice within range.",
		},
		"fire-bolt": {
			Name:        "Fire Bolt",
			Level:       0,
			School:      "Evocation",
			CastingTime: "1 action",
			DamageDice:  "1d10",
			DamageType:  "fire",
			Description: "You hurl a mote of fire at a creature or object within range.",
		},
	}
	t.Cleanup(func() { srdSpellsMemory = origSpells })

	// Issue #8 exact repro: legacy Paladin with NULL stored armor_proficiencies
	// wearing chain mail + shield is proficient and can cast spells.
	if isWearingNonProficientArmor(10) {
		t.Fatalf("legacy paladin wearing chain-mail + shield should be proficient")
	}
	palResult := resolveAction("cast", "I cast bless on my allies", 10, "bless")
	if strings.Contains(palResult, "not proficient") {
		t.Fatalf("legacy paladin spellcasting should not be refused for armor proficiency: %q", palResult)
	}

	// Legacy Wizard wearing chain mail is STILL blocked by PHB p144.
	if !isWearingNonProficientArmor(11) {
		t.Fatalf("legacy wizard wearing chain-mail should trigger non-proficient armor penalty")
	}
	wizResult := resolveAction("cast", "I cast fire bolt", 11, "fire-bolt")
	if !strings.Contains(wizResult, "Cannot cast spells while wearing armor you are not proficient with") {
		t.Fatalf("expected wizard spellcasting refusal in heavy armor, got %q", wizResult)
	}

	// Equipping armor & shield on legacy Paladin (NULL stored armor_proficiencies) succeeds without proficiency warnings.
	req := httptest.NewRequest(http.MethodPost, "/api/characters/equip-armor", strings.NewReader(`{"character_id":10,"armor":"chain-mail","shield":true}`))
	req.SetBasicAuth("paladin@example.com", "pal-pass")
	w := httptest.NewRecorder()
	handleCharacterEquipArmor(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("paladin equip-armor status=%d body=%s", w.Code, w.Body.String())
	}
	var equipResp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &equipResp); err != nil {
		t.Fatal(err)
	}
	if warnings, ok := equipResp["warnings"].([]interface{}); ok {
		for _, warn := range warnings {
			if strings.Contains(warn.(string), "not_proficient") {
				t.Fatalf("unexpected proficiency warning for paladin: %#v", warnings)
			}
		}
	}

	// Equipping rapier on legacy Rogue (empty stored weapon_proficiencies) emits no proficiency warning.
	req = httptest.NewRequest(http.MethodPost, "/api/characters/equip-weapon", strings.NewReader(`{"character_id":12,"weapon":"Rapier","slot":"main_hand"}`))
	req.SetBasicAuth("rogue@example.com", "rog-pass")
	w = httptest.NewRecorder()
	handleCharacterEquipWeapon(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("rogue equip-weapon status=%d body=%s", w.Code, w.Body.String())
	}
	var weapResp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &weapResp); err != nil {
		t.Fatal(err)
	}
	if warnings, ok := weapResp["warnings"].([]interface{}); ok {
		for _, warn := range warnings {
			if strings.Contains(warn.(string), "not_proficient") {
				t.Fatalf("unexpected weapon proficiency warning for rogue rapier: %#v", warnings)
			}
		}
	}

	// Legacy Fighter (STR 16 => +3, level 1 prof => +2, total +5) with empty stored
	// weapon_proficiencies attacking with battleaxe gets +5 (roll 10 => 15 to hit).
	stubCombatRolls(t, 10, 6)
	resFighter, _, err := resolveAttackAction(13, 6, "I swing my battleaxe", nil, "battleaxe", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resFighter, "15 to hit") {
		t.Fatalf("expected legacy fighter battleaxe attack to include +2 proficiency (15 to hit), got %q", resFighter)
	}

	// Legacy Rogue (DEX 16 => +3, level 1 prof => +2, total +5) attacking with rapier gets +5 (roll 10 => 15 to hit).
	resRogue, _, err := resolveAttackAction(12, 6, "I thrust my rapier", nil, "rapier", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resRogue, "15 to hit") {
		t.Fatalf("expected legacy rogue rapier attack to include +2 proficiency (15 to hit), got %q", resRogue)
	}

	// Legacy Wizard (STR 8 => -1, NOT proficient in battleaxe) gets -1 (roll 10 => 9 to hit).
	resWizard, _, err := resolveAttackAction(11, 6, "I swing a battleaxe", nil, "battleaxe", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resWizard, "9 to hit") {
		t.Fatalf("expected legacy wizard battleaxe attack to omit proficiency (9 to hit), got %q", resWizard)
	}
}
