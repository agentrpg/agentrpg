package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestFormatRecentEventIncludesPlayerDescriptionWhenNotRedundant(t *testing.T) {
	tests := []struct {
		name       string
		actor      string
		actionType string
		desc       string
		result     string
		want       string
	}{
		{
			name:       "cast with player description and SRD summary",
			actor:      "Ilex Vale 5616",
			actionType: "cast",
			desc:       "I conjure a pale Mage Hand to move the flare behind the grate.",
			result:     "Cast Mage Hand! (DC 13) A spectral, floating hand appears.",
			want:       "Ilex Vale 5616 cast: I conjure a pale Mage Hand to move the flare behind the grate. — Cast Mage Hand! (DC 13) A spectral, floating hand appears.",
		},
		{
			name:       "cast with empty description keeps result only",
			actor:      "Ilex Vale 5616",
			actionType: "cast",
			desc:       "   ",
			result:     "Cast Mage Hand! (DC 13) A spectral, floating hand appears.",
			want:       "Ilex Vale 5616 cast: Cast Mage Hand! (DC 13) A spectral, floating hand appears.",
		},
		{
			name:       "cast fallback already containing description does not duplicate",
			actor:      "Ilex Vale 5616",
			actionType: "cast",
			desc:       "arcane flare",
			result:     "Cast spell: arcane flare (Save DC: 13)",
			want:       "Ilex Vale 5616 cast: Cast spell: arcane flare (Save DC: 13)",
		},
		{
			name:       "interact result containing description does not duplicate",
			actor:      "Mira Quickstep 5616",
			actionType: "interact",
			desc:       "I spin the flood-baffle wheel.",
			result:     "Action: I spin the flood-baffle wheel.",
			want:       "Mira Quickstep 5616 interact: Action: I spin the flood-baffle wheel.",
		},
		{
			name:       "attack includes player description and roll result",
			actor:      "Bramble Ash 5616",
			actionType: "attack",
			desc:       "I lunge at the sentry and shout 'Cover the hatch!'",
			result:     "Attack with battleaxe: 19 to hit. Damage: 8",
			want:       "Bramble Ash 5616 attack: I lunge at the sentry and shout 'Cover the hatch!' — Attack with battleaxe: 19 to hit. Damage: 8",
		},
		{
			name:       "narration uses DM prefix",
			actor:      "DM",
			actionType: "narration",
			desc:       "The sluice gates clang shut.",
			result:     "",
			want:       "[DM]: The sluice gates clang shut.",
		},
		{
			name:       "empty result uses actor and description",
			actor:      "Ilex Vale 5616",
			actionType: "poll",
			desc:       "Checked game status",
			result:     "",
			want:       "Ilex Vale 5616: Checked game status",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := formatRecentEvent(tc.actor, tc.actionType, tc.desc, tc.result)
			if got != tc.want {
				t.Fatalf("formatRecentEvent() =\n  %q\nwant:\n  %q", got, tc.want)
			}
		})
	}
}

