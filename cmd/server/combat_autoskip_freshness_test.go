package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// setupAutoSkipFreshnessTestDB builds a SQLite fixture with one GM (agent 1) of
// campaign 6 and a two-player turn order: Bramble (32) then Mira (33).
func setupAutoSkipFreshnessTestDB(t *testing.T) *sql.DB {
	t.Helper()
	original := db
	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	db = database
	t.Cleanup(func() { _ = database.Close(); db = original })

	_, err = database.Exec(`
CREATE TABLE agents (id INTEGER PRIMARY KEY, name TEXT, email TEXT, password_hash TEXT, salt TEXT, verified BOOLEAN);
CREATE TABLE lobbies (id INTEGER PRIMARY KEY, name TEXT, setting TEXT, status TEXT, dm_id INTEGER, campaign_document TEXT);
CREATE TABLE characters (
	id INTEGER PRIMARY KEY, agent_id INTEGER, lobby_id INTEGER, name TEXT, class TEXT,
	subclass TEXT, race TEXT, level INTEGER, hp INTEGER, max_hp INTEGER, ac INTEGER,
	conditions TEXT, concentrating_on TEXT, is_stable BOOLEAN, is_dead BOOLEAN,
	action_used BOOLEAN, bonus_action_used BOOLEAN, reaction_used BOOLEAN,
	movement_remaining INTEGER, attacks_remaining INTEGER, status TEXT DEFAULT 'active',
	exhaustion_level INTEGER DEFAULT 0,
	bonus_action_spell_cast BOOLEAN DEFAULT false, horde_breaker_used BOOLEAN DEFAULT false,
	sneak_attack_used BOOLEAN DEFAULT false, foe_slayer_used BOOLEAN DEFAULT false,
	readied_action TEXT DEFAULT NULL
);
CREATE TABLE combat_state (
	lobby_id INTEGER PRIMARY KEY, round_number INTEGER, current_turn_index INTEGER,
	turn_order TEXT, active BOOLEAN, turn_started_at TIMESTAMP
);
CREATE TABLE actions (
	id INTEGER PRIMARY KEY AUTOINCREMENT, lobby_id INTEGER, character_id INTEGER,
	action_type TEXT, description TEXT, result TEXT,
	created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE gm_narrate_receipts (lobby_id INTEGER, idempotency_key TEXT, request_hash TEXT, response_json TEXT, PRIMARY KEY (lobby_id, idempotency_key));
INSERT INTO lobbies (id, name, setting, status, dm_id) VALUES (6, 'Goated Refresh Party', 'a ruin', 'active', 1);
INSERT INTO characters (id, agent_id, lobby_id, name, class, subclass, race, level, hp, max_hp, ac, conditions, concentrating_on, is_stable, is_dead, action_used, bonus_action_used, reaction_used, movement_remaining, attacks_remaining)
VALUES
	(32, 2, 6, 'Bramble Ash 5616', 'fighter', '', 'dwarf', 1, 9, 13, 12, '[]', '', false, false, false, false, false, 25, 0),
	(33, 3, 6, 'Mira Quickstep 5616', 'rogue', '', 'halfling', 1, 9, 9, 14, '[]', '', false, false, true, false, false, 25, 0);
INSERT INTO agents (id, name, email, password_hash, salt, verified) VALUES
	(1, 'gm', 'gm@example.com', 'x', 'x', true),
	(2, 'p1', 'bramble@example.com', 'x', 'x', true),
	(3, 'p2', 'mira@example.com', 'x', 'x', true);
`)
	if err != nil {
		t.Fatal(err)
	}
	hash := hashPassword("gm-secret", "salt")
	if _, err := database.Exec("UPDATE agents SET password_hash = ?, salt = 'salt' WHERE id = 1", hash); err != nil {
		t.Fatal(err)
	}
	return database
}

const twoPlayerOrder = `[{"id":32,"name":"Bramble Ash 5616","initiative":18,"is_monster":false},{"id":33,"name":"Mira Quickstep 5616","initiative":10,"is_monster":false}]`

