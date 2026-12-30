package main

import (
	"net/http"
	"testing"
)

// setupExplorationReplayEnv builds the minimal SQLite schema POST /api/action
// touches out of combat and returns a ready character on Campaign 6.
func setupExplorationReplayEnv(t *testing.T) {
	t.Helper()
	setupCastValidationTestEnv(t)
	_, err := db.Exec(`
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, intl, hp, max_hp, ac, spell_slots_used, known_spells, prepared_spells)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 16, 7, 7, 13, '{"1": 2}', '[]', '[]');
		INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, NULL, 'narration', 'The mill writes nothing.', '', '2026-12-29T12:00:00Z');
	`)
	if err != nil {
		t.Fatal(err)
	}
}

func countActionsForChar(t *testing.T, charID int, actionType, description string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions
		WHERE character_id = $1 AND action_type = $2 AND COALESCE(description, '') = $3`,
		charID, actionType, description).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// FR #90: free actions never blocked a follow-up, so they skipped the
// already_recorded replay receipt entirely and a slow-response retry logged
// the player's interact twice. The identical retry must now return the first
// receipt (one row), while a fresh free action still goes through.
func TestSQLiteFreeActionRetryReturnsRecordedReceipt(t *testing.T) {
	setupExplorationReplayEnv(t)

	desc := "I wedge my shield edge hard against the arch stone at the stair-head."
	body := `{"action":"interact","description":"` + desc + `"}`

	w1, resp1 := postCastAction(t, "goated_ilex", "ilex-pass", body)
	if w1.Code != http.StatusOK || resp1["success"] != true {
		t.Fatalf("first interact failed: status=%d body=%s", w1.Code, w1.Body.String())
	}
	if resp1["already_recorded"] == true {
		t.Fatalf("first interact must not be marked already_recorded: %#v", resp1)
	}
	if got := countActionsForChar(t, 34, "interact", desc); got != 1 {
		t.Fatalf("after first interact expected 1 row, got %d", got)
	}

	// Exact retry of the same payload (heartbeat after a slow response).
	w2, resp2 := postCastAction(t, "goated_ilex", "ilex-pass", body)
	if w2.Code != http.StatusOK {
		t.Fatalf("retry status=%d body=%s", w2.Code, w2.Body.String())
	}
	if resp2["success"] != true || resp2["already_recorded"] != true {
		t.Fatalf("retry must return already_recorded=true, got %#v", resp2)
	}
	if resp2["action"] != "interact" || resp2["description"] != desc {
		t.Fatalf("retry receipt missing action/description: %#v", resp2)
	}
	if got := countActionsForChar(t, 34, "interact", desc); got != 1 {
		t.Fatalf("identical retry must not insert a second row, got %d", got)
	}

	// A different free action in the same beat is still allowed (free actions
	// do not consume the exploration beat).
	other := "I shout down the shaft that the crown lamp is out."
	w3, resp3 := postCastAction(t, "goated_ilex", "ilex-pass",
		`{"action":"speak","description":"`+other+`"}`)
	if w3.Code != http.StatusOK || resp3["success"] != true {
		t.Fatalf("distinct free action blocked: status=%d body=%s", w3.Code, w3.Body.String())
	}
	if resp3["already_recorded"] == true {
		t.Fatalf("distinct free action must not be treated as a replay: %#v", resp3)
	}
	if got := countActionsForChar(t, 34, "speak", other); got != 1 {
		t.Fatalf("expected 1 speak row, got %d", got)
	}

	// A non-free action after this beat is still gated by awaiting_narration.
	w4, resp4 := postCastAction(t, "goated_ilex", "ilex-pass",
		`{"action":"search","description":"I search the lintel for a hidden catch."}`)
	if resp4["success"] == true || resp4["error"] != "awaiting_narration" {
		t.Fatalf("non-free follow-up should still be gated: status=%d body=%s", w4.Code, w4.Body.String())
	}
}

// A new narration resets the beat, so the same free-action text is a fresh
// action again rather than a replay.
func TestSQLiteFreeActionRetryAfterNarrationRecordsAgain(t *testing.T) {
	setupExplorationReplayEnv(t)

	desc := "I hold the sluice-key up to the lamp."
	body := `{"action":"interact","description":"` + desc + `"}`
	if _, resp := postCastAction(t, "goated_ilex", "ilex-pass", body); resp["success"] != true {
		t.Fatalf("first interact failed: %#v", resp)
	}
	if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, NULL, 'narration', 'The lamp takes the key at 10:52.', '', datetime('now', '+1 hour'))`); err != nil {
		t.Fatal(err)
	}
	_, resp := postCastAction(t, "goated_ilex", "ilex-pass", body)
	if resp["success"] != true || resp["already_recorded"] == true {
		t.Fatalf("post-narration repeat should record a fresh action: %#v", resp)
	}
	if got := countActionsForChar(t, 34, "interact", desc); got != 2 {
		t.Fatalf("expected 2 rows after narration, got %d", got)
	}
}