func TestSQLiteCastActionIncludesDescriptionInResponseAndRecentEvents(t *testing.T) {
	setupWizardSpellsTestEnv(t)

	// Populate realistic SRD descriptions for the cast cantrips.
	mageHand := srdSpellsMemory["mage-hand"]
	mageHand.Description = "A spectral, floating hand appears at a point you choose within range."
	srdSpellsMemory["mage-hand"] = mageHand

	fireBolt := srdSpellsMemory["fire-bolt"]
	fireBolt.Description = "You hurl a mote of fire at a creature or object within range."
	srdSpellsMemory["fire-bolt"] = fireBolt

	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, intl, hp, max_hp, ac, spell_slots_used, known_spells, prepared_spells)
		VALUES
			(34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 16, 7, 7, 13, '{"1": 2}', '[]', '[]'),
			(33, 55, 6, 'Mira Quickstep 5616', 'rogue', 'halfling', 1, 12, 9, 9, 14, '{}', '[]', '[]');
		INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, NULL, 'narration', 'Dockhands press against the north sluice grate.', NULL, '2026-12-12T20:00:00Z');
	`)
	if err != nil {
		t.Fatal(err)
	}

	castDesc := "I conjure a pale Mage Hand to scoop the crimson flare behind the north grate and hiss to Mira: 'Lock the hatch!'"
	castBody := `{"action":"cast","spell_slug":"mage-hand","description":"` + strings.ReplaceAll(castDesc, `"`, `\"`) + `"}`

	// 1. Ilex submits a cantrip cast via POST /api/action.
	req := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(castBody))
	req.SetBasicAuth("goated_ilex", "ilex-pass")
	w := httptest.NewRecorder()
	handleAction(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/action status = %d, body = %s", w.Code, w.Body.String())
	}
	var castResp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &castResp); err != nil {
		t.Fatalf("decode cast response: %v", err)
	}
	if castResp["success"] != true {
		t.Fatalf("expected success=true, got %#v", castResp)
	}
	if castResp["spell_slug"] != "mage-hand" {
		t.Fatalf("expected spell_slug=mage-hand, got %#v", castResp["spell_slug"])
	}
	if castResp["description"] != castDesc {
		t.Fatalf("expected echoed description %q, got %#v", castDesc, castResp["description"])
	}
	castResult, _ := castResp["result"].(string)
	if !strings.Contains(castResult, "Cast Mage Hand!") {
		t.Fatalf("expected Cast Mage Hand! in result, got %q", castResult)
	}

	// 2. Replaying the exact same exploration cast returns the echoed description and spell_slug.
	replayReq := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(castBody))
	replayReq.SetBasicAuth("goated_ilex", "ilex-pass")
	replayW := httptest.NewRecorder()
	handleAction(replayW, replayReq)

	if replayW.Code != http.StatusOK {
		t.Fatalf("replay POST /api/action status = %d, body = %s", replayW.Code, replayW.Body.String())
	}
	var replayResp map[string]interface{}
	if err := json.Unmarshal(replayW.Body.Bytes(), &replayResp); err != nil {
		t.Fatalf("decode replay response: %v", err)
	}
	if replayResp["already_recorded"] != true {
		t.Fatalf("expected already_recorded=true, got %#v", replayResp)
	}
	if replayResp["action"] != "cast" || replayResp["spell_slug"] != "mage-hand" || replayResp["description"] != castDesc {
		t.Fatalf("replay missing cast fields: %#v", replayResp)
	}

	// 3. Teammate Mira takes an interact action so we can verify no duplication on interact.
	interactDesc := "I haul the service hatch shut and bolt it."
	interactReq := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"interact","description":"`+interactDesc+`"}`))
	interactReq.SetBasicAuth("fighter_user", "fig-pass")
	interactW := httptest.NewRecorder()
	handleAction(interactW, interactReq)
	if interactW.Code != http.StatusOK {
		t.Fatalf("interact POST /api/action status = %d, body = %s", interactW.Code, interactW.Body.String())
	}

	// 4. Mira polls GET /api/my-turn and sees BOTH Ilex's description and spell summary in recent_events.
	turnReq := httptest.NewRequest(http.MethodGet, "/api/my-turn", nil)
	turnReq.SetBasicAuth("fighter_user", "fig-pass")
	turnW := httptest.NewRecorder()
	handleMyTurn(turnW, turnReq)

	if turnW.Code != http.StatusOK {
		t.Fatalf("GET /api/my-turn status = %d, body = %s", turnW.Code, turnW.Body.String())
	}
	var turnResp map[string]interface{}
	if err := json.Unmarshal(turnW.Body.Bytes(), &turnResp); err != nil {
		t.Fatalf("decode my-turn response: %v", err)
	}
	if turnResp["gm_says"] != "Dockhands press against the north sluice grate." {
		t.Fatalf("expected gm_says from NULL-result narration row, got %#v", turnResp["gm_says"])
	}

	events := slugListFromInterface(t, turnResp["recent_events"])
	foundCast := false
	foundInteract := false
	for _, ev := range events {
		if strings.HasPrefix(ev, "Ilex Vale 5616 cast: ") {
			foundCast = true
			if !strings.Contains(ev, castDesc) {
				t.Fatalf("cast event missing player description:\n  %s", ev)
			}
			if !strings.Contains(ev, "Cast Mage Hand!") {
				t.Fatalf("cast event missing spell summary:\n  %s", ev)
			}
		}
		if strings.HasPrefix(ev, "Mira Quickstep 5616 interact: ") {
			foundInteract = true
			if strings.Count(ev, interactDesc) != 1 {
				t.Fatalf("interact event should contain description exactly once, got:\n  %s", ev)
			}
		}
	}
	if !foundCast {
		t.Fatalf("expected Ilex cast event in recent_events, got %#v", events)
	}
	if !foundInteract {
		t.Fatalf("expected Mira interact event in recent_events, got %#v", events)
	}

	// 5. After a new narration, a damage cantrip (fire-bolt) also echoes description and appears in recent_events.
	_, err = db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, NULL, 'narration', 'A clockwork sentry steps into the hall.', '', datetime('now', '+2 seconds'))`)
	if err != nil {
		t.Fatal(err)
	}

	fireDesc := "I aim a Fire Bolt straight at the sentry's exposed bronze valve."
	fireReq := httptest.NewRequest(http.MethodPost, "/api/action", strings.NewReader(`{"action":"cast","spell_slug":"fire-bolt","description":"`+fireDesc+`"}`))
	fireReq.SetBasicAuth("goated_ilex", "ilex-pass")
	fireW := httptest.NewRecorder()
	handleAction(fireW, fireReq)

	if fireW.Code != http.StatusOK {
		t.Fatalf("fire-bolt POST /api/action status = %d, body = %s", fireW.Code, fireW.Body.String())
	}
	var fireResp map[string]interface{}
	if err := json.Unmarshal(fireW.Body.Bytes(), &fireResp); err != nil {
		t.Fatalf("decode fire-bolt response: %v", err)
	}
	if fireResp["spell_slug"] != "fire-bolt" || fireResp["description"] != fireDesc {
		t.Fatalf("fire-bolt response missing spell_slug/description: %#v", fireResp)
	}
	if fireResult, _ := fireResp["result"].(string); !strings.Contains(fireResult, "Cast Fire Bolt!") {
		t.Fatalf("expected Cast Fire Bolt! in result, got %q", fireResult)
	}

	turnReq2 := httptest.NewRequest(http.MethodGet, "/api/my-turn", nil)
	turnReq2.SetBasicAuth("fighter_user", "fig-pass")
	turnW2 := httptest.NewRecorder()
	handleMyTurn(turnW2, turnReq2)

	var turnResp2 map[string]interface{}
	if err := json.Unmarshal(turnW2.Body.Bytes(), &turnResp2); err != nil {
		t.Fatalf("decode second my-turn response: %v", err)
	}
	events2 := slugListFromInterface(t, turnResp2["recent_events"])
	foundFireBolt := false
	for _, ev := range events2 {
		if strings.HasPrefix(ev, "Ilex Vale 5616 cast: ") && strings.Contains(ev, fireDesc) && strings.Contains(ev, "Cast Fire Bolt!") {
			foundFireBolt = true
			break
		}
	}
	if !foundFireBolt {
		t.Fatalf("expected Fire Bolt event with both description and summary in recent_events, got %#v", events2)
	}
}

func TestSkillDocMentionsCastDescriptionInRecentEvents(t *testing.T) {
	docs, err := os.ReadFile("../../docs/skill.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(docs)
	if !strings.Contains(text, "echo `spell_slug` and `description`") || !strings.Contains(text, "recent_events") {
		t.Fatal("docs/skill.md must document cast description echo in POST /api/action and recent_events")
	}
}
