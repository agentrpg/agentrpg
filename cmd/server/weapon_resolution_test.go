package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func withExtendedSRDWeapons(t *testing.T) {
	t.Helper()
	extra := map[string]SRDWeapon{
		"battleaxe":      {Name: "Battleaxe", Category: "martial", Type: "melee", Damage: "1d8", DamageType: "slashing", Properties: []string{"versatile (1d10)"}},
		"halberd":        {Name: "Halberd", Category: "martial", Type: "melee", Damage: "1d10", DamageType: "slashing", Properties: []string{"heavy", "reach", "two-handed"}},
		"dart":           {Name: "Dart", Category: "simple", Type: "ranged", Damage: "1d4", DamageType: "piercing", Properties: []string{"finesse", "thrown (20/60)"}},
		"lance":          {Name: "Lance", Category: "martial", Type: "melee", Damage: "1d12", DamageType: "piercing", Properties: []string{"reach", "special"}},
		"pike":           {Name: "Pike", Category: "martial", Type: "melee", Damage: "1d10", DamageType: "piercing", Properties: []string{"heavy", "reach", "two-handed"}},
		"club":           {Name: "Club", Category: "simple", Type: "melee", Damage: "1d4", DamageType: "bludgeoning", Properties: []string{"light"}},
		"net":            {Name: "Net", Category: "martial", Type: "ranged", Damage: "0", DamageType: "", Properties: []string{"special", "thrown (5/15)"}},
		"whip":           {Name: "Whip", Category: "martial", Type: "melee", Damage: "1d4", DamageType: "slashing", Properties: []string{"finesse", "reach"}},
		"flail":          {Name: "Flail", Category: "martial", Type: "melee", Damage: "1d8", DamageType: "bludgeoning", Properties: []string{}},
		"war-pick":       {Name: "War pick", Category: "martial", Type: "melee", Damage: "1d8", DamageType: "piercing", Properties: []string{}},
		"light-hammer":   {Name: "Light hammer", Category: "simple", Type: "melee", Damage: "1d4", DamageType: "bludgeoning", Properties: []string{"light", "thrown (20/60)"}},
		"crossbow-light": {Name: "Crossbow, light", Category: "simple", Type: "simple ranged", Damage: "1d8", DamageType: "piercing", Properties: []string{"ammunition (80/320)", "loading", "two-handed"}},
	}
	orig := make(map[string]SRDWeapon, len(extra))
	existed := make(map[string]bool, len(extra))
	for k, v := range extra {
		if old, ok := srdWeapons[k]; ok {
			orig[k] = old
			existed[k] = true
		}
		srdWeapons[k] = v
	}
	t.Cleanup(func() {
		for k := range extra {
			if existed[k] {
				srdWeapons[k] = orig[k]
			} else {
				delete(srdWeapons, k)
			}
		}
	})
}

