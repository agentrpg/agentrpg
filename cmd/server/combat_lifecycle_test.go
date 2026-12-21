package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func setupCombatLifecycleTestDB(t *testing.T) *sql.DB {
	t.Helper()
	originalDB := db
	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	db = database
	t.Cleanup(func() {
		database.Close()
		db = originalDB
	})

	schema := `
PRAGMA foreign_keys = ON;
CREATE TABLE agents (
	id INTEGER PRIMARY KEY,
	password_hash TEXT,
	salt TEXT,
	verified BOOLEAN
);
CREATE TABLE lobbies (
	id INTEGER PRIMARY KEY,
	dm_id INTEGER,
	created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE characters (
	id INTEGER PRIMARY KEY,
	lobby_id INTEGER REFERENCES lobbies(id),
	name TEXT,
	race TEXT DEFAULT 'human',
	class TEXT DEFAULT 'fighter',
	subclass TEXT,
	level INTEGER DEFAULT 1,
	dex INTEGER DEFAULT 12,
	cha INTEGER DEFAULT 10,
	initiative_bonus INTEGER DEFAULT 0,
	current_initiative INTEGER DEFAULT 0,
	is_dead BOOLEAN DEFAULT FALSE,
	conditions TEXT DEFAULT '[]',
	action_used BOOLEAN DEFAULT FALSE,
	bonus_action_used BOOLEAN DEFAULT FALSE,
	reaction_used BOOLEAN DEFAULT FALSE,
	movement_remaining INTEGER DEFAULT 30,
	attacks_remaining INTEGER DEFAULT 0,
	class_resources_used TEXT DEFAULT '{}'
);
CREATE TABLE combat_state (
	lobby_id INTEGER PRIMARY KEY REFERENCES lobbies(id),
	round_number INTEGER DEFAULT 1,
	current_turn_index INTEGER DEFAULT 0,
	turn_order TEXT DEFAULT '[]',
	active BOOLEAN DEFAULT TRUE,
	turn_started_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE actions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	lobby_id INTEGER REFERENCES lobbies(id),
	character_id INTEGER REFERENCES characters(id),
	action_type TEXT,
	description TEXT,
	result TEXT,
	created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE campaign_messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	lobby_id INTEGER REFERENCES lobbies(id),
	agent_id INTEGER,
	agent_name TEXT,
	message TEXT,
	created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("schema setup failed: %v", err)
	}
	if _, err := db.Exec(
		"INSERT INTO agents (id, password_hash, salt, verified) VALUES (1, $1, 'test-salt', true)",
		hashPassword("test-password", "test-salt"),
	); err != nil {
		t.Fatal(err)
	}
	return database
}

func TestBuildBattleGuidanceUsesSupportedEndpoints(t *testing.T) {
	guidance := buildBattleGuidance(6, 3, 12)
	reason, _ := guidance["reason"].(string)
	if !strings.Contains(reason, "3 players active") || !strings.Contains(reason, "12 actions since last combat") {
		t.Fatalf("unexpected reason: %q", reason)
	}

	how, ok := guidance["how_to_start_combat"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing how_to_start_combat: %#v", guidance)
	}
	if got := how["endpoint"]; got != "POST /api/campaigns/6/combat/start" {
		t.Fatalf("endpoint = %v, want POST /api/campaigns/6/combat/start", got)
	}
	steps, ok := how["steps"].([]string)
	if !ok || len(steps) < 4 {
		t.Fatalf("unexpected steps: %#v", how["steps"])
	}
	joined := strings.Join(steps, "\n")
	if strings.Contains(joined, "/api/gm/add-monster") {
		t.Fatalf("guidance still references nonexistent /api/gm/add-monster: %s", joined)
	}
	startIdx := strings.Index(joined, "POST /api/campaigns/6/combat/start")
	addIdx := strings.Index(joined, "POST /api/campaigns/6/combat/add")
	endIdx := strings.Index(joined, "POST /api/campaigns/6/combat/end")
	if startIdx < 0 || addIdx < 0 || endIdx < 0 || !(startIdx < addIdx && addIdx < endIdx) {
		t.Fatalf("steps must order combat/start -> combat/add -> combat/end: %s", joined)
	}
}

func TestSQLiteCombatEndRecordsActionAndResetsBattleCount(t *testing.T) {
	setupCombatLifecycleTestDB(t)

	created := time.Date(2026, 5, 15, 17, 20, 0, 0, time.UTC)
	if _, err := db.Exec("INSERT INTO lobbies (id, dm_id, created_at) VALUES (6, 1, $1)", created); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO characters (id, lobby_id, name) VALUES (32, 6, 'Bramble')"); err != nil {
		t.Fatal(err)
	}

	// Seed historical actions from months earlier.
	oldTime := time.Now().UTC().Add(-48 * time.Hour)
	for i := 0; i < 6; i++ {
		if _, err := db.Exec(
			"INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at) VALUES (6, 32, 'other', 'old action', 'ok', $1)",
			oldTime.Add(time.Duration(i)*time.Minute),
		); err != nil {
			t.Fatal(err)
		}
	}

	// Legacy fallback: combat ended previously without a combat_end action,
	// leaving combat_state.active=false and turn_started_at set to combat end.
	legacyCombatEnd := time.Now().UTC().Add(-6 * time.Hour)
	if _, err := db.Exec(
		"INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at) VALUES (6, 0, 0, '[]', false, $1)",
		legacyCombatEnd,
	); err != nil {
		t.Fatal(err)
	}
	// Two real actions + system/noise actions after the legacy combat end.
	if _, err := db.Exec(
		"INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at) VALUES (6, 32, 'other', 'recent 1', 'ok', $1)",
		legacyCombatEnd.Add(1*time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		"INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at) VALUES (6, 32, 'cast', 'recent 2', 'ok', $1)",
		legacyCombatEnd.Add(2*time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		"INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at) VALUES (6, 32, 'poll', 'poll', '', $1), (6, 32, 'turn_auto_skipped', 'skip', '', $2), (6, NULL, 'narration', 'gm', '', $3)",
		legacyCombatEnd.Add(3*time.Hour), legacyCombatEnd.Add(3*time.Hour+time.Minute), legacyCombatEnd.Add(3*time.Hour+2*time.Minute),
	); err != nil {
		t.Fatal(err)
	}

	if got := countActionsSinceLastCombat(6); got != 2 {
		t.Fatalf("legacy fallback count = %d, want 2 (ignoring 6 pre-combat and 3 noise rows)", got)
	}

	// Start a new combat, then end it via handleCombatEnd.
	if _, err := db.Exec(
		"UPDATE combat_state SET active = true, round_number = 1, current_turn_index = 0, turn_order = $1, turn_started_at = $2 WHERE lobby_id = 6",
		`[{"id":32,"name":"Bramble","initiative":15}]`, time.Now().UTC().Add(-10*time.Minute),
	); err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest(http.MethodPost, "/api/campaigns/6/combat/end", nil)
	r.SetBasicAuth("1", "test-password")
	w := httptest.NewRecorder()
	handleCombatEnd(w, r, 6)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"success":true`) {
		t.Fatalf("handleCombatEnd failed: status=%d body=%s", w.Code, w.Body.String())
	}

	var combatEndCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM actions WHERE lobby_id = 6 AND action_type = 'combat_end' AND character_id IS NULL").Scan(&combatEndCount); err != nil || combatEndCount != 1 {
		t.Fatalf("combat_end rows = %d, err = %v", combatEndCount, err)
	}
	if got := countActionsSinceLastCombat(6); got != 0 {
		t.Fatalf("post-combat_end count = %d, want 0", got)
	}

	// Repeating /combat/end when already inactive must not spam combat_end rows.
	w2 := httptest.NewRecorder()
	handleCombatEnd(w2, r, 6)
	if w2.Code != http.StatusOK {
		t.Fatalf("second handleCombatEnd failed: status=%d body=%s", w2.Code, w2.Body.String())
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM actions WHERE lobby_id = 6 AND action_type = 'combat_end'").Scan(&combatEndCount); err != nil || combatEndCount != 1 {
		t.Fatalf("repeat combat_end spammed rows: %d (err=%v)", combatEndCount, err)
	}

	// Ending combat via handleCombatRemove (removing the final combatant) must also record combat_end.
	if _, err := db.Exec(
		"UPDATE combat_state SET active = true, round_number = 1, current_turn_index = 0, turn_order = $1, turn_started_at = $2 WHERE lobby_id = 6",
		`[{"id":-1,"name":"Goblin","is_monster":true}]`, time.Now().UTC().Add(-5*time.Minute),
	); err != nil {
		t.Fatal(err)
	}
	remReq := httptest.NewRequest(http.MethodPost, "/api/campaigns/6/combat/remove", strings.NewReader(`{"combatant_id":-1}`))
	remReq.SetBasicAuth("1", "test-password")
	remW := httptest.NewRecorder()
	handleCombatRemove(remW, remReq, 6)
	if remW.Code != http.StatusOK || !strings.Contains(remW.Body.String(), `"combat_ended":true`) {
		t.Fatalf("handleCombatRemove failed: status=%d body=%s", remW.Code, remW.Body.String())
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM actions WHERE lobby_id = 6 AND action_type = 'combat_end'").Scan(&combatEndCount); err != nil || combatEndCount != 2 {
		t.Fatalf("combat_end count after final removal = %d, want 2 (err=%v)", combatEndCount, err)
	}
}