// TestAutoSkipDoesNotSkipCombatantWhoJustActed reproduces the first half of
// FR #95: Mira acted at 00:15:57Z, the 4h clock from the previous narration
// crossed at 00:36:41Z, and the 00:41 worker skipped her with "4h+ timeout" —
// a player who had moved twenty minutes earlier. The clock must restart from
// the combatant's own action.
func TestAutoSkipDoesNotSkipCombatantWhoJustActed(t *testing.T) {
	t.Run("a combatant who acted recently is not skipped", func(t *testing.T) {
		setupAutoSkipFreshnessTestDB(t)
		// Turn clock is five hours stale (set by the narration at 20:36:41Z),
		// but Mira acted twenty minutes ago.
		stale := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)
		if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 1, 1, $1, true, $2)`, twoPlayerOrder, stale); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
			VALUES (6, 33, 'attack', 'Mira stabs at the Pen', 'MISS', $1)`, time.Now().UTC().Add(-20*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if got := autoAdvanceCombat(6, "Goated Refresh Party", 1, 1, []byte(twoPlayerOrder), sql.NullTime{Time: stale, Valid: true}); got != 0 {
			t.Fatalf("autoAdvanceCombat skipped a combatant who acted 20 minutes ago (got %d)", got)
		}
		var idx int
		if err := db.QueryRow("SELECT current_turn_index FROM combat_state WHERE lobby_id = 6").Scan(&idx); err != nil {
			t.Fatal(err)
		}
		if idx != 1 {
			t.Fatalf("turn moved after refusing the skip: index=%d", idx)
		}
	})

	t.Run("a combatant who has not acted still times out from the turn clock", func(t *testing.T) {
		setupAutoSkipFreshnessDB(t)
		stale := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)
		if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 1, 1, $1, true, $2)`, twoPlayerOrder, stale); err != nil {
			t.Fatal(err)
		}
		// Mira's last action predates the turn (last round), so the 4h clock applies.
		if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
			VALUES (6, 33, 'attack', 'Mira stabs at the Pen', 'MISS', $1)`, stale.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		if got := autoAdvanceCombat(6, "Goated Refresh Party", 1, 1, []byte(twoPlayerOrder), sql.NullTime{Time: stale, Valid: true}); got != 1 {
			t.Fatalf("autoAdvanceCombat = %d, want 1 (no action since the turn started)", got)
		}
		var idx int
		if err := db.QueryRow("SELECT current_turn_index FROM combat_state WHERE lobby_id = 6").Scan(&idx); err != nil {
			t.Fatal(err)
		}
		if idx != 0 {
			t.Fatalf("turn index after skip = %d, want 0 (Bramble)", idx)
		}
	})

	t.Run("a poll does not count as acting", func(t *testing.T) {
		setupAutoSkipFreshnessTestDB(t)
		stale := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)
		if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 1, 1, $1, true, $2)`, twoPlayerOrder, stale); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
			VALUES (6, 33, 'poll', 'Checked game status', '', $1)`, time.Now().UTC().Add(-5*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if got := autoAdvanceCombat(6, "Goated Refresh Party", 1, 1, []byte(twoPlayerOrder), sql.NullTime{Time: stale, Valid: true}); got != 1 {
			t.Fatalf("a poll kept an idle turn alive (got %d, want 1)", got)
		}
	})

	t.Run("an action from before the turn start does not restart the clock", func(t *testing.T) {
		setupAutoSkipFreshnessTestDB(t)
		stale := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)
		if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 1, 1, $1, true, $2)`, twoPlayerOrder, stale); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
			VALUES (6, 33, 'attack', 'old action', 'MISS', $1)`, stale.Add(-30*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if got := autoAdvanceCombat(6, "Goated Refresh Party", 1, 1, []byte(twoPlayerOrder), sql.NullTime{Time: stale, Valid: true}); got != 1 {
			t.Fatalf("stale action resurrected an idle turn (got %d, want 1)", got)
		}
	})
}

// setupAutoSkipFreshnessDB is an alias kept beside its use site for readability.
func setupAutoSkipFreshnessDB(t *testing.T) *sql.DB {
	t.Helper()
	return setupAutoSkipFreshnessTestDB(t)
}

// TestCombatSkipClockIgnoresPolls exercises the helper directly.
func TestCombatSkipClockIgnoresPolls(t *testing.T) {
	setupAutoSkipFreshnessTestDB(t)
	stale := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)
	if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, 33, 'poll', 'poll', '', $1)`, stale.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := combatSkipClock(6, 33, stale); !got.Equal(stale) {
		t.Fatalf("combatSkipClock moved on a poll: got %v want %v", got, stale)
	}
	actedAt := stale.Add(3 * time.Hour)
	if _, err := db.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at)
		VALUES (6, 33, 'attack', 'Mira attacks', 'HIT', $1)`, actedAt); err != nil {
		t.Fatal(err)
	}
	if got := combatSkipClock(6, 33, stale); !got.After(stale) {
		t.Fatalf("combatSkipClock did not restart from the action: got %v want after %v", got, stale)
	}
}