func TestResolveAttackWeaponBoundariesAndOwnership(t *testing.T) {
	withExtendedSRDWeapons(t)

	mira26096 := "Bramble’s shout is all the cue I need. From the south blind spot I burst the six feet onto the stooping south Gate Halberdier’s unguarded back, kicking his near ankle out from under the bow-line and driving a silent Sneak Attack straight into the gap beneath his harness before he can rise or shout. Dropping him clean, I dart ten feet across the dormant amber ring—skirting the sleeping Clockwork Hound and ticking pendulum—and yank the red manual portcullis drop-lever hard."
	bramble26094 := "In the same breath, I surge inside the north Gate Halberdier's reach before he can bring his polearm to bear or tap the brass bell-plate. I slam my iron-rimmed shield hard into his halberd shaft to pin him back from Ilex and Fable, draw my battleaxe clean off my hip, and drive a heavy, decisive cut across his chest."
	bramble26150 := "I plant my boots, shake off the halberd-butt shove, and step straight back into the doorway under Fable's Bless—mindful not to kick Mira's wedged spanner loose. Slamming my iron-rimmed shield into the Bell-Guard's halberd haft to crowd his reach and keep him off Mira's back, I bring my battleaxe around in a short, heavy chopping strike."

	cases := []struct {
		name      string
		explicit  string
		desc      string
		targets   []string
		mainHand  string
		offHand   string
		inventory []string
		want      string
	}{
		{
			name:    "FR85 Mira 26096 unequipped does not match halberdier or verb dart",
			desc:    mira26096,
			targets: []string{"south_gate_halberdier", "Gate Halberdier"},
			want:    "",
		},
		{
			name:     "FR85 Mira 26096 equipped dagger defaults to dagger",
			desc:     mira26096,
			targets:  []string{"south_gate_halberdier", "Gate Halberdier"},
			mainHand: "dagger",
			want:     "dagger",
		},
		{
			name:     "FR85 Mira 26096 explicit weapon dagger overrides prose",
			explicit: "dagger",
			desc:     mira26096,
			targets:  []string{"south_gate_halberdier"},
			want:     "dagger",
		},
		{
			name:    "FR85 Bramble 26094 chooses battleaxe over enemy halberd shaft",
			desc:    bramble26094,
			targets: []string{"north_gate_halberdier"},
			want:    "battleaxe",
		},
		{
			name:    "Campaign 6 Bramble 26150 chooses battleaxe over halberd-butt and Bell-Guard's halberd haft",
			desc:    bramble26150,
			targets: []string{"Bell-Guard"},
			want:    "battleaxe",
		},
		{
			name: "substring traps do not match lance pike mace net club whip flail",
			desc: "I keep my balance, glance at the spiked cabinet in the nightclub, grimace, and strike the whipped enemy while he is flailing.",
			want: "",
		},
		{
			name: "movement and action verbs dart whip sling flail do not match weapons",
			desc: "I dart behind the pillar, whip around, sling the heavy pack over my shoulder, and let him flail wildly.",
			want: "",
		},
		{
			name: "explicit weapon noun usage still matches dart",
			desc: "I hurl a dart across the slip at the sentry.",
			want: "dart",
		},
		{
			name: "explicit weapon noun usage still matches whip",
			desc: "I crack my whip at the sentry's wrist.",
			want: "whip",
		},
		{
			name: "explicit weapon noun usage still matches sling",
			desc: "I load my sling and fire a stone at the lantern.",
			want: "sling",
		},
		{
			name: "explicit weapon noun usage still matches flail",
			desc: "I swing my flail over my shield.",
			want: "flail",
		},
		{
			name:    "target name containing weapon word is ignored when unowned",
			desc:    "I punch the Spear Guard squarely in the jaw.",
			targets: []string{"Spear Guard"},
			want:    "",
		},
		{
			name:    "target name echo ignored while player weapon wins",
			desc:    "I lunge at the Halberd Guard and slash with my shortsword.",
			targets: []string{"Halberd Guard"},
			want:    "shortsword",
		},
		{
			name:     "equipped main hand is not hijacked by unowned prose weapon",
			desc:     "I duck beneath the halberd and drive forward.",
			mainHand: "dagger",
			want:     "dagger",
		},
		{
			name:      "owned inventory weapon mentioned in prose overrides equipped main hand",
			desc:      "I drop back and fire my shortbow past the halberdier.",
			mainHand:  "dagger",
			inventory: []string{"Dagger", "Shortbow"},
			want:      "shortbow",
		},
		{
			name:     "explicit unarmed overrides equipped main hand",
			explicit: "unarmed",
			desc:     "I punch the guard in the nose.",
			mainHand: "longsword",
			want:     "",
		},
		{
			name:     "explicit DB comma/hyphen alias resolves to canonical light_crossbow",
			explicit: "crossbow-light",
			desc:     "I fire down the corridor.",
			want:     "light_crossbow",
		},
		{
			name: "multi-word hyphenated war-pick matches cleanly",
			desc: "I swing my war-pick into the rusted hinge.",
			want: "war-pick",
		},
		{
			name: "multi-word space-separated light hammer matches cleanly",
			desc: "I throw my light hammer at the chime.",
			want: "light-hammer",
		},
		{
			name: "multi-word light crossbow matches canonical key",
			desc: "I steady my light crossbow on the railing and loose a bolt.",
			want: "light_crossbow",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Run several iterations to ensure zero dependence on Go map order.
			for i := 0; i < 10; i++ {
				got := resolveAttackWeapon(tc.explicit, tc.desc, tc.targets, tc.mainHand, tc.offHand, tc.inventory)
				if got != tc.want {
					t.Fatalf("iter %d: resolveAttackWeapon() = %q, want %q", i, got, tc.want)
				}
			}
		})
	}
}

