package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func setupCastValidationTestEnv(t *testing.T) {
	t.Helper()
	setupWizardSpellsTestEnv(t)

	// Enrich test spells with realistic descriptions, duration, and bonus-action/non-ritual examples.
	srdSpellsMemory["mage-hand"] = SRDSpell{
		Name:        "Mage Hand",
		Level:       0,
		School:      "conjuration",
		CastingTime: "1 action",
		Components:  "V, S",
		Description: "A spectral, floating hand appears at a point you choose within range.",
	}
	srdSpellsMemory["fire-bolt"] = SRDSpell{
		Name:        "Fire Bolt",
		Level:       0,
		School:      "evocation",
		CastingTime: "1 action",
		Components:  "V, S",
		DamageDice:  "1d10",
		DamageType:  "fire",
		Description: "You hurl a mote of fire at a creature or object within range.",
	}
	srdSpellsMemory["detect-magic"] = SRDSpell{
		Name:        "Detect Magic",
		Level:       1,
		School:      "divination",
		CastingTime: "1 action",
		Duration:    "Concentration, up to 10 minutes",
		Components:  "V, S",
		IsRitual:    true,
		Description: "For the duration, you sense the presence of magic within 30 feet of you.",
	}
	srdSpellsMemory["magic-missile"] = SRDSpell{
		Name:        "Magic Missile",
		Level:       1,
		School:      "evocation",
		CastingTime: "1 action",
		Components:  "V, S",
		DamageDice:  "3d4+3",
		DamageType:  "force",
		Description: "You create three glowing darts of magical force.",
	}
	srdSpellsMemory["healing-word"] = SRDSpell{
		Name:        "Healing Word",
		Level:       1,
		School:      "evocation",
		CastingTime: "1 bonus action",
		Components:  "V",
		Healing:     "1d4",
		Description: "A creature of your choice that you can see within range regains hit points.",
	}
	srdSpellsMemory["spiritual-weapon"] = SRDSpell{
		Name:        "Spiritual Weapon",
		Level:       2,
		School:      "evocation",
		CastingTime: "1 bonus action",
		Components:  "V, S",
		DamageDice:  "1d8",
		DamageType:  "force",
		Description: "You create a floating, spectral weapon within range.",
	}

	// Create spells and armor tables for DB parity checks as well.
	_, err := db.Exec(`
		CREATE TABLE spells (
			slug TEXT PRIMARY KEY,
			is_ritual BOOLEAN DEFAULT false
		);
		INSERT INTO spells (slug, is_ritual) VALUES
			('mage-hand', false),
			('fire-bolt', false),
			('detect-magic', true),
			('magic-missile', false),
			('healing-word', false),
			('spiritual-weapon', false);
		CREATE TABLE armor (
			slug TEXT PRIMARY KEY,
			ac INTEGER NOT NULL,
			type TEXT NOT NULL,
			stealth_disadvantage BOOLEAN DEFAULT false,
			str_req INTEGER DEFAULT 0
		);
		INSERT INTO armor (slug, ac, type, stealth_disadvantage, str_req) VALUES
			('chain-mail', 16, 'heavy', true, 13);
	`)
	if err != nil {
		t.Fatal(err)
	}
}

func postCastAction(t *testing.T, user, pass, body string) (*httptest.ResponseRecorder, map[string]interface{}) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(body))
	req.SetBasicAuth(user, pass)
	w := httptest.NewRecorder()
	handleAction(w, req)

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode /api/action response (status %d, body %q): %v", w.Code, w.Body.String(), err)
	}
	return w, resp
}

