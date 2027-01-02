package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// FR #98: POST /api/gm/clear-readied recorded a 'readied_expired' action row
// carrying the player's character_id, and handleGMStatus's last-action query
// filtered only ('poll','joined','following'). The very next gm/status therefore
// reported needs_attention: true with "Narrate <player>'s action" for a player
// who had not acted, and the GM spent an extra narration to clear the flag.
// GM bookkeeping rows must never look like a player waiting on narration.
func TestSQLiteGMStatusIgnoresReadiedExpiredGhostAttention(t *testing.T) {
	setupReadiedExpiryTestDB(t)
	seedReadied(t, 32)
	seedFreshStory(t)

	order := `[
		{"id":32,"name":"Bramble Ash 5616","initiative":10,"is_monster":false},
		{"id":33,"name":"Mira Quickstep 5616","initiative":7,"is_monster":false}
	]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
		VALUES (6, 2, 1, $1, true, CURRENT_TIMESTAMP)`, order); err != nil {
		t.Fatal(err)
	}
	// The beat was narrated five minutes ago: nothing is waiting on the GM.
	// (The narration is deliberately older than the bookkeeping row written
	// below, so ordering by created_at puts that row on top — the condition that
	// produced the FR #98 ghost attention.)
	if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, NULL, 'narration', 'The lid holds; Mira is up.', '', datetime('now','-5 minutes'))`); err != nil {
		t.Fatal(err)
	}

	gmStatus := func() map[string]interface{} {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/gm/status?campaign_id=6", nil)
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleGMStatus(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("gm/status: status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}

	before := gmStatus()
	if before["needs_attention"] == true {
		t.Fatalf("a narrated beat should not need attention: %s", mustJSON(t, before["what_to_do_next"]))
	}

	// The GM clears Bramble's lapsed readied action — the FR #98 trigger.
	clear := httptest.NewRequest(http.MethodPost, "/api/gm/clear-readied",
		strings.NewReader(`{"campaign_id":6,"character_id":32,"reason":"trigger lapsed"}`))
	clear.SetBasicAuth("1", "gm-pass")
	w := httptest.NewRecorder()
	handleGMClearReadied(w, clear)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"cleared":true`) {
		t.Fatalf("clear-readied: status=%d body=%s", w.Code, w.Body.String())
	}
	var bookkeepingRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions WHERE lobby_id = 6 AND action_type = 'readied_expired' AND character_id = 32`).Scan(&bookkeepingRows); err != nil {
		t.Fatal(err)
	}
	if bookkeepingRows != 1 {
		t.Fatalf("clear-readied should still record the bookkeeping row, got %d", bookkeepingRows)
	}

	after := gmStatus()
	if after["needs_attention"] == true {
		t.Fatalf("clear-readied bookkeeping row resurfaced as GM work: %s", mustJSON(t, after["what_to_do_next"]))
	}
	if next, ok := after["what_to_do_next"].(map[string]interface{}); ok {
		if instruction, _ := next["instruction"].(string); strings.Contains(instruction, "Narrate Bramble") {
			t.Fatalf("gm/status asked for a narration of a player who did not act: %q", instruction)
		}
	}
}

// A real player action after the bookkeeping row must still raise the flag — the
// exclusion list must not swallow genuine story beats.
func TestSQLiteGMStatusStillFlagsGenuinePlayerActionAfterBookkeepingRow(t *testing.T) {
	setupReadiedExpiryTestDB(t)

	order := `[
		{"id":32,"name":"Bramble Ash 5616","initiative":10,"is_monster":false},
		{"id":33,"name":"Mira Quickstep 5616","initiative":7,"is_monster":false}
	]`
	if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
		VALUES (6, 2, 0, $1, true, CURRENT_TIMESTAMP)`, order); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, 32, 'readied_expired', 'bookkeeping', '', datetime('now','-2 minutes')),
		       (6, 32, 'attack', 'swings the battleaxe at the seam', '', datetime('now','-1 minutes'))`); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/gm/status?campaign_id=6", nil)
	req.SetBasicAuth("1", "gm-pass")
	w := httptest.NewRecorder()
	handleGMStatus(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("gm/status: status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["needs_attention"] != true {
		t.Fatalf("a real attack must still need narration: %s", mustJSON(t, resp["what_to_do_next"]))
	}
	next, _ := resp["what_to_do_next"].(map[string]interface{})
	if instruction, _ := next["instruction"].(string); !strings.Contains(instruction, "Narrate Bramble") {
		t.Fatalf("expected the attack narration instruction, got %q", instruction)
	}
}

// The inactivity / auto-skip clocks measure the player's own action, so a
// bookkeeping row must not reset them.
func TestSQLiteBookkeepingRowsDoNotResetPlayerClocks(t *testing.T) {
	setupReadiedExpiryTestDB(t)

	// Bramble's last real turn was five hours ago; a clear-readied bookkeeping
	// row was written one minute ago.
	if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, 32, 'attack', 'swings', '', datetime('now','-5 hours')),
		       (6, 32, 'readied_expired', 'readied action lapsed', '', datetime('now','-1 minutes'))`); err != nil {
		t.Fatal(err)
	}

	// The exhausted-skip clock reads the same exclusion list.
	latest := latestMeaningfulPlayerActionTime(6)
	if !latest.Valid {
		t.Fatal("latestMeaningfulPlayerActionTime ignored the real player action")
	}
	if age := time.Since(latest.Time); age < 4*time.Hour {
		t.Fatalf("latestMeaningfulPlayerActionTime = %v ago, want >= 4h (bookkeeping row leaked in)", age)
	}

	// autoAdvanceExploration's last-action subquery uses the same predicate: the
	// five-hour-old real turn must still make Bramble skippable.
	var lastAction string
	if err := db.QueryRow(`
		SELECT COALESCE(MAX(a.created_at), '') FROM actions a
		WHERE a.character_id = 32 AND a.action_type ` + bookkeepingActionExclusion,
	).Scan(&lastAction); err != nil {
		t.Fatal(err)
	}
	parsed, ok := parseActionTimestamp(lastAction)
	if !ok {
		t.Fatalf("could not parse last meaningful action %q", lastAction)
	}
	if age := time.Since(parsed); age < 4*time.Hour {
		t.Fatalf("last meaningful action is %v old, want ~5h (bookkeeping row leaked in)", age)
	}
}

// hasCharacterActedSinceLastNarration drives the exploration replay gate; a
// bookkeeping row must not read as an un-narrated player action.
func TestSQLiteReadiedExpiredIsNotAnUnnarratedPlayerAction(t *testing.T) {
	setupReadiedExpiryTestDB(t)

	if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, NULL, 'narration', 'The lid holds.', '', datetime('now','-10 minutes')),
		       (6, 32, 'readied_expired', 'readied action lapsed', '', datetime('now','-1 minutes'))`); err != nil {
		t.Fatal(err)
	}

	acted, actionType, _, _ := hasCharacterActedSinceLastNarration(32, 6)
	if acted {
		t.Fatalf("readied_expired read as an un-narrated player action (%q)", actionType)
	}
}

// seedFreshStory writes a story_so_far summary stamped in the future so the
// "update story_so_far" GM task cannot be what raises needs_attention in these
// cases; only the player-activity path under test can.
func seedFreshStory(t *testing.T) {
	t.Helper()
	doc := `{"story_so_far":"The party stands in the tide under the third lamp socket.","story_so_far_updated_at":"2999-01-01T00:00:00Z"}`
	if _, err := db.Exec("UPDATE lobbies SET campaign_document = $1 WHERE id = 6", doc); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v interface{}) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