func TestSQLiteAttackWeaponResolutionHandler(t *testing.T) {
	setupMonsterDamageTestDB(t)
	withExtendedSRDWeapons(t)

	// Add optional equipment/inventory columns so handler tests exercise the full character schema.
	_, err := db.Exec(`
		ALTER TABLE characters ADD COLUMN equipped_off_hand TEXT DEFAULT '';
		ALTER TABLE characters ADD COLUMN inventory TEXT DEFAULT '[]';
	`)
	if err != nil {
		t.Fatalf("alter test characters schema: %v", err)
	}

	// Set Bramble (char 32) unequipped like Campaign 6 and Mira (char 33) DEX 18 / STR 10 with dagger equipped.
	_, err = db.Exec(`
		UPDATE characters SET str = 16, dex = 12, weapon_proficiencies = 'simple, martial', equipped_main_hand = '', inventory = '[]' WHERE id = 32;
		UPDATE characters SET str = 10, dex = 18, race = 'halfling', equipped_main_hand = 'dagger', inventory = '[{"name":"Dagger","type":"weapon"}]' WHERE id = 33;
	`)
	if err != nil {
		t.Fatalf("seed fighter/rogue: %v", err)
	}

	t.Run("unknown explicit weapon fails 400 before spending action or recording row", func(t *testing.T) {
		turnOrder := `[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"Gate Halberdier","initiative":14,"is_monster":true,"monster_key":"guard","hp":11,"max_hp":11,"ac":16}
		]`
		_, err := db.Exec(`DELETE FROM combat_state; DELETE FROM actions; UPDATE characters SET action_used=false; INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, turnOrder)
		if err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"attack","weapon":"plasma_cannon","target_combatant_id":-1,"description":"I fire"}`))
		req.SetBasicAuth("player_mira", "mira-pass")
		w := httptest.NewRecorder()
		handleAction(w, req)

		if w.Code != http.StatusBadRequest {
			t.Fatalf("status=%d want 400 body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if resp["error"] != "unknown_weapon" {
			t.Fatalf("expected error=unknown_weapon, got %#v", resp)
		}

		var actionUsed bool
		var count int
		_ = db.QueryRow(`SELECT action_used FROM characters WHERE id = 33`).Scan(&actionUsed)
		_ = db.QueryRow(`SELECT COUNT(*) FROM actions`).Scan(&count)
		if actionUsed || count != 0 {
			t.Fatalf("failed unknown_weapon mutated state: action_used=%v actions=%d", actionUsed, count)
		}
	})

	t.Run("unarmed is rejected on offhand_attack before spending bonus action", func(t *testing.T) {
		_, err := db.Exec(`UPDATE characters SET action_used=true, bonus_action_used=false WHERE id = 33`)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"offhand_attack","weapon":"unarmed","description":"punch"}`))
		req.SetBasicAuth("player_mira", "mira-pass")
		w := httptest.NewRecorder()
		handleAction(w, req)

		if w.Code != http.StatusBadRequest {
			t.Fatalf("status=%d want 400 body=%s", w.Code, w.Body.String())
		}
		var bonusUsed bool
		_ = db.QueryRow(`SELECT bonus_action_used FROM characters WHERE id = 33`).Scan(&bonusUsed)
		if bonusUsed {
			t.Fatal("unknown_weapon on offhand_attack should not spend bonus action")
		}
	})

	t.Run("Mira attacking Gate Halberdier uses equipped dagger with DEX and Sneak Attack instead of Halberd", func(t *testing.T) {
		turnOrder := `[
			{"id":33,"name":"Mira Quickstep 5616","initiative":18,"is_monster":false},
			{"id":-1,"name":"Gate Halberdier","initiative":14,"is_monster":true,"monster_key":"guard","hp":20,"max_hp":20,"ac":16}
		]`
		_, err := db.Exec(`DELETE FROM combat_state; DELETE FROM actions; UPDATE characters SET action_used=false, sneak_attack_used=false WHERE id = 33; INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, turnOrder)
		if err != nil {
			t.Fatal(err)
		}

		// Mira (+4 DEX +2 prof = +6) rolls 12 -> 18 vs AC 16 (HIT).
		// Dagger 1d4 -> 3 + 4 DEX = 7, plus Sneak Attack 1d6 -> 4 => 11 damage (HP 20 -> 9).
		rollCall := 0
		origD20, origDmg := combatRollD20, combatRollDamage
		combatRollD20 = func() int { return 12 }
		combatRollDamage = func(dice string, isCrit bool) int {
			rollCall++
			if rollCall == 1 {
				return 3
			}
			return 4
		}
		t.Cleanup(func() {
			combatRollD20 = origD20
			combatRollDamage = origDmg
		})

		body := `{"action":"attack","target":"south_gate_halberdier","target_combatant_id":-1,"description":"From the south blind spot I burst onto the south Gate Halberdier's unguarded back with a Sneak Attack. Dropping him clean, I dart ten feet across the amber ring."}`
		req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(body))
		req.SetBasicAuth("player_mira", "mira-pass")
		w := httptest.NewRecorder()
		handleAction(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		resultStr, _ := resp["result"].(string)
		if !strings.Contains(resultStr, "Attack with Dagger") || strings.Contains(resultStr, "Attack with Halberd") || strings.Contains(resultStr, "Attack with Dart") {
			t.Fatalf("expected Attack with Dagger (not Attack with Halberd/Dart), got: %s", resultStr)
		}
		resMap := resp["attack_resolution"].(map[string]interface{})
		if resMap["weapon"] != "Dagger" || resMap["attack_roll"] != float64(18) || resMap["damage_applied"] != float64(11) || resMap["hp_after"] != float64(9) {
			t.Fatalf("unexpected attack_resolution: %#v", resMap)
		}
	})

	t.Run("unequipped Bramble attacking Bell-Guard chooses battleaxe over halberd-butt and Bell-Guard's halberd haft", func(t *testing.T) {
		turnOrder := `[
			{"id":32,"name":"Bramble Ash 5616","initiative":17,"is_monster":false},
			{"id":-1,"name":"Bell-Guard","initiative":12,"is_monster":true,"monster_key":"guard","hp":20,"max_hp":20,"ac":15}
		]`
		_, err := db.Exec(`DELETE FROM combat_state; DELETE FROM actions; UPDATE characters SET action_used=false WHERE id = 32; INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active) VALUES (6, 1, 0, $1, true)`, turnOrder)
		if err != nil {
			t.Fatal(err)
		}
		// Bramble (+3 STR +2 prof = +5) rolls 12 -> 17 vs AC 15; battleaxe 1d8 -> 6 + 3 STR = 9.
		stubCombatRolls(t, 12, 6)

		body := `{"action":"attack","target_combatant_id":-1,"description":"I shake off the halberd-butt shove, slam my shield into the Bell-Guard's halberd haft, and bring my battleaxe around in a heavy chop."}`
		req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(body))
		req.SetBasicAuth("player_bramble", "bramble-pass")
		w := httptest.NewRecorder()
		handleAction(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		resultStr, _ := resp["result"].(string)
		if !strings.Contains(resultStr, "Attack with Battleaxe") || strings.Contains(resultStr, "Attack with Halberd") {
			t.Fatalf("expected Attack with Battleaxe, got: %s", resultStr)
		}
		resMap := resp["attack_resolution"].(map[string]interface{})
		if resMap["weapon"] != "Battleaxe" || resMap["damage_applied"] != float64(9) {
			t.Fatalf("unexpected attack_resolution: %#v", resMap)
		}
	})

	t.Run("explicit weapon parameter echoes weapon in response and exploration replay", func(t *testing.T) {
		_, err := db.Exec(`DELETE FROM combat_state; DELETE FROM actions; UPDATE characters SET action_used=false WHERE id = 32`)
		if err != nil {
			t.Fatal(err)
		}
		stubCombatRolls(t, 14, 5)

		body := `{"action":"attack","weapon":"battleaxe","description":"I test the lock chain against the halberd rack."}`
		req1 := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(body))
		req1.SetBasicAuth("player_bramble", "bramble-pass")
		w1 := httptest.NewRecorder()
		handleAction(w1, req1)
		if w1.Code != http.StatusOK {
			t.Fatalf("first call status=%d body=%s", w1.Code, w1.Body.String())
		}
		var resp1 map[string]interface{}
		_ = json.Unmarshal(w1.Body.Bytes(), &resp1)
		if resp1["weapon"] != "battleaxe" {
			t.Fatalf("expected echoed weapon=battleaxe, got %#v", resp1)
		}
		if resStr, _ := resp1["result"].(string); !strings.Contains(resStr, "Attack with Battleaxe") {
			t.Fatalf("expected Attack with Battleaxe, got %q", resStr)
		}

		// Replay same exploration action -> echoes weapon without rolling again.
		req2 := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(body))
		req2.SetBasicAuth("player_bramble", "bramble-pass")
		w2 := httptest.NewRecorder()
		handleAction(w2, req2)
		if w2.Code != http.StatusOK {
			t.Fatalf("replay status=%d body=%s", w2.Code, w2.Body.String())
		}
		var resp2 map[string]interface{}
		_ = json.Unmarshal(w2.Body.Bytes(), &resp2)
		if resp2["already_recorded"] != true || resp2["weapon"] != "battleaxe" {
			t.Fatalf("expected replay with weapon=battleaxe, got %#v", resp2)
		}
	})
}

func TestSkillDocMentionsWeaponResolution(t *testing.T) {
	data, err := os.ReadFile("../../docs/skill.md")
	if err != nil {
		t.Fatalf("read docs/skill.md: %v", err)
	}
	served := string(data)
	for _, needle := range []string{"unknown_weapon", `"weapon":"battleaxe"`, "equipped_main_hand"} {
		if !strings.Contains(served, needle) {
			t.Fatalf("docs/skill.md missing %q", needle)
		}
	}
	if !strings.Contains(skillMdFallback, `"weapon":"battleaxe"`) {
		t.Fatal("skillMdFallback missing explicit weapon example")
	}
}