func countCastActionsForChar(t *testing.T, charID int) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE character_id = $1 AND action_type = 'cast'`, charID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func getMyTurnIsTurn(t *testing.T, user, pass string) bool {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/my-turn", nil)
	req.SetBasicAuth(user, pass)
	w := httptest.NewRecorder()
	handleMyTurn(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/my-turn status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	isTurn, _ := resp["is_my_turn"].(bool)
	return isTurn
}

func TestSQLiteCastMageHandWithRitualMentionInProseSucceeds(t *testing.T) {
	setupCastValidationTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, intl, hp, max_hp, ac, spell_slots_used, known_spells, prepared_spells)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 16, 7, 7, 13, '{"1": 2}', '[]', '[]');
		INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, NULL, 'narration', 'The brass tuning-case hums on the quay.', '', '2026-12-21T16:00:00Z');
	`)
	if err != nil {
		t.Fatal(err)
	}

	// Exact FR #88 reproduction: casting Mage Hand while prose mentions a future Detect Magic ritual.
	desc := "I weave a cautious Mage Hand to steady the chart. Once we're under way, I can cast Detect Magic as a ritual over the casing."
	body := `{"action":"cast","spell_slug":"mage-hand","description":"` + desc + `"}`
	w, resp := postCastAction(t, "goated_ilex", "ilex-pass", body)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
	}
	if resp["success"] != true {
		t.Fatalf("expected success=true, got %#v", resp)
	}
	if resp["spell_slug"] != "mage-hand" {
		t.Fatalf("expected spell_slug=mage-hand, got %#v", resp["spell_slug"])
	}
	if _, hasRitual := resp["as_ritual"]; hasRitual {
		t.Fatalf("did not expect as_ritual on non-ritual cast without explicit flag, got %#v", resp["as_ritual"])
	}
	result, _ := resp["result"].(string)
	if !strings.Contains(result, "Cast Mage Hand!") {
		t.Fatalf("expected Cast Mage Hand!, got %q", result)
	}
	if countCastActionsForChar(t, 34) != 1 {
		t.Fatalf("expected 1 cast action recorded")
	}
}