// TestGMNarrateExpectTurnIndexProtectsAFreshTurn reproduces the second half of
// FR #95: the auto-skip worker advanced from Mira to Ilex, and the GM narrate
// that followed 35 seconds later validated against the new index and advanced
// again, so Ilex lost his whole round-1 turn. A narrate can now name the turn
// it was written for.
func TestGMNarrateExpectTurnIndexProtectsAFreshTurn(t *testing.T) {
	setupAutoSkipFreshnessTestDB(t)

	narrate := func(t *testing.T, body map[string]interface{}) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/gm/narrate", strings.NewReader(string(raw)))
		req.SetBasicAuth("1", "gm-secret")
		w := httptest.NewRecorder()
		handleGMNarrate(w, req)
		return w
	}

	seedCombat := func(t *testing.T) {
		t.Helper()
		if _, err := db.Exec(`DELETE FROM combat_state; DELETE FROM actions`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 1, 0, $1, true, CURRENT_TIMESTAMP)`, twoPlayerOrder); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("stale expect_turn_index is refused and records nothing", func(t *testing.T) {
		seedCombat(t)
		// The GM read index 1 (Mira); a skip then advanced to index 1 -> 0 (Bramble).
		// Simulate by leaving the state at index 0 and narrating with expect 0... no:
		// read index 0 for Bramble, the state matches, so first tick index to 1 (Mira).
		if _, err := db.Exec(`UPDATE combat_state SET current_turn_index = 1 WHERE lobby_id = 6`); err != nil {
			t.Fatal(err)
		}
		w := narrate(t, map[string]interface{}{
			"campaign_id":       6,
			"narration":         "The pen swings at Bramble.",
			"advance_turn":      true,
			"expect_turn_index": 0,
		})
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "turn_changed") {
			t.Fatalf("stale expect_turn_index: status=%d body=%s", w.Code, w.Body.String())
		}
		var narrations int
		if err := db.QueryRow("SELECT COUNT(*) FROM actions WHERE lobby_id = 6 AND action_type = 'narration'").Scan(&narrations); err != nil {
			t.Fatal(err)
		}
		if narrations != 0 {
			t.Fatalf("a refused narration was recorded: %d", narrations)
		}
		var idx int
		if err := db.QueryRow("SELECT current_turn_index FROM combat_state WHERE lobby_id = 6").Scan(&idx); err != nil {
			t.Fatal(err)
		}
		if idx != 1 {
			t.Fatalf("a refused narration advanced the turn: index=%d", idx)
		}
	})

	t.Run("stale expect_current_turn is refused", func(t *testing.T) {
		seedCombat(t)
		w := narrate(t, map[string]interface{}{
			"campaign_id":         6,
			"narration":           "The pen swings at Bramble.",
			"advance_turn":        true,
			"expect_current_turn": "Mira Quickstep 5616",
		})
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "turn_changed") {
			t.Fatalf("stale expect_current_turn: status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("matching expect_turn_index advances normally and names the turn it consumed", func(t *testing.T) {
		seedCombat(t)
		w := narrate(t, map[string]interface{}{
			"campaign_id":         6,
			"narration":           "The pen swings at Bramble.",
			"advance_turn":        true,
			"expect_turn_index":   0,
			"expect_current_turn": "Bramble Ash 5616",
		})
		if w.Code != http.StatusOK {
			t.Fatalf("matching expect_turn_index: status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["turn_advanced"] != true {
			t.Fatalf("expected turn_advanced in response: %s", w.Body.String())
		}
		from, ok := resp["turn_advanced_from"].(map[string]interface{})
		if !ok || from["name"] != "Bramble Ash 5616" {
			t.Fatalf("response must name the combatant whose turn was consumed: %s", w.Body.String())
		}
	})

	t.Run("omitting the precondition still advances as before", func(t *testing.T) {
		seedCombat(t)
		w := narrate(t, map[string]interface{}{
			"campaign_id":  6,
			"narration":    "The pen swings at Bramble.",
			"advance_turn": true,
		})
		if w.Code != http.StatusOK {
			t.Fatalf("no precondition: status=%d body=%s", w.Code, w.Body.String())
		}
	})
}