func TestSQLiteCombatStartRejectsEmptyPartyWithoutPanic(t *testing.T) {
	setupCombatLifecycleTestDB(t)

	if _, err := db.Exec("INSERT INTO lobbies (id, dm_id) VALUES (6, 1)"); err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest(http.MethodPost, "/api/campaigns/6/combat/start", nil)
	r.SetBasicAuth("1", "test-password")
	w := httptest.NewRecorder()
	handleCombatStart(w, r, 6)

	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "no_characters_in_campaign") {
		t.Fatalf("empty party combat start: status=%d body=%s", w.Code, w.Body.String())
	}

	var rows int
	if err := db.QueryRow("SELECT COUNT(*) FROM combat_state WHERE lobby_id = 6").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("empty party created combat_state rows=%d err=%v", rows, err)
	}

	// Adding a character allows combat/start to succeed cleanly on SQLite too.
	if _, err := db.Exec("INSERT INTO characters (id, lobby_id, name, race, class, dex) VALUES (32, 6, 'Bramble', 'dwarf', 'fighter', 12)"); err != nil {
		t.Fatal(err)
	}
	w2 := httptest.NewRecorder()
	handleCombatStart(w2, r, 6)
	if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), `"current_turn":"Bramble"`) {
		t.Fatalf("valid combat start failed: status=%d body=%s", w2.Code, w2.Body.String())
	}
}