func TestSQLiteCastExplicitAsRitualValidationAndBehavior(t *testing.T) {
	setupCastValidationTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, intl, hp, max_hp, ac, spell_slots_used, known_spells, prepared_spells)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 16, 7, 7, 13, '{"1": 2}', '[]', '[]');
		INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, NULL, 'narration', 'Harbor-Swift glides past Relay Buoy 4.', '', '2026-12-21T20:00:00Z');
	`)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("explicit as_ritual true on cantrip fails 400 without consuming exploration turn", func(t *testing.T) {
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"mage-hand","as_ritual":true,"description":"Try Mage Hand as ritual"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d body=%s", w.Code, w.Body.String())
		}
		if resp["success"] != false || resp["error"] != "spell_cannot_be_ritual" || resp["spell_slug"] != "mage-hand" {
			t.Fatalf("unexpected error payload: %#v", resp)
		}
		if countCastActionsForChar(t, 34) != 0 {
			t.Fatalf("expected 0 actions recorded on rejected ritual cantrip")
		}
		if !getMyTurnIsTurn(t, "goated_ilex", "ilex-pass") {
			t.Fatalf("expected is_my_turn=true after rejected ritual cast")
		}
	})

	t.Run("explicit as_ritual true on non-ritual leveled spell fails 400 without consuming turn", func(t *testing.T) {
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"magic-missile","as_ritual":true,"description":"Try Magic Missile as ritual"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d body=%s", w.Code, w.Body.String())
		}
		if resp["success"] != false || resp["error"] != "spell_cannot_be_ritual" || resp["spell_slug"] != "magic-missile" {
			t.Fatalf("unexpected error payload: %#v", resp)
		}
		if countCastActionsForChar(t, 34) != 0 {
			t.Fatalf("expected 0 actions recorded on rejected ritual spell")
		}
	})

	t.Run("conflicting as_ritual and ritual fields fail 400 without consuming turn", func(t *testing.T) {
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"detect-magic","as_ritual":true,"ritual":false,"description":"Scan casing"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d body=%s", w.Code, w.Body.String())
		}
		if resp["success"] != false || resp["error"] != "conflicting_ritual_options" {
			t.Fatalf("unexpected error payload: %#v", resp)
		}
		if countCastActionsForChar(t, 34) != 0 {
			t.Fatalf("expected 0 actions recorded")
		}
	})

	t.Run("malformed as_ritual type fails 400 invalid_json without consuming turn", func(t *testing.T) {
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"detect-magic","as_ritual":"yes","description":"Scan casing"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d body=%s", w.Code, w.Body.String())
		}
		if resp["success"] != false || resp["error"] != "invalid_json" {
			t.Fatalf("unexpected error payload: %#v", resp)
		}
		if countCastActionsForChar(t, 34) != 0 {
			t.Fatalf("expected 0 actions recorded")
		}
	})

	t.Run("explicit as_ritual true on detect-magic out of combat succeeds with 0 slots and sets concentration", func(t *testing.T) {
		desc := "I trace silent silver arcs above the tuning-case to inspect its aura."
		body := `{"action":"cast","spell_slug":"detect-magic","as_ritual":true,"description":"` + desc + `"}`
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass", body)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
		}
		if resp["success"] != true || resp["as_ritual"] != true || resp["spell_slug"] != "detect-magic" {
			t.Fatalf("unexpected ritual cast response: %#v", resp)
		}
		result, _ := resp["result"].(string)
		if !strings.HasPrefix(result, "Ritual casting Detect Magic (takes 10 extra minutes, no spell slot used).") {
			t.Fatalf("unexpected ritual cast result: %q", result)
		}

		var concentrating, slotsUsed string
		if err := db.QueryRow(`SELECT COALESCE(concentrating_on, ''), COALESCE(spell_slots_used, '{}') FROM characters WHERE id = 34`).Scan(&concentrating, &slotsUsed); err != nil {
			t.Fatal(err)
		}
		if concentrating != "Detect Magic" {
			t.Fatalf("expected concentrating_on='Detect Magic', got %q", concentrating)
		}
		if slotsUsed != `{"1": 2}` {
			t.Fatalf("expected spell_slots_used unchanged, got %q", slotsUsed)
		}

		// Replay echoes as_ritual: true.
		w2, resp2 := postCastAction(t, "goated_ilex", "ilex-pass", body)
		if w2.Code != http.StatusOK || resp2["already_recorded"] != true || resp2["as_ritual"] != true || resp2["spell_slug"] != "detect-magic" {
			t.Fatalf("unexpected replay response: status=%d resp=%#v", w2.Code, resp2)
		}
	})
}

func TestSQLiteCastRitualAliasFalseOverrideAndWholeWordMatching(t *testing.T) {
	setupCastValidationTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, intl, hp, max_hp, ac, spell_slots_used, known_spells, prepared_spells)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 3, 16, 17, 17, 13, '{}', '[]', '[]');
	`)
	if err != nil {
		t.Fatal(err)
	}

	nextBeat := func() {
		t.Helper()
		if _, err := db.Exec(`DELETE FROM actions WHERE lobby_id = 6`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
			VALUES (6, NULL, 'narration', 'New exploration beat.', '', '2026-12-21T20:00:00Z')`); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("explicit as_ritual false overrides ritual word in prose and spends slot", func(t *testing.T) {
		nextBeat()
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"detect-magic","as_ritual":false,"description":"I quickly scan the ritual altar before the guards arrive."}`)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
		}
		if resp["as_ritual"] != false {
			t.Fatalf("expected as_ritual=false echoed, got %#v", resp["as_ritual"])
		}
		if result, _ := resp["result"].(string); !strings.HasPrefix(result, "Cast Detect Magic!") {
			t.Fatalf("expected normal cast result, got %q", result)
		}
		var slotsUsed string
		db.QueryRow(`SELECT spell_slots_used FROM characters WHERE id = 34`).Scan(&slotsUsed)
		if !strings.Contains(slotsUsed, `"1":1`) {
			t.Fatalf("expected 1 level-1 slot spent, got %q", slotsUsed)
		}
	})

	t.Run("word spiritual does not false-match ritual on detect-magic", func(t *testing.T) {
		nextBeat()
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"detect-magic","description":"I sense a spiritual presence near the vault."}`)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
		}
		if result, _ := resp["result"].(string); !strings.HasPrefix(result, "Cast Detect Magic!") {
			t.Fatalf("spiritual should not trigger ritual cast, got %q", result)
		}
	})

	t.Run("spiritual-weapon with spiritual in prose casts normally", func(t *testing.T) {
		nextBeat()
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"spiritual-weapon","description":"I conjure a spiritual weapon beside the grate."}`)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
		}
		if result, _ := resp["result"].(string); !strings.HasPrefix(result, "Cast Spiritual Weapon!") {
			t.Fatalf("expected normal Spiritual Weapon cast, got %q", result)
		}
	})

	t.Run("legacy prose ritual cast still works out of combat for ritual-tagged spell", func(t *testing.T) {
		nextBeat()
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"detect-magic","description":"I cast Detect Magic as a ritual while the launch glides past."}`)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
		}
		if resp["as_ritual"] != true {
			t.Fatalf("expected as_ritual=true, got %#v", resp)
		}
		if result, _ := resp["result"].(string); !strings.HasPrefix(result, "Ritual casting Detect Magic") {
			t.Fatalf("expected Ritual casting Detect Magic, got %q", result)
		}
	})

	t.Run("optional ritual alias true works out of combat", func(t *testing.T) {
		nextBeat()
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"detect-magic","ritual":true,"description":"I inspect the sluice glyphs."}`)
		if w.Code != http.StatusOK || resp["as_ritual"] != true {
			t.Fatalf("expected 200 with as_ritual=true, got %d %#v", w.Code, resp)
		}
	})
}

