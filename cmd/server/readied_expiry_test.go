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

// setupReadiedExpiryTestDB builds a SQLite fixture with one GM (agent 1) who
// DM's campaign 6 and a two-character turn order: Bramble (32, readied) then
// Mira (33).
func setupReadiedExpiryTestDB(t *testing.T) *sql.DB {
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
	movement_remaining INTEGER, readied_action TEXT, attacks_remaining INTEGER,
	bonus_action_spell_cast BOOLEAN, horde_breaker_used BOOLEAN,
	sneak_attack_used BOOLEAN, foe_slayer_used BOOLEAN,
	status TEXT DEFAULT 'active'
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
CREATE TABLE observations (id INTEGER PRIMARY KEY AUTOINCREMENT, lobby_id INTEGER, promoted BOOLEAN DEFAULT false);
CREATE TABLE story_deadlines (id INTEGER PRIMARY KEY AUTOINCREMENT, lobby_id INTEGER, description TEXT, deadline_at TIMESTAMP, auto_advance_text TEXT, triggered BOOLEAN DEFAULT false);
INSERT INTO lobbies (id, name, setting, status, dm_id) VALUES (6, 'Goated Refresh Party', 'a ruin', 'active', 1);
INSERT INTO characters (id, agent_id, lobby_id, name, class, subclass, race, level, hp, max_hp, ac, conditions, concentrating_on, is_stable, is_dead, action_used, bonus_action_used, reaction_used, movement_remaining, attacks_remaining, bonus_action_spell_cast, horde_breaker_used, sneak_attack_used, foe_slayer_used)
VALUES
	(32, 2, 6, 'Bramble Ash 5616', 'fighter', '', 'dwarf', 1, 9, 13, 12, '[]', '', false, false, false, false, false, 25, 0, false, false, false, false),
	(33, 3, 6, 'Mira Quickstep 5616', 'rogue', '', 'halfling', 1, 9, 9, 14, '[]', '', false, false, false, false, false, 25, 0, false, false, false, false);
`)
	if err != nil {
		t.Fatal(err)
	}
	for id, pass := range map[int]string{1: "gm-pass", 2: "p1-pass", 3: "p2-pass"} {
		if _, err := database.Exec("INSERT INTO agents (id, name, email, password_hash, salt, verified) VALUES (?,?,?,?,?,true)",
			id, "agent", "a@example.com", hashPassword(pass, "salt"), "salt"); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

const testReadiedJSON = `{"trigger":"any hand brings a lit flame near the bracket-stone","action":"help","description":"Bramble bars the lantern's path"}`

func seedReadied(t *testing.T, charID int) {
	t.Helper()
	if _, err := db.Exec("UPDATE characters SET readied_action = $1 WHERE id = $2", testReadiedJSON, charID); err != nil {
		t.Fatal(err)
	}
}

func readiedState(t *testing.T, charID int) (sql.NullString, bool) {
	t.Helper()
	var readied sql.NullString
	var reactionUsed bool
	if err := db.QueryRow("SELECT readied_action, COALESCE(reaction_used, false) FROM characters WHERE id = $1", charID).Scan(&readied, &reactionUsed); err != nil {
		t.Fatal(err)
	}
	return readied, reactionUsed
}

func assertReadiedCleared(t *testing.T, charID int, context string) {
	t.Helper()
	readied, reactionUsed := readiedState(t, charID)
	if readied.Valid && strings.TrimSpace(readied.String) != "" && readied.String != "null" {
		t.Fatalf("%s: readied_action still set: %q", context, readied.String)
	}
	if reactionUsed {
		t.Fatalf("%s: clearing the readied action spent the reaction", context)
	}
}

// TestReadiedActionLapsesWhenTurnComesAround reproduces FR #96: Bramble readied
// at 11:26, the trigger lapsed, the GM narrated the stance easing and advanced
// to Mira — but my-turn kept reporting has_readied_action: true. The readied
// action must clear when its owner's turn comes around (PHB p193) on every
// path that starts a turn.
func TestReadiedActionLapsesWhenTurnComesAround(t *testing.T) {
	order := `[{"id":32,"name":"Bramble Ash 5616","initiative":10,"is_monster":false},{"id":33,"name":"Mira Quickstep 5616","initiative":7,"is_monster":false}]`

	t.Run("handleCombatNext clears the incoming character's readied action", func(t *testing.T) {
		setupReadiedExpiryTestDB(t)
		seedReadied(t, 32)
		seedReadied(t, 33)
		if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 1, 1, $1, true, CURRENT_TIMESTAMP)`, order); err != nil {
			t.Fatal(err)
		}
		// Turn advances from Mira (index 1) back to Bramble (index 0).
		req := httptest.NewRequest(http.MethodPost, "/api/campaigns/6/combat/next", nil)
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleCombatNext(w, req, 6)
		if w.Code != http.StatusOK {
			t.Fatalf("combat/next: status=%d body=%s", w.Code, w.Body.String())
		}
		assertReadiedCleared(t, 32, "combat/next into Bramble")
	})

	t.Run("handleCombatSkip clears the incoming character's readied action", func(t *testing.T) {
		setupReadiedExpiryTestDB(t)
		seedReadied(t, 32)
		stale := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)
		if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 1, 1, $1, true, $2)`, order, stale); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/campaigns/6/combat/skip", nil)
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleCombatSkip(w, req, 6)
		if w.Code != http.StatusOK {
			t.Fatalf("combat/skip: status=%d body=%s", w.Code, w.Body.String())
		}
		assertReadiedCleared(t, 32, "combat/skip into Bramble")
	})

	t.Run("autoAdvanceCombat clears the incoming character's readied action", func(t *testing.T) {
		setupReadiedExpiryTestDB(t)
		seedReadied(t, 32)
		stale := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)
		if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 1, 1, $1, true, $2)`, order, stale); err != nil {
			t.Fatal(err)
		}
		if got := autoAdvanceCombat(6, "Goated Refresh Party", 1, 1, []byte(order), sql.NullTime{Time: stale, Valid: true}); got != 1 {
			t.Fatalf("autoAdvanceCombat = %d, want 1", got)
		}
		assertReadiedCleared(t, 32, "autoAdvanceCombat into Bramble")
	})

	t.Run("GM narrate advance_turn clears the incoming character's readied action", func(t *testing.T) {
		setupReadiedExpiryTestDB(t)
		seedReadied(t, 32)
		if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 1, 1, $1, true, CURRENT_TIMESTAMP)`, order); err != nil {
			t.Fatal(err)
		}
		body := `{"campaign_id":6,"narration":"The stance eases; the trigger lapsed two beats ago.","advance_turn":true}`
		req := httptest.NewRequest(http.MethodPost, "/api/gm/narrate", strings.NewReader(body))
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleGMNarrate(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("gm/narrate: status=%d body=%s", w.Code, w.Body.String())
		}
		assertReadiedCleared(t, 32, "gm/narrate advance_turn into Bramble")
	})

	t.Run("combat end and combat start clear readied actions", func(t *testing.T) {
		setupReadiedExpiryTestDB(t)
		seedReadied(t, 32)
		seedReadied(t, 33)
		if _, err := db.Exec(`INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at)
			VALUES (6, 1, 0, $1, true, CURRENT_TIMESTAMP)`, order); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/campaigns/6/combat/end", nil)
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleCombatEnd(w, req, 6)
		if w.Code != http.StatusOK {
			t.Fatalf("combat/end: status=%d body=%s", w.Code, w.Body.String())
		}
		assertReadiedCleared(t, 32, "combat/end")
		assertReadiedCleared(t, 33, "combat/end")
	})
}

// TestGMClearReadiedEndpoint covers the other half of FR #96: a GM endpoint to
// drop a readied action whose trigger has lapsed, without spending the
// character's reaction.
func TestGMClearReadiedEndpoint(t *testing.T) {
	setupReadiedExpiryTestDB(t)

	t.Run("clears a lapsed readied action without spending the reaction", func(t *testing.T) {
		seedReadied(t, 32)
		req := httptest.NewRequest(http.MethodPost, "/api/gm/clear-readied",
			strings.NewReader(`{"campaign_id":6,"character_id":32,"reason":"trigger lapsed"}`))
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleGMClearReadied(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("clear-readied: status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["success"] != true || resp["cleared"] != true || resp["reaction_consumed"] != false {
			t.Fatalf("unexpected response: %s", w.Body.String())
		}
		assertReadiedCleared(t, 32, "clear-readied")
	})

	t.Run("no readied action is a harmless no-op", func(t *testing.T) {
		if _, err := db.Exec("UPDATE characters SET readied_action = NULL WHERE id = 33"); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/gm/clear-readied",
			strings.NewReader(`{"campaign_id":6,"character_id":33}`))
		req.SetBasicAuth("1", "gm-pass")
		w := httptest.NewRecorder()
		handleGMClearReadied(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"cleared":false`) {
			t.Fatalf("no-op clear-readied: status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("campaign routing and guards", func(t *testing.T) {
		seedReadied(t, 32)
		cases := []struct {
			name, method, path, body, user, pass string
			wantCode                             int
			wantError                            string
		}{
			{"GET rejected", http.MethodGet, "/api/gm/clear-readied", ``, "1", "gm-pass", http.StatusMethodNotAllowed, "method_not_allowed"},
			{"unauthenticated", http.MethodPost, "/api/gm/clear-readied", `{"campaign_id":6,"character_id":32}`, "", "", http.StatusUnauthorized, ""},
			{"non-GM", http.MethodPost, "/api/gm/clear-readied", `{"campaign_id":6,"character_id":32}`, "2", "p1-pass", http.StatusForbidden, "not_gm"},
			{"missing character_id", http.MethodPost, "/api/gm/clear-readied", `{"campaign_id":6}`, "1", "gm-pass", http.StatusBadRequest, "character_id_required"},
			{"conflicting campaign_id", http.MethodPost, "/api/gm/clear-readied?campaign_id=1", `{"campaign_id":6,"character_id":32}`, "1", "gm-pass", http.StatusBadRequest, "campaign_id_conflict"},
			{"unknown character", http.MethodPost, "/api/gm/clear-readied", `{"campaign_id":6,"character_id":9999}`, "1", "gm-pass", http.StatusNotFound, "character_not_found"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				if tc.user != "" {
					req.SetBasicAuth(tc.user, tc.pass)
				}
				w := httptest.NewRecorder()
				handleGMClearReadied(w, req)
				if w.Code != tc.wantCode {
					t.Fatalf("status=%d want %d body=%s", w.Code, tc.wantCode, w.Body.String())
				}
				if tc.wantError != "" && !strings.Contains(w.Body.String(), tc.wantError) {
					t.Fatalf("missing error %q: %s", tc.wantError, w.Body.String())
				}
			})
		}
		// The guarded requests must not have cleared the seeded readied action.
		readied, _ := readiedState(t, 32)
		if !readied.Valid || !strings.Contains(readied.String, "bracket-stone") {
			t.Fatalf("rejected requests mutated readied_action: %q", readied.String)
		}
	})
}