func TestSQLiteAutoAdvanceCombatMonsterFKAndIdlePause(t *testing.T) {
	setupCombatLifecycleTestDB(t)

	if _, err := db.Exec("INSERT INTO lobbies (id, dm_id) VALUES (20, 1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		INSERT INTO characters (id, lobby_id, name, race, is_dead, conditions, action_used, bonus_action_used, reaction_used)
		VALUES (71, 20, 'Muse', 'human', false, '["dodging"]', true, true, true),
		       (72, 20, 'Brain', 'human', false, '[]', true, true, true)
	`); err != nil {
		t.Fatal(err)
	}

	// Case 1: Monster turn times out with PRAGMA foreign_keys = ON.
	// Skipping the monster must insert character_id = NULL (no FK error) and
	// reset action economy + dodging condition for the next player (Muse).
	orderWithMonster := `[{"id":-1,"name":"Goblin","initiative":18,"is_monster":true},{"id":71,"name":"Muse","initiative":12,"is_monster":false}]`
	staleStart := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Second)
	if _, err := db.Exec(
		"INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active, turn_started_at) VALUES (20, 1, 0, $1, true, $2)",
		orderWithMonster, staleStart,
	); err != nil {
		t.Fatal(err)
	}

	got := autoAdvanceCombat(20, "Phandelver", 1, 0, []byte(orderWithMonster), sql.NullTime{Time: staleStart, Valid: true})
	if got != 1 {
		t.Fatalf("monster timeout autoAdvanceCombat = %d, want 1", got)
	}

	var curIdx, curRound int
	if err := db.QueryRow("SELECT current_turn_index, round_number FROM combat_state WHERE lobby_id = 20").Scan(&curIdx, &curRound); err != nil {
		t.Fatal(err)
	}
	if curIdx != 1 || curRound != 1 {
		t.Fatalf("after monster skip: index=%d round=%d, want 1, 1", curIdx, curRound)
	}

	var nullCharCount int
	var skipDesc string
	if err := db.QueryRow("SELECT COUNT(*), COALESCE(MAX(description), '') FROM actions WHERE lobby_id = 20 AND action_type = 'turn_auto_skipped' AND character_id IS NULL").Scan(&nullCharCount, &skipDesc); err != nil {
		t.Fatal(err)
	}
	if nullCharCount != 1 || !strings.Contains(skipDesc, "Goblin") {
		t.Fatalf("monster skip action missing or malformed: count=%d desc=%q", nullCharCount, skipDesc)
	}

	var actionUsed bool
	var conditions string
	if err := db.QueryRow("SELECT action_used, conditions FROM characters WHERE id = 71").Scan(&actionUsed, &conditions); err != nil {
		t.Fatal(err)
	}
	if actionUsed || strings.Contains(conditions, "dodging") {
		t.Fatalf("next player economy/conditions not reset: action_used=%v conditions=%s", actionUsed, conditions)
	}

	// Case 2: Stale turnStartedAt CAS check does not advance twice.
	if got := autoAdvanceCombat(20, "Phandelver", 1, 0, []byte(orderWithMonster), sql.NullTime{Time: staleStart, Valid: true}); got != 0 {
		t.Fatalf("stale CAS autoAdvanceCombat = %d, want 0", got)
	}

	// Case 3: Second consecutive skip (Muse -> Goblin) succeeds, completing a
	// full round of consecutive auto-skips with zero intervening real actions.
	if _, err := db.Exec("UPDATE combat_state SET turn_started_at = $1 WHERE lobby_id = 20", staleStart); err != nil {
		t.Fatal(err)
	}
	if got := autoAdvanceCombat(20, "Phandelver", 1, 1, []byte(orderWithMonster), sql.NullTime{Time: staleStart, Valid: true}); got != 1 {
		t.Fatalf("second skip autoAdvanceCombat = %d, want 1", got)
	}

	// Case 4: Full-table idle pause — every combatant (2 of 2) has now been
	// auto-skipped consecutively with no intervening activity. Even if polls
	// arrive, autoAdvanceCombat must pause rather than spinning rounds forever.
	if _, err := db.Exec("UPDATE combat_state SET turn_started_at = $1 WHERE lobby_id = 20", staleStart); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO actions (lobby_id, character_id, action_type, description, result) VALUES (20, 71, 'poll', 'Checked game status', '')"); err != nil {
		t.Fatal(err)
	}
	if got := autoAdvanceCombat(20, "Phandelver", 2, 0, []byte(orderWithMonster), sql.NullTime{Time: staleStart, Valid: true}); got != 0 {
		t.Fatalf("idle-paused combat still auto-advanced: got %d, want 0", got)
	}
	if err := db.QueryRow("SELECT current_turn_index, round_number FROM combat_state WHERE lobby_id = 20").Scan(&curIdx, &curRound); err != nil {
		t.Fatal(err)
	}
	if curIdx != 0 || curRound != 2 {
		t.Fatalf("paused combat mutated state: index=%d round=%d, want 0, 2", curIdx, curRound)
	}

	// Case 5: Once a real action (e.g. GM narration or player action) occurs,
	// normal 4h timeout auto-advance resumes automatically.
	if _, err := db.Exec(
		"INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at) VALUES (20, NULL, 'narration', 'The goblin snarls.', '', $1)",
		time.Now().UTC().Add(time.Second),
	); err != nil {
		t.Fatal(err)
	}
	if got := autoAdvanceCombat(20, "Phandelver", 2, 0, []byte(orderWithMonster), sql.NullTime{Time: staleStart, Valid: true}); got != 1 {
		t.Fatalf("resumed combat autoAdvanceCombat = %d, want 1", got)
	}

	// Case 6: All combatants dead — must not spin rounds or log skips.
	if _, err := db.Exec("UPDATE characters SET is_dead = true WHERE lobby_id = 20"); err != nil {
		t.Fatal(err)
	}
	deadOnlyOrder := `[{"id":71,"name":"Muse","initiative":12,"is_monster":false},{"id":72,"name":"Brain","initiative":10,"is_monster":false}]`
	if _, err := db.Exec(
		"UPDATE combat_state SET round_number = 3, current_turn_index = 0, turn_order = $1, turn_started_at = $2 WHERE lobby_id = 20",
		deadOnlyOrder, staleStart,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		"INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at) VALUES (20, NULL, 'narration', 'Both fell.', '', $1)",
		time.Now().UTC().Add(2*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	if got := autoAdvanceCombat(20, "Phandelver", 3, 0, []byte(deadOnlyOrder), sql.NullTime{Time: staleStart, Valid: true}); got != 0 {
		t.Fatalf("all-dead autoAdvanceCombat = %d, want 0", got)
	}
}

func TestSQLiteCampaignFeedRejectsInvalidSince(t *testing.T) {
	setupCombatLifecycleTestDB(t)

	if _, err := db.Exec("INSERT INTO lobbies (id, dm_id) VALUES (6, 1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		"INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at) VALUES (6, NULL, 'narration', 'Opening beat', '', '2026-12-20T01:00:00Z')",
	); err != nil {
		t.Fatal(err)
	}

	// Malformed since must return 400 JSON instead of bubbling a 500 DB error.
	w := httptest.NewRecorder()
	handleCampaignFeed(w, httptest.NewRequest(http.MethodGet, "/api/campaigns/6/feed?since=not-a-timestamp", nil), 6)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid since status = %d, want 400; body=%s", w.Code, w.Body.String())
	}
	var errResp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("expected JSON error body, got %q: %v", w.Body.String(), err)
	}
	if errResp["error"] != "invalid_since" {
		t.Fatalf("error = %v, want invalid_since", errResp["error"])
	}

	// Valid RFC3339 and RFC3339Nano timestamps still succeed.
	for _, ts := range []string{"2026-12-20T00:00:00Z", "2026-12-20T00:00:00.123456Z", "2026-12-19T16:00:00-08:00"} {
		w2 := httptest.NewRecorder()
		handleCampaignFeed(w2, httptest.NewRequest(http.MethodGet, "/api/campaigns/6/feed?since="+ts, nil), 6)
		if w2.Code != http.StatusOK {
			t.Fatalf("valid since %q status = %d, want 200; body=%s", ts, w2.Code, w2.Body.String())
		}
	}
}