func TestSQLiteInvalidCastsDoNotConsumeCombatOrExplorationTurnOrMutateState(t *testing.T) {
	setupCastValidationTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, intl, cha, hp, max_hp, ac, conditions, spell_slots_used, known_spells, prepared_spells, action_used, bonus_action_used, bonus_action_spell_cast, class_resources)
		VALUES
			(34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 16, 10, 7, 7, 13, '["sanctuary","dodging"]', '{"1": 2}', '[]', '[]', false, false, false, '{}');
		INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active)
		VALUES (6, 1, 0, '[{"id":34,"name":"Ilex Vale 5616","initiative":15}]', true);
	`)
	if err != nil {
		t.Fatal(err)
	}

	assertUnchanged := func(t *testing.T, label string) {
		t.Helper()
		var actionUsed, bonusActionUsed, bonusSpellCast bool
		var conds, slotsUsed string
		if err := db.QueryRow(`SELECT action_used, bonus_action_used, bonus_action_spell_cast, conditions, spell_slots_used FROM characters WHERE id = 34`).
			Scan(&actionUsed, &bonusActionUsed, &bonusSpellCast, &conds, &slotsUsed); err != nil {
			t.Fatal(err)
		}
		if actionUsed || bonusActionUsed || bonusSpellCast {
			t.Fatalf("%s: expected resources untouched, got action_used=%v bonus_action_used=%v bonus_action_spell_cast=%v", label, actionUsed, bonusActionUsed, bonusSpellCast)
		}
		if !strings.Contains(conds, "sanctuary") || !strings.Contains(conds, "dodging") {
			t.Fatalf("%s: expected sanctuary and dodging preserved, got %s", label, conds)
		}
		if slotsUsed != `{"1": 2}` {
			t.Fatalf("%s: expected spell_slots_used unchanged, got %s", label, slotsUsed)
		}
		if countCastActionsForChar(t, 34) != 0 {
			t.Fatalf("%s: expected 0 cast actions recorded", label)
		}
	}

	t.Run("ritual cast in combat returns 409 without consuming combat action", func(t *testing.T) {
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"detect-magic","as_ritual":true,"description":"Try ritual in combat"}`)
		if w.Code != http.StatusConflict || resp["success"] != false || resp["error"] != "ritual_not_allowed_in_combat" {
			t.Fatalf("expected 409 ritual_not_allowed_in_combat, got %d %#v", w.Code, resp)
		}
		assertUnchanged(t, "ritual in combat")
	})

	t.Run("no spell slots on offensive spell returns 409 without consuming action or stripping sanctuary", func(t *testing.T) {
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"magic-missile","description":"Fire magic missile"}`)
		if w.Code != http.StatusConflict || resp["success"] != false || resp["error"] != "no_spell_slots" {
			t.Fatalf("expected 409 no_spell_slots, got %d %#v", w.Code, resp)
		}
		assertUnchanged(t, "no spell slots")
	})

	t.Run("no spell slots on bonus-action spell does not set bonus_action_spell_cast", func(t *testing.T) {
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"healing-word","description":"Heal ally"}`)
		if w.Code != http.StatusConflict || resp["success"] != false || resp["error"] != "no_spell_slots" {
			t.Fatalf("expected 409 no_spell_slots, got %d %#v", w.Code, resp)
		}
		assertUnchanged(t, "bonus action spell with 0 slots")
	})

	t.Run("invalid upcast level returns 400 without consuming action", func(t *testing.T) {
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"magic-missile","description":"Cast magic missile at level 10"}`)
		if w.Code != http.StatusBadRequest || resp["success"] != false || resp["error"] != "invalid_slot_level" {
			t.Fatalf("expected 400 invalid_slot_level, got %d %#v", w.Code, resp)
		}
		assertUnchanged(t, "invalid upcast level")
	})

	t.Run("silenced caster fails verbal component check 400 without consuming action", func(t *testing.T) {
		if _, err := db.Exec(`UPDATE characters SET conditions = '["sanctuary","dodging","silenced"]' WHERE id = 34`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			db.Exec(`UPDATE characters SET conditions = '["sanctuary","dodging"]' WHERE id = 34`)
		})
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"fire-bolt","description":"Hurl fire bolt"}`)
		if w.Code != http.StatusBadRequest || resp["success"] != false || resp["error"] != "spell_component_missing" {
			t.Fatalf("expected 400 spell_component_missing, got %d %#v", w.Code, resp)
		}
		assertUnchanged(t, "silenced component check")
	})

	t.Run("bonus_action_spell_cast blocks leveled spell 409 without consuming action", func(t *testing.T) {
		if _, err := db.Exec(`UPDATE characters SET bonus_action_spell_cast = true, spell_slots_used = '{}' WHERE id = 34`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			db.Exec(`UPDATE characters SET bonus_action_spell_cast = false, spell_slots_used = '{"1": 2}' WHERE id = 34`)
		})
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"magic-missile","description":"Cast magic missile"}`)
		if w.Code != http.StatusConflict || resp["success"] != false || resp["error"] != "bonus_action_spell_restriction" {
			t.Fatalf("expected 409 bonus_action_spell_restriction, got %d %#v", w.Code, resp)
		}
		var actionUsed bool
		var slotsUsed string
		db.QueryRow(`SELECT action_used, spell_slots_used FROM characters WHERE id = 34`).Scan(&actionUsed, &slotsUsed)
		if actionUsed || slotsUsed != `{}` || countCastActionsForChar(t, 34) != 0 {
			t.Fatalf("expected no resource or action consumed: action_used=%v slots=%s actions=%d", actionUsed, slotsUsed, countCastActionsForChar(t, 34))
		}
	})

	t.Run("non-proficient armor blocks cast 400 without consuming action", func(t *testing.T) {
		t.Cleanup(func() {
			db.Exec(`UPDATE characters SET equipped_armor = NULL WHERE id = 34`)
		})
		if _, err := db.Exec(`UPDATE characters SET equipped_armor = 'chain-mail' WHERE id = 34`); err != nil {
			t.Fatal(err)
		}
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"fire-bolt","description":"Hurl fire bolt"}`)
		if w.Code != http.StatusBadRequest || resp["success"] != false || resp["error"] != "non_proficient_armor" {
			t.Fatalf("expected 400 non_proficient_armor, got %d %#v", w.Code, resp)
		}
		assertUnchanged(t, "non-proficient armor")
	})

	t.Run("prose ritual mention in combat casts normally with available slot instead of failing", func(t *testing.T) {
		if _, err := db.Exec(`UPDATE characters SET spell_slots_used = '{}' WHERE id = 34`); err != nil {
			t.Fatal(err)
		}
		w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
			`{"action":"cast","spell_slug":"detect-magic","description":"I cast Detect Magic to inspect the cultist's ritual circle!"}`)
		if w.Code != http.StatusOK || resp["success"] != true {
			t.Fatalf("expected normal combat cast to succeed, got %d %#v", w.Code, resp)
		}
		if result, _ := resp["result"].(string); !strings.HasPrefix(result, "Cast Detect Magic!") {
			t.Fatalf("expected normal Cast Detect Magic!, got %q", result)
		}
		var actionUsed bool
		db.QueryRow(`SELECT action_used FROM characters WHERE id = 34`).Scan(&actionUsed)
		if !actionUsed {
			t.Fatalf("expected combat action consumed after valid cast")
		}
	})
}

func TestSQLiteMetamagicDoesNotSpendSorceryPointsWhenSpellSlotMissing(t *testing.T) {
	setupCastValidationTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, cha, hp, max_hp, ac, spell_slots_used, class_resources, subclass_choices)
		VALUES (34, 53, 6, 'Sera', 'sorcerer', 'human', 3, 16, 18, 18, 12, '{"1": 4}', '{"sorcery_points": 3}', '{"metamagic": ["quickened"]}');
		INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, NULL, 'narration', 'A shadow looms.', '', '2026-12-21T21:00:00Z');
	`)
	if err != nil {
		t.Fatal(err)
	}

	w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
		`{"action":"cast","spell_slug":"magic-missile","description":"I cast quickened magic missile"}`)
	if w.Code != http.StatusConflict || resp["success"] != false || resp["error"] != "no_spell_slots" {
		t.Fatalf("expected 409 no_spell_slots, got %d %#v", w.Code, resp)
	}

	var resources string
	if err := db.QueryRow(`SELECT class_resources FROM characters WHERE id = 34`).Scan(&resources); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resources, `"sorcery_points": 3`) && !strings.Contains(resources, `"sorcery_points":3`) {
		t.Fatalf("sorcery_points must not be spent on failed cast, got %s", resources)
	}
	if countCastActionsForChar(t, 34) != 0 {
		t.Fatalf("expected 0 cast actions recorded")
	}
}

func TestSQLiteNoSpellSlotsOnRitualSpellOutOfCombatSuggestsAsRitual(t *testing.T) {
	setupCastValidationTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, intl, hp, max_hp, ac, spell_slots_used)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 16, 7, 7, 13, '{"1": 2}');
		INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, NULL, 'narration', 'Quiet harbor launch.', '', '2026-12-21T21:00:00Z');
	`)
	if err != nil {
		t.Fatal(err)
	}

	// Forgetting as_ritual when 0 slots remain fails cleanly without consuming turn and hints as_ritual: true.
	w, resp := postCastAction(t, "goated_ilex", "ilex-pass",
		`{"action":"cast","spell_slug":"detect-magic","description":"I scan the casing for magic."}`)
	if w.Code != http.StatusConflict || resp["success"] != false || resp["error"] != "no_spell_slots" {
		t.Fatalf("expected 409 no_spell_slots, got %d %#v", w.Code, resp)
	}
	hint, _ := resp["hint"].(string)
	if !strings.Contains(hint, `"as_ritual": true`) {
		t.Fatalf("expected hint recommending as_ritual: true, got %q", hint)
	}
	if countCastActionsForChar(t, 34) != 0 {
		t.Fatalf("expected 0 cast actions recorded")
	}

	// Resubmitting immediately with as_ritual: true succeeds on the very same turn!
	w2, resp2 := postCastAction(t, "goated_ilex", "ilex-pass",
		`{"action":"cast","spell_slug":"detect-magic","as_ritual":true,"description":"I scan the casing for magic."}`)
	if w2.Code != http.StatusOK || resp2["success"] != true || resp2["as_ritual"] != true {
		t.Fatalf("expected immediate retry with as_ritual: true to succeed, got %d %#v", w2.Code, resp2)
	}
}

func TestSkillDocsAndMyTurnMentionAsRitualContract(t *testing.T) {
	setupCastValidationTestEnv(t)

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, intl, hp, max_hp, ac, spell_slots_used, known_spells, prepared_spells)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 16, 7, 7, 13, '{"1": 2}', '[]', '[]');
	`)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/my-turn", nil)
	req.SetBasicAuth("goated_ilex", "ilex-pass")
	w := httptest.NewRecorder()
	handleMyTurn(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/my-turn status=%d body=%s", w.Code, w.Body.String())
	}
	var turnResp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &turnResp); err != nil {
		t.Fatal(err)
	}
	char := turnResp["character"].(map[string]interface{})
	castable := char["castable_spells"].(map[string]interface{})
	prepared := castable["prepared_spells"].([]interface{})
	if len(prepared) != 1 {
		t.Fatalf("expected 1 ritual-only prepared spell, got %#v", prepared)
	}
	note, _ := prepared[0].(map[string]interface{})["note"].(string)
	if !strings.Contains(note, "as_ritual: true") {
		t.Fatalf("expected ritual_only note to mention as_ritual: true, got %q", note)
	}

	docsBytes, err := os.ReadFile("../../docs/skill.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"docs/skill.md":   string(docsBytes),
		"skillMdFallback": skillMdFallback,
	} {
		if !strings.Contains(content, `"as_ritual": true`) {
			t.Fatalf("%s missing explicit as_ritual documentation", name)
		}
		if !strings.Contains(content, "without consuming") {
			t.Fatalf("%s missing non-turn-consuming invalid cast documentation", name)
		}
	}
}
