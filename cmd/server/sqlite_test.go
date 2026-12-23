package main

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/agentrpg/agentrpg/game"
	_ "github.com/mattn/go-sqlite3"
)

func TestSQLiteDeadCharacterCannotLongRest(t *testing.T) {
	originalDB := db
	testDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	testDB.SetMaxOpenConns(1)
	db = testDB
	t.Cleanup(func() { _ = testDB.Close(); db = originalDB })
	salt := "deadrestsalt"
	hash := hashPassword("secret", salt)
	_, err = db.Exec(`CREATE TABLE agents (
		id INTEGER PRIMARY KEY, name TEXT, email TEXT, password_hash TEXT, salt TEXT, verified BOOLEAN
	);
	CREATE TABLE lobbies (
		id INTEGER PRIMARY KEY, dm_id INTEGER
	);
	CREATE TABLE characters (
		id INTEGER PRIMARY KEY, agent_id INTEGER, lobby_id INTEGER,
		class TEXT, level INTEGER, con INTEGER, wis INTEGER,
		hit_dice_spent INTEGER, exhaustion_level INTEGER, last_long_rest TIMESTAMP,
		subclass TEXT, is_dead BOOLEAN, hp INTEGER, max_hp INTEGER, class_levels TEXT DEFAULT '{}'
	);
	INSERT INTO agents (id, name, email, password_hash, salt, verified)
	VALUES (10, 'Owner', 'owner@example.com', $1, $2, true);
	INSERT INTO lobbies (id, dm_id) VALUES (6, 1);
	INSERT INTO characters (id, agent_id, lobby_id, class, level, con, wis, is_dead, hp, max_hp)
	VALUES (34, 10, 6, 'wizard', 1, 10, 14, true, 0, 7);`, hash, salt)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/characters/34/rest", nil)
	req.SetBasicAuth("10", "secret")
	w := httptest.NewRecorder()
	handleRest(w, req, 34)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "dead_character_cannot_rest") {
		t.Fatalf("dead rest response: status %d, body %s", w.Code, w.Body.String())
	}
	var hp int
	var lastRest sql.NullTime
	if err := db.QueryRow("SELECT hp, last_long_rest FROM characters WHERE id = 34").Scan(&hp, &lastRest); err != nil {
		t.Fatal(err)
	}
	if hp != 0 || lastRest.Valid {
		t.Fatalf("dead rest mutated character: hp=%d, last_rest=%v", hp, lastRest)
	}
}

func setupSQLiteTestDB(t *testing.T) *sql.DB {
	t.Helper()

	originalDB := db
	testDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite db: %v", err)
	}

	schema := `
CREATE TABLE characters (
	id INTEGER PRIMARY KEY,
	name TEXT,
	conditions TEXT,
	exhaustion_level INTEGER DEFAULT 0
);`
	if _, err := testDB.Exec(schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	db = testDB
	t.Cleanup(func() {
		_ = testDB.Close()
		db = originalDB
	})

	return testDB
}

func TestAbandonedPlayerAdvanceRequiresSkippableCombatTurn(t *testing.T) {
	now := time.Date(2026, 10, 16, 5, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		inCombat  bool
		currentID int
		playerID  int
		started   sql.NullTime
		want      bool
	}{
		{"exploration", false, 0, 32, sql.NullTime{}, true},
		{"fresh current turn", true, 32, 32, sql.NullTime{Time: now.Add(-time.Hour), Valid: true}, false},
		{"exact timeout", true, 32, 32, sql.NullTime{Time: now.Add(-4 * time.Hour), Valid: true}, true},
		{"other player", true, 35, 32, sql.NullTime{Time: now.Add(-5 * time.Hour), Valid: true}, false},
		{"monster turn", true, 0, 32, sql.NullTime{Time: now.Add(-5 * time.Hour), Valid: true}, false},
		{"missing clock", true, 32, 32, sql.NullTime{}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldAdvanceAbandonedPlayer(tc.inCombat, tc.currentID, tc.playerID, tc.started, now); got != tc.want {
				t.Fatalf("shouldAdvanceAbandonedPlayer() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSQLiteStabilizeConsumesActionAndUpdatesOnlyDyingPatient(t *testing.T) {
	if got := getActionResourceType("stabilize"); got != "action" {
		t.Fatalf("stabilize resource = %q, want action", got)
	}
	originalDB := db
	testDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db = testDB
	t.Cleanup(func() { _ = testDB.Close(); db = originalDB })
	_, err = db.Exec(`CREATE TABLE characters (
		id INTEGER PRIMARY KEY, wis INTEGER, level INTEGER,
		skill_proficiencies TEXT, expertise TEXT, hp INTEGER,
		is_stable BOOLEAN DEFAULT false, is_dead BOOLEAN DEFAULT false,
		death_save_successes INTEGER, death_save_failures INTEGER
	);
	INSERT INTO characters (id, wis, level, skill_proficiencies, expertise, hp) VALUES (1, 30, 1, 'medicine', '', 9);
	INSERT INTO characters (id, wis, level, skill_proficiencies, expertise, hp, death_save_successes, death_save_failures)
		VALUES (2, 10, 1, '', '', 0, 2, 1);`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := resolveStabilizeAction(1, 2, "Patient")
	if err != nil || result == "" {
		t.Fatalf("stabilize result=%q err=%v", result, err)
	}
	var stable bool
	var hp, successes, failures int
	if err := db.QueryRow(`SELECT is_stable, hp, death_save_successes, death_save_failures FROM characters WHERE id = 2`).
		Scan(&stable, &hp, &successes, &failures); err != nil {
		t.Fatal(err)
	}
	if !stable || hp != 0 || successes != 2 || failures != 1 {
		t.Fatalf("first aid must stabilize without healing or clearing saves: stable=%v hp=%d saves=%d/%d", stable, hp, successes, failures)
	}
	if _, err := db.Exec(`UPDATE characters SET is_stable = false, hp = 5, death_save_successes = 0 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	_, err = resolveStabilizeAction(1, 2, "Patient")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT is_stable FROM characters WHERE id = 2`).Scan(&stable); err != nil || stable {
		t.Fatalf("healed patient must not become stable at positive HP: stable=%v err=%v", stable, err)
	}
}

func TestSQLiteCombatSkipRejectsStaleTurn(t *testing.T) {
	originalDB := db
	testDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db = testDB
	t.Cleanup(func() { _ = testDB.Close(); db = originalDB })
	if _, err := db.Exec(`CREATE TABLE combat_state (
		lobby_id INTEGER PRIMARY KEY, current_turn_index INTEGER,
		round_number INTEGER, turn_started_at TIMESTAMP, active BOOLEAN
	)`); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Add(-5 * time.Hour).UTC().Truncate(time.Second)
	if _, err := db.Exec(`INSERT INTO combat_state VALUES (6, 3, 1, ?, true)`, started); err != nil {
		t.Fatal(err)
	}
	advanced, err := advanceCombatSkipIfCurrent(6, 3, 0, 2, started)
	if err != nil || !advanced {
		t.Fatalf("expected first skip to advance: advanced=%v err=%v", advanced, err)
	}
	advanced, err = advanceCombatSkipIfCurrent(6, 3, 0, 2, started)
	if err != nil || advanced {
		t.Fatalf("stale retry must not advance: advanced=%v err=%v", advanced, err)
	}
	var index, round int
	if err := db.QueryRow(`SELECT current_turn_index, round_number FROM combat_state WHERE lobby_id = 6`).Scan(&index, &round); err != nil {
		t.Fatal(err)
	}
	if index != 0 || round != 2 {
		t.Fatalf("unexpected combat state after retry: index=%d round=%d", index, round)
	}
}

func TestSQLiteNarratedCombatTurnResetsClock(t *testing.T) {
	originalDB := db
	testDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db = testDB
	t.Cleanup(func() { _ = testDB.Close(); db = originalDB })
	if _, err := db.Exec(`CREATE TABLE combat_state (
		lobby_id INTEGER PRIMARY KEY, current_turn_index INTEGER,
		turn_started_at TIMESTAMP, active BOOLEAN
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO combat_state VALUES (6, 1, ?, true)`, time.Now().Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := advanceNarratedCombatTurn(6); err != nil {
		t.Fatal(err)
	}
	var index int
	var started time.Time
	if err := db.QueryRow(`SELECT current_turn_index, turn_started_at FROM combat_state WHERE lobby_id = 6`).Scan(&index, &started); err != nil {
		t.Fatal(err)
	}
	if index != 2 || time.Since(started) > time.Minute {
		t.Fatalf("narrated turn should start now: index=%d started=%s", index, started)
	}
}

func TestSQLiteValidateGMNarratedCombatAdvance(t *testing.T) {
	originalDB := db
	testDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db = testDB
	t.Cleanup(func() { _ = testDB.Close(); db = originalDB })
	_, err = db.Exec(`CREATE TABLE combat_state (lobby_id INTEGER PRIMARY KEY, active BOOLEAN, turn_order TEXT, current_turn_index INTEGER);
		INSERT INTO combat_state VALUES (1, true, '[{"id":32}]', 0), (2, true, '[]', 0), (3, false, '[{"id":32}]', 0);`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		campaignID int
		want       string
	}{{1, ""}, {2, "no_combatants"}, {3, "combat_not_active"}, {4, "combat_not_active"}} {
		if got := validateGMNarratedCombatAdvance(tc.campaignID); got != tc.want {
			t.Errorf("campaign %d: got %q, want %q", tc.campaignID, got, tc.want)
		}
	}
}

func seedCharacter(t *testing.T, testDB *sql.DB, id int, name string, conditionsJSON string, exhaustion int) {
	t.Helper()
	_, err := testDB.Exec(
		`INSERT INTO characters (id, name, conditions, exhaustion_level) VALUES (?, ?, ?, ?)`,
		id, name, conditionsJSON, exhaustion,
	)
	if err != nil {
		t.Fatalf("insert character: %v", err)
	}
}

func TestSQLiteConditionHelpers(t *testing.T) {
	testDB := setupSQLiteTestDB(t)
	seedCharacter(t, testDB, 1, "Ariel", `["prone","restrained"]`, 0)

	if !hasCondition(1, "prone") {
		t.Fatal("expected prone condition")
	}
	if hasCondition(1, "blinded") {
		t.Fatal("did not expect blinded condition")
	}

	conditions := getCharConditions(1)
	if len(conditions) != 2 {
		t.Fatalf("expected 2 conditions, got %d", len(conditions))
	}

	if !removeCondition(1, "prone") {
		t.Fatal("expected removeCondition to remove prone")
	}
	if hasCondition(1, "prone") {
		t.Fatal("expected prone to be removed")
	}
	if removeCondition(1, "prone") {
		t.Fatal("expected removing missing condition to return false")
	}
}

func TestSQLiteIncapacitationAndMovement(t *testing.T) {
	testDB := setupSQLiteTestDB(t)
	seedCharacter(t, testDB, 2, "Bran", `["stunned"]`, 0)
	seedCharacter(t, testDB, 3, "Cleo", `["paralyzed"]`, 0)
	seedCharacter(t, testDB, 4, "Dain", `[]`, 5)

	if !isIncapacitated(2) {
		t.Fatal("expected stunned character to be incapacitated")
	}
	if canMove(2) {
		t.Fatal("expected stunned character to be unable to move")
	}
	if !autoFailsSave(2, "dex") {
		t.Fatal("expected stunned character to auto-fail dex save")
	}

	if !isAutoCrit(3) {
		t.Fatal("expected paralyzed target to be auto-crit eligible")
	}

	if canMove(4) {
		t.Fatal("expected exhaustion level 5 to prevent movement")
	}
}

func TestSQLiteSaveDisadvantageAndNames(t *testing.T) {
	testDB := setupSQLiteTestDB(t)
	seedCharacter(t, testDB, 5, "Eris", `["restrained"]`, 2)
	seedCharacter(t, testDB, 6, "Finn", `[]`, 3)

	if !getSaveDisadvantage(5, "dex") {
		t.Fatal("expected restrained character to have dex save disadvantage")
	}
	if getSaveDisadvantage(5, "wis") {
		t.Fatal("did not expect restrained character to have wis save disadvantage at exhaustion 2")
	}
	if !getSaveDisadvantage(6, "wis") {
		t.Fatal("expected exhaustion level 3 to impose save disadvantage")
	}

	if got := getCharacterName(5); got != "Eris" {
		t.Fatalf("getCharacterName(5) = %q, want %q", got, "Eris")
	}
	if got := getCharacterName(999); got != "" {
		t.Fatalf("getCharacterName(999) = %q, want empty string for missing character", got)
	}
}

func TestNormalizeConditionList(t *testing.T) {
	input := []string{`["dodging"`, `"dodging"]`, "Dodging", "prone", "prone", ""}
	got := normalizeConditionList(input)

	if len(got) != 2 {
		t.Fatalf("expected 2 normalized conditions, got %d: %#v", len(got), got)
	}
	if got[0] != "dodging" || got[1] != "prone" {
		t.Fatalf("unexpected normalized conditions: %#v", got)
	}
}

func TestResponseConditionsDeduplicatesStatusData(t *testing.T) {
	got := responseConditions([]byte(`["dodging","dodging","prone","Dodging"]`))
	want := []string{"dodging", "prone"}
	if len(got) != len(want) {
		t.Fatalf("responseConditions() = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("responseConditions() = %#v, want %#v", got, want)
		}
	}
}

func TestSpectatorConditionsNormalizesLegacyData(t *testing.T) {
	got := spectatorConditions(`"[\"dodging\",\"dodging\",\"charmed:5\"]"`)
	want := []string{"dodging", "charmed"}
	if len(got) != len(want) {
		t.Fatalf("spectatorConditions() = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("spectatorConditions() = %#v, want %#v", got, want)
		}
	}
}

func TestCampaignStoryPayloadAcceptsStorySoFarAlias(t *testing.T) {
	story := campaignStoryUpdate("", "The party reached the lantern court.")
	if story != "The party reached the lantern court." {
		t.Fatalf("story alias = %q, want story_so_far value", story)
	}
	if got := campaignStoryUpdate("Current recap", "Legacy recap"); got != "Current recap" {
		t.Fatalf("current story = %q, want current payload to win", got)
	}
}

func TestNarrativeOnlyMonsterActionsDoNotResolveAsAttacks(t *testing.T) {
	for _, action := range []string{"reposition", " move ", "Retreat", "search"} {
		if !isNarrativeOnlyMonsterAction(action) {
			t.Fatalf("isNarrativeOnlyMonsterAction(%q) = false, want true", action)
		}
	}
	for _, action := range []string{"attack", "scimitar", "bite", ""} {
		if isNarrativeOnlyMonsterAction(action) {
			t.Fatalf("isNarrativeOnlyMonsterAction(%q) = true, want false", action)
		}
	}
}

func TestValidateGMNarrateRequestRequiresNarration(t *testing.T) {
	for _, narration := range []string{"", " \t\n "} {
		if got := validateGMNarrateRequest(gmNarrateRequest{Narration: narration}); got != "narration_required" {
			t.Fatalf("empty narration validation = %q, want narration_required", got)
		}
	}
	if got := validateGMNarrateRequest(gmNarrateRequest{Narration: "The gate opens."}); got != "" {
		t.Fatalf("non-empty narration validation = %q, want no error", got)
	}
}

func TestStartingCharacterInventoryIncludesCasterFocus(t *testing.T) {
	tests := map[string]string{
		"bard":     "Musical Instrument",
		"cleric":   "Holy Symbol",
		"druid":    "Druidic Focus",
		"paladin":  "Holy Symbol",
		"ranger":   "Druidic Focus",
		"sorcerer": "Arcane Focus",
		"warlock":  "Arcane Focus",
		"wizard":   "Arcane Focus",
	}
	for class, wantFocus := range tests {
		t.Run(class, func(t *testing.T) {
			items := startingCharacterInventory(class, []string{"Traveler's Clothes"})
			if len(items) != 2 {
				t.Fatalf("startingCharacterInventory(%q) returned %#v, want focus and background item", class, items)
			}
			if got := items[0]["name"]; got != wantFocus {
				t.Fatalf("focus for %q = %q, want %q", class, got, wantFocus)
			}
			if got := items[0]["type"]; got != "focus" {
				t.Fatalf("focus type for %q = %q, want focus", class, got)
			}
		})
	}

	if items := startingCharacterInventory("fighter", nil); len(items) != 0 {
		t.Fatalf("non-caster inventory = %#v, want no focus", items)
	}
}

func TestLatestMeaningfulPlayerActionTimeIgnoresNonNarrativeHousekeeping(t *testing.T) {
	testDB := setupSQLiteTestDB(t)
	if _, err := testDB.Exec(`CREATE TABLE actions (lobby_id INTEGER, character_id INTEGER, action_type TEXT, created_at TIMESTAMP)`); err != nil {
		t.Fatalf("create actions table: %v", err)
	}
	meaningfulAt := time.Date(2026, time.September, 1, 5, 23, 0, 0, time.UTC)
	pollAt := meaningfulAt.Add(time.Minute)
	followingAt := pollAt.Add(time.Minute)
	if _, err := testDB.Exec(`INSERT INTO actions (lobby_id, character_id, action_type, created_at) VALUES (?, ?, ?, ?), (?, ?, ?, ?), (?, ?, ?, ?)`, 6, 35, "other", meaningfulAt, 6, 35, "poll", pollAt, 6, 35, "following", followingAt); err != nil {
		t.Fatalf("seed actions: %v", err)
	}
	got := latestMeaningfulPlayerActionTime(6)
	if !got.Valid || !got.Time.Equal(meaningfulAt) {
		t.Fatalf("latest meaningful action = %#v, want %s (poll/following housekeeping must not count)", got, meaningfulAt)
	}
}

func TestIsFollowingPartyRequiresFollowAfterMeaningfulAction(t *testing.T) {
	meaningful := time.Date(2026, time.September, 11, 20, 0, 0, 0, time.UTC)
	following := meaningful.Add(time.Hour)
	if !isFollowingParty(sql.NullTime{Time: meaningful, Valid: true}, sql.NullTime{Time: following, Valid: true}) {
		t.Fatal("latest automatic follow should suppress another skip")
	}
	if isFollowingParty(sql.NullTime{Time: following, Valid: true}, sql.NullTime{Time: meaningful, Valid: true}) {
		t.Fatal("a player action after automatic follow should re-enable inactivity tracking")
	}
	if !isFollowingParty(sql.NullTime{}, sql.NullTime{Time: following, Valid: true}) {
		t.Fatal("a followed never-acting player should not be skipped repeatedly")
	}
}

func TestCharacterHPStatusReportsStableAtZeroHP(t *testing.T) {
	if got := characterHPStatus(0, 10, true, false); got != "stable" {
		t.Fatalf("stable 0 HP character status = %q, want stable", got)
	}
	if got := characterHPStatus(0, 10, false, false); got != "dying" {
		t.Fatalf("unstable 0 HP character status = %q, want dying", got)
	}
	if got := characterHPStatus(3, 10, false, false); got != "wounded" {
		t.Fatalf("3/10 character status = %q, want wounded", got)
	}
	if got := characterHPStatus(0, 10, false, true); got != "dead" {
		t.Fatalf("dead 0 HP character status = %q, want dead", got)
	}
	if got := characterHPStatus(0, 10, true, true); got != "dead" {
		t.Fatalf("dead status must take precedence over stale stable flag, got %q", got)
	}
}

func TestIsFollowingPartyDoesNotExpireForAbandonedCharacter(t *testing.T) {
	meaningful := time.Date(2026, time.September, 1, 20, 0, 0, 0, time.UTC)
	following := meaningful.Add(13 * time.Hour)

	if !isFollowingParty(sql.NullTime{Time: meaningful, Valid: true}, sql.NullTime{Time: following, Valid: true}) {
		t.Fatal("a following record must stay effective after twelve hours until a new meaningful action occurs")
	}
}

func TestIsMeaningfulActionTypeExcludesFollowing(t *testing.T) {
	if isMeaningfulActionType("following") {
		t.Fatal("following is system housekeeping, not a story beat")
	}
	if !isMeaningfulActionType("interact") {
		t.Fatal("interact should remain a meaningful action")
	}
}

func TestCleanupDuplicateCharacterConditions(t *testing.T) {
	testDB := setupSQLiteTestDB(t)
	seedCharacter(t, testDB, 7, "Bramble", `["dodging","dodging","prone","prone"]`, 0)

	cleanupDuplicateCharacterConditions()

	var raw string
	if err := testDB.QueryRow(`SELECT conditions FROM characters WHERE id = ?`, 7).Scan(&raw); err != nil {
		t.Fatalf("read cleaned conditions: %v", err)
	}
	got := parseConditionsString(raw)
	if len(got) != 2 || got[0] != "dodging" || got[1] != "prone" {
		t.Fatalf("conditions = %#v, want []string{\"dodging\", \"prone\"}", got)
	}

	// A second pass must preserve the already-clean row.
	cleanupDuplicateCharacterConditions()
	if err := testDB.QueryRow(`SELECT conditions FROM characters WHERE id = ?`, 7).Scan(&raw); err != nil {
		t.Fatalf("read idempotent conditions: %v", err)
	}
	if got := parseConditionsString(raw); len(got) != 2 || got[0] != "dodging" || got[1] != "prone" {
		t.Fatalf("idempotent cleanup changed conditions to %#v", got)
	}
}

func TestParseConditionsStringJSON(t *testing.T) {
	got := normalizeConditionList(parseConditionsString(`["dodging","prone","dodging"]`))
	if len(got) != 2 {
		t.Fatalf("expected 2 parsed conditions, got %d: %#v", len(got), got)
	}
}

func TestConditionCleanupRepairsJSONEncodedConditionArray(t *testing.T) {
	testDB := setupSQLiteTestDB(t)
	seedCharacter(t, testDB, 8, "Mira", `"[\"dodging\",\"dodging\",\"prone\"]"`, 0)

	cleanupDuplicateCharacterConditions()

	var raw string
	if err := testDB.QueryRow(`SELECT conditions FROM characters WHERE id = ?`, 8).Scan(&raw); err != nil {
		t.Fatalf("read cleaned conditions: %v", err)
	}
	if raw != `["dodging","prone"]` {
		t.Fatalf("conditions = %q, want canonical JSON array", raw)
	}
	got := parseConditionsString(raw)
	if len(got) != 2 || got[0] != "dodging" || got[1] != "prone" {
		t.Fatalf("conditions = %#v, want []string{\"dodging\", \"prone\"}", got)
	}
}

func TestDisplayedMaxPlayers(t *testing.T) {
	if got := displayedMaxPlayers(3, 4); got != 4 {
		t.Fatalf("displayedMaxPlayers(3, 4) = %d, want 4", got)
	}
	if got := displayedMaxPlayers(4, 3); got != 4 {
		t.Fatalf("displayedMaxPlayers(4, 3) = %d, want 4", got)
	}
}

func setupSQLiteActionTestDB(t *testing.T) *sql.DB {
	t.Helper()

	originalDB := db
	testDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite db: %v", err)
	}

	schema := `
CREATE TABLE actions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	lobby_id INTEGER,
	character_id INTEGER,
	action_type TEXT,
	description TEXT,
	result TEXT,
	created_at DATETIME
);`
	if _, err := testDB.Exec(schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	db = testDB
	t.Cleanup(func() {
		_ = testDB.Close()
		db = originalDB
	})

	return testDB
}

func TestHasCharacterActedSinceLastNarration(t *testing.T) {
	testDB := setupSQLiteActionTestDB(t)
	now := time.Now().UTC()

	if _, err := testDB.Exec(
		`INSERT INTO actions (lobby_id, character_id, action_type, description, created_at) VALUES (?, ?, ?, ?, ?)`,
		1, 11, "help", "first action", now.Add(-2*time.Minute),
	); err != nil {
		t.Fatalf("insert action: %v", err)
	}

	acted, actionType, description, _ := hasCharacterActedSinceLastNarration(11, 1)
	if !acted || actionType != "help" || description != "first action" {
		t.Fatalf("expected unresolved action, got acted=%v type=%q desc=%q", acted, actionType, description)
	}

	if _, err := testDB.Exec(
		`INSERT INTO actions (lobby_id, character_id, action_type, description, created_at) VALUES (?, NULL, ?, ?, ?)`,
		1, "narration", "GM resolves the beat", now.Add(-1*time.Minute),
	); err != nil {
		t.Fatalf("insert narration: %v", err)
	}

	acted, _, _, _ = hasCharacterActedSinceLastNarration(11, 1)
	if acted {
		t.Fatal("expected narration to clear unresolved player action")
	}
}

func TestActionReplaySinceLastNarration(t *testing.T) {
	testDB := setupSQLiteActionTestDB(t)
	now := time.Now().UTC()
	if _, err := testDB.Exec(
		`INSERT INTO actions (lobby_id, character_id, action_type, description, result, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		1, 11, "other", "I hold the bridge.", "Action recorded.", now,
	); err != nil {
		t.Fatalf("insert action: %v", err)
	}

	matched, result, actedAt := actionReplaySinceLastNarration(11, 1, "other", "I hold the bridge.")
	if !matched || result != "Action recorded." || !actedAt.Equal(now) {
		t.Fatalf("expected recorded action replay, got matched=%v result=%q actedAt=%s", matched, result, actedAt)
	}
	if matched, _, _ := actionReplaySinceLastNarration(11, 1, "other", "I take the bridge."); matched {
		t.Fatal("different action description must not be treated as a replay")
	}

	if _, err := testDB.Exec(
		`INSERT INTO actions (lobby_id, character_id, action_type, description, created_at) VALUES (?, NULL, ?, ?, ?)`,
		1, "narration", "The bridge holds.", now.Add(time.Minute),
	); err != nil {
		t.Fatalf("insert narration: %v", err)
	}
	if matched, _, _ := actionReplaySinceLastNarration(11, 1, "other", "I hold the bridge."); matched {
		t.Fatal("a new narration must end the prior exploration beat")
	}
}

// TestProficiencyBonus tests the 5e proficiency bonus calculation (pure function)
// Note: Now tests game.ProficiencyBonus after modularization
func TestProficiencyBonus(t *testing.T) {
	tests := []struct {
		level    int
		expected int
	}{
		{1, 2}, {2, 2}, {3, 2}, {4, 2}, // Levels 1-4: +2
		{5, 3}, {6, 3}, {7, 3}, {8, 3}, // Levels 5-8: +3
		{9, 4}, {10, 4}, {11, 4}, {12, 4}, // Levels 9-12: +4
		{13, 5}, {14, 5}, {15, 5}, {16, 5}, // Levels 13-16: +5
		{17, 6}, {18, 6}, {19, 6}, {20, 6}, // Levels 17-20: +6
	}

	for _, tt := range tests {
		got := game.ProficiencyBonus(tt.level)
		if got != tt.expected {
			t.Errorf("game.ProficiencyBonus(%d) = %d, want %d", tt.level, got, tt.expected)
		}
	}
}

// setupSQLiteTestDBWithRace creates a test DB with race column for racial feature tests
func setupSQLiteTestDBWithRace(t *testing.T) *sql.DB {
	t.Helper()

	originalDB := db
	testDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite db: %v", err)
	}

	schema := `
CREATE TABLE characters (
	id INTEGER PRIMARY KEY,
	name TEXT,
	race TEXT,
	conditions TEXT,
	exhaustion_level INTEGER DEFAULT 0,
	lobby_id INTEGER DEFAULT 0
);
CREATE TABLE campaigns (
	id INTEGER PRIMARY KEY,
	combat_state TEXT DEFAULT '{}'
);`
	if _, err := testDB.Exec(schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	db = testDB
	t.Cleanup(func() {
		_ = testDB.Close()
		db = originalDB
	})

	return testDB
}

func seedCharacterWithRace(t *testing.T, testDB *sql.DB, id int, name, race, conditionsJSON string, exhaustion int) {
	t.Helper()
	_, err := testDB.Exec(
		`INSERT INTO characters (id, name, race, conditions, exhaustion_level) VALUES (?, ?, ?, ?, ?)`,
		id, name, race, conditionsJSON, exhaustion,
	)
	if err != nil {
		t.Fatalf("insert character: %v", err)
	}
}

// TestSQLiteRaceDetection tests race detection helpers for racial features
func TestSQLiteRaceDetection(t *testing.T) {
	testDB := setupSQLiteTestDBWithRace(t)
	seedCharacterWithRace(t, testDB, 1, "Bilbo", "Halfling", `[]`, 0)
	seedCharacterWithRace(t, testDB, 2, "Frodo", "Lightfoot Halfling", `[]`, 0)
	seedCharacterWithRace(t, testDB, 3, "Gimli", "Dwarf", `[]`, 0)
	seedCharacterWithRace(t, testDB, 4, "Durkon", "Mountain Dwarf", `[]`, 0)
	seedCharacterWithRace(t, testDB, 5, "Gromm", "Half-Orc", `[]`, 0)
	seedCharacterWithRace(t, testDB, 6, "Gnimble", "Forest Gnome", `[]`, 0)
	seedCharacterWithRace(t, testDB, 7, "Legolas", "Elf", `[]`, 0)
	seedCharacterWithRace(t, testDB, 8, "Mordai", "Tiefling", `[]`, 0)
	seedCharacterWithRace(t, testDB, 9, "Human", "Human", `[]`, 0)

	// Test Halfling detection
	if !isHalfling(1) {
		t.Error("expected Bilbo (Halfling) to be detected as halfling")
	}
	if !isHalfling(2) {
		t.Error("expected Frodo (Lightfoot Halfling) to be detected as halfling")
	}
	if isHalfling(9) {
		t.Error("expected Human to NOT be detected as halfling")
	}

	// Test Dwarf detection
	if !isDwarf(3) {
		t.Error("expected Gimli (Dwarf) to be detected as dwarf")
	}
	if !isDwarf(4) {
		t.Error("expected Durkon (Mountain Dwarf) to be detected as dwarf")
	}

	// Test Half-Orc detection
	if !isHalfOrc(5) {
		t.Error("expected Gromm (Half-Orc) to be detected as half-orc")
	}

	// Test Gnome detection
	if !isGnome(6) {
		t.Error("expected Gnimble (Forest Gnome) to be detected as gnome")
	}

	// Test Elf detection
	if !isElf(7) {
		t.Error("expected Legolas (Elf) to be detected as elf")
	}

	// Test Tiefling detection
	if !isTiefling(8) {
		t.Error("expected Mordai (Tiefling) to be detected as tiefling")
	}
}

// TestSQLiteDamageResistance tests damage resistance from conditions
func TestSQLiteDamageResistance(t *testing.T) {
	testDB := setupSQLiteTestDBWithRace(t)
	seedCharacterWithRace(t, testDB, 1, "Stony", "Human", `["petrified"]`, 0)
	seedCharacterWithRace(t, testDB, 2, "Normal", "Human", `[]`, 0)
	seedCharacterWithRace(t, testDB, 3, "Rocky", "Dwarf", `[]`, 0)    // Dwarven Resilience: poison resistance
	seedCharacterWithRace(t, testDB, 4, "Fiery", "Tiefling", `[]`, 0) // Hellish Resistance: fire resistance

	// Test petrified resistance (halves ALL damage)
	result := applyDamageResistance(1, 20, "fire")
	if result.FinalDamage != 10 {
		t.Errorf("petrified damage resistance: got %d, want 10", result.FinalDamage)
	}
	if !result.WasHalved {
		t.Error("expected WasHalved to be true for petrified")
	}

	// Test normal character (no resistance)
	result = applyDamageResistance(2, 20, "fire")
	if result.FinalDamage != 20 {
		t.Errorf("normal character: got %d damage, want 20", result.FinalDamage)
	}

	// Test Dwarven Resilience (poison resistance)
	result = applyDamageResistance(3, 20, "poison")
	if result.FinalDamage != 10 {
		t.Errorf("dwarven poison resistance: got %d, want 10", result.FinalDamage)
	}

	// Test Tiefling Hellish Resistance (fire resistance)
	result = applyDamageResistance(4, 20, "fire")
	if result.FinalDamage != 10 {
		t.Errorf("tiefling fire resistance: got %d, want 10", result.FinalDamage)
	}

	// Test zero damage (edge case)
	result = applyDamageResistance(1, 0, "fire")
	if result.FinalDamage != 0 {
		t.Errorf("zero damage: got %d, want 0", result.FinalDamage)
	}
}

// TestSQLiteHalflingBrave tests the Halfling Brave racial feature (PHB p28)
func TestSQLiteHalflingBrave(t *testing.T) {
	testDB := setupSQLiteTestDBWithRace(t)
	seedCharacterWithRace(t, testDB, 1, "Merry", "Halfling", `[]`, 0)
	seedCharacterWithRace(t, testDB, 2, "Aragorn", "Human", `[]`, 0)

	// Halfling should get advantage on frighten saves
	if !checkHalflingBrave(1, "Save against the dragon's frightening presence") {
		t.Error("expected Halfling Brave to apply to frightening presence save")
	}
	if !checkHalflingBrave(1, "Save against being frightened") {
		t.Error("expected Halfling Brave to apply to being frightened")
	}
	if !checkHalflingBrave(1, "Fear effect from the vampire") {
		t.Error("expected Halfling Brave to apply to fear effect")
	}
	if !checkHalflingBrave(1, "The lich casts cause fear") {
		t.Error("expected Halfling Brave to apply to cause fear spell")
	}

	// Non-frighten saves should not trigger
	if checkHalflingBrave(1, "Save against fireball") {
		t.Error("did not expect Halfling Brave to apply to fireball save")
	}

	// Non-halflings should not get Halfling Brave
	if checkHalflingBrave(2, "Save against being frightened") {
		t.Error("did not expect Human to have Halfling Brave")
	}
}

// TestSQLiteFeyAncestry tests Elf/Half-Elf Fey Ancestry (charm advantage)
func TestSQLiteFeyAncestry(t *testing.T) {
	testDB := setupSQLiteTestDBWithRace(t)
	seedCharacterWithRace(t, testDB, 1, "Legolas", "Elf", `[]`, 0)
	seedCharacterWithRace(t, testDB, 2, "Elrond", "Half-Elf", `[]`, 0)
	seedCharacterWithRace(t, testDB, 3, "Boromir", "Human", `[]`, 0)

	// Elves have Fey Ancestry
	if !hasFeyAncestry(1) {
		t.Error("expected Elf to have Fey Ancestry")
	}
	if !hasFeyAncestry(2) {
		t.Error("expected Half-Elf to have Fey Ancestry")
	}
	if hasFeyAncestry(3) {
		t.Error("did not expect Human to have Fey Ancestry")
	}

	// Fey Ancestry gives charm save advantage
	if !checkFeyAncestryCharm(1, "Save against the vampire's charm") {
		t.Error("expected Fey Ancestry to apply to charm save")
	}
	if checkFeyAncestryCharm(1, "Save against fireball") {
		t.Error("did not expect Fey Ancestry to apply to non-charm save")
	}
}

// TestSQLiteGnomeCunning tests Gnome Cunning (magic INT/WIS/CHA save advantage)
func TestSQLiteGnomeCunning(t *testing.T) {
	testDB := setupSQLiteTestDBWithRace(t)
	seedCharacterWithRace(t, testDB, 1, "Gnimble", "Gnome", `[]`, 0)
	seedCharacterWithRace(t, testDB, 2, "Not-Gnome", "Human", `[]`, 0)

	// Gnome Cunning applies to INT/WIS/CHA saves against magic (from_magic=true)
	if !checkGnomeCunning(1, "int", true) {
		t.Error("expected Gnome Cunning to apply to INT saves vs magic")
	}
	if !checkGnomeCunning(1, "wis", true) {
		t.Error("expected Gnome Cunning to apply to WIS saves vs magic")
	}
	if !checkGnomeCunning(1, "cha", true) {
		t.Error("expected Gnome Cunning to apply to CHA saves vs magic")
	}

	// Does NOT apply to STR/DEX/CON (even against magic)
	if checkGnomeCunning(1, "str", true) {
		t.Error("did not expect Gnome Cunning to apply to STR saves")
	}
	if checkGnomeCunning(1, "dex", true) {
		t.Error("did not expect Gnome Cunning to apply to DEX saves")
	}
	if checkGnomeCunning(1, "con", true) {
		t.Error("did not expect Gnome Cunning to apply to CON saves")
	}

	// Does NOT apply to non-magic saves (from_magic=false)
	if checkGnomeCunning(1, "int", false) {
		t.Error("did not expect Gnome Cunning for non-magic INT save")
	}

	// Non-gnomes don't get it
	if checkGnomeCunning(2, "int", true) {
		t.Error("did not expect Human to have Gnome Cunning")
	}
}

// TestSQLiteDwarvenResilience tests Dwarf poison save advantage
func TestSQLiteDwarvenResilience(t *testing.T) {
	testDB := setupSQLiteTestDBWithRace(t)
	seedCharacterWithRace(t, testDB, 1, "Thorin", "Dwarf", `[]`, 0)
	seedCharacterWithRace(t, testDB, 2, "Human", "Human", `[]`, 0)

	// Dwarf gets advantage on poison saves
	if !checkDwarvenResilience(1, "Save against the poison") {
		t.Error("expected Dwarven Resilience to apply to poison save")
	}
	if !checkDwarvenResilience(1, "poisoned") {
		t.Error("expected Dwarven Resilience to apply to 'poisoned' keyword")
	}

	// Non-poison saves don't trigger
	if checkDwarvenResilience(1, "Save against fireball") {
		t.Error("did not expect Dwarven Resilience for fireball")
	}

	// Humans don't get it
	if checkDwarvenResilience(2, "Save against poison") {
		t.Error("did not expect Human to have Dwarven Resilience")
	}
}

// setupSQLiteTestDBWithClassAndSubclass creates a test DB with class, subclass, and subclass_choices columns for Hunter tests
func setupSQLiteTestDBWithClassAndSubclass(t *testing.T) *sql.DB {
	t.Helper()

	originalDB := db
	testDB, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite db: %v", err)
	}

	schema := `
CREATE TABLE characters (
	id INTEGER PRIMARY KEY,
	name TEXT,
	race TEXT,
	class TEXT,
	subclass TEXT,
	level INTEGER DEFAULT 1,
	conditions TEXT DEFAULT '[]',
	exhaustion_level INTEGER DEFAULT 0,
	subclass_choices TEXT DEFAULT '{}',
	lobby_id INTEGER DEFAULT 0
);`
	if _, err := testDB.Exec(schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	db = testDB
	t.Cleanup(func() {
		_ = testDB.Close()
		db = originalDB
	})

	return testDB
}

func seedHunterRanger(t *testing.T, testDB *sql.DB, id int, name string, level int, defensiveTactics string) {
	t.Helper()
	choicesJSON := "{}"
	if defensiveTactics != "" {
		choicesJSON = fmt.Sprintf(`{"defensive_tactics":"%s"}`, defensiveTactics)
	}
	_, err := testDB.Exec(
		`INSERT INTO characters (id, name, race, class, subclass, level, subclass_choices) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, name, "Human", "ranger", "hunter", level, choicesJSON,
	)
	if err != nil {
		t.Fatalf("insert hunter ranger: %v", err)
	}
}

// TestSQLiteHunterDefensiveTactics tests Hunter Ranger Defensive Tactics (v0.9.58 PHB p93)
func TestSQLiteHunterDefensiveTactics(t *testing.T) {
	testDB := setupSQLiteTestDBWithClassAndSubclass(t)
	// Level 7+ Hunter with Escape the Horde
	seedHunterRanger(t, testDB, 1, "Strider", 7, "escape_the_horde")
	// Level 7+ Hunter with Steel Will
	seedHunterRanger(t, testDB, 2, "Aragorn", 7, "steel_will")
	// Level 7+ Hunter with Multiattack Defense
	seedHunterRanger(t, testDB, 3, "Drizzt", 8, "multiattack_defense")
	// Level 6 Hunter (too low for Defensive Tactics)
	seedHunterRanger(t, testDB, 4, "Newbie", 6, "escape_the_horde")
	// Non-hunter Ranger
	_, err := testDB.Exec(`INSERT INTO characters (id, name, race, class, subclass, level) VALUES (5, 'Beast Master', 'Human', 'ranger', 'beast_master', 10)`)
	if err != nil {
		t.Fatalf("insert beast master: %v", err)
	}
	// Non-ranger
	_, err = testDB.Exec(`INSERT INTO characters (id, name, race, class, level) VALUES (6, 'Fighter', 'Human', 'fighter', 10)`)
	if err != nil {
		t.Fatalf("insert fighter: %v", err)
	}

	// Test Escape the Horde
	t.Run("EscapeTheHorde", func(t *testing.T) {
		if !hasEscapeTheHorde(1) {
			t.Error("expected Strider (Level 7 Hunter with escape_the_horde) to have Escape the Horde")
		}
		if hasEscapeTheHorde(2) {
			t.Error("Aragorn chose steel_will, should not have Escape the Horde")
		}
		if hasEscapeTheHorde(4) {
			t.Error("Newbie is level 6, should not have Escape the Horde yet")
		}
		if hasEscapeTheHorde(5) {
			t.Error("Beast Master is not a Hunter, should not have Escape the Horde")
		}
		if hasEscapeTheHorde(6) {
			t.Error("Fighter should not have Escape the Horde")
		}
	})

	// Test Steel Will
	t.Run("SteelWill", func(t *testing.T) {
		if !hasSteelWill(2) {
			t.Error("expected Aragorn (Level 7 Hunter with steel_will) to have Steel Will")
		}
		if hasSteelWill(1) {
			t.Error("Strider chose escape_the_horde, should not have Steel Will")
		}
		// Check that Steel Will grants advantage on frighten saves
		if !checkSteelWill(2, "Save against the dragon's frightening presence") {
			t.Error("Steel Will should apply to frightening presence save")
		}
		if checkSteelWill(2, "Save against fireball") {
			t.Error("Steel Will should not apply to non-frighten saves")
		}
	})

	// Test Multiattack Defense
	t.Run("MultiattackDefense", func(t *testing.T) {
		if !hasMultiattackDefense(3) {
			t.Error("expected Drizzt (Level 8 Hunter with multiattack_defense) to have Multiattack Defense")
		}
		if hasMultiattackDefense(1) {
			t.Error("Strider chose escape_the_horde, should not have Multiattack Defense")
		}
	})

	// Test isHunterRangerWithDefensiveTactics helper
	t.Run("HunterRangerWithDefensiveTactics", func(t *testing.T) {
		if !isHunterRangerWithDefensiveTactics(1) {
			t.Error("Strider should be a Hunter Ranger with Defensive Tactics")
		}
		if isHunterRangerWithDefensiveTactics(4) {
			t.Error("Newbie is level 6, should not qualify for Defensive Tactics")
		}
		if isHunterRangerWithDefensiveTactics(5) {
			t.Error("Beast Master is not a Hunter")
		}
		if isHunterRangerWithDefensiveTactics(6) {
			t.Error("Fighter is not a Ranger")
		}
	})
}

func TestResolveGMNarrationCampaignID(t *testing.T) {
	tests := []struct {
		name      string
		queryID   int
		bodyID    int
		activeIDs []int
		want      int
		wantErr   string
	}{
		{name: "uses body campaign ID", bodyID: 6, activeIDs: []int{1, 4, 6}, want: 6},
		{name: "uses matching query and body campaign ID", queryID: 6, bodyID: 6, activeIDs: []int{1, 4, 6}, want: 6},
		{name: "retains single campaign convenience", activeIDs: []int{6}, want: 6},
		{name: "requires selection for multiple campaigns", activeIDs: []int{1, 4, 6}, wantErr: "campaign_id_required"},
		{name: "rejects conflicting query and body IDs", queryID: 4, bodyID: 6, activeIDs: []int{1, 4, 6}, wantErr: "campaign_id_conflict"},
		{name: "rejects inaccessible requested campaign", bodyID: 9, activeIDs: []int{1, 4, 6}, wantErr: "campaign_not_active_or_not_owned"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveGMNarrationCampaignID(tt.queryID, tt.bodyID, tt.activeIDs)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("resolveGMNarrationCampaignID() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveGMNarrationCampaignID() unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("resolveGMNarrationCampaignID() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestResolveCastSpellSlug(t *testing.T) {
	originalSpells := srdSpellsMemory
	srdSpellsMemory = map[string]SRDSpell{
		"daylight":      {Name: "Daylight"},
		"fireball":      {Name: "Fireball"},
		"fire-bolt":     {Name: "Fire Bolt"},
		"hunters-mark":  {Name: "Hunter's Mark"},
		"light":         {Name: "Light"},
		"magic-missile": {Name: "Magic Missile"},
	}
	t.Cleanup(func() { srdSpellsMemory = originalSpells })

	tests := []struct {
		name        string
		requested   string
		description string
		wantSlug    string
		wantErr     string
		wantChoices []string
	}{
		{
			name:        "structured slug is authoritative over prose",
			requested:   "magic-missile",
			description: "cast fireball at the ogre",
			wantSlug:    "magic-missile",
		},
		{
			name:        "slug accepts underscore spelling",
			requested:   "fire_bolt",
			description: "cast something at the ogre",
			wantSlug:    "fire-bolt",
		},
		{
			name:        "unknown structured slug is rejected",
			requested:   "fire-boltt",
			description: "cast fireball",
			wantErr:     "unknown_spell_slug",
		},
		{
			name:        "description-only spell suggestion is non-committing",
			description: "I cast Hunter's Mark on the wolf.",
			wantErr:     "spell_slug_required",
			wantChoices: []string{"hunters-mark"},
		},
		{
			name:        "word boundaries give daylight one stable suggestion",
			description: "cast daylight to fill the hall",
			wantErr:     "spell_slug_required",
			wantChoices: []string{"daylight"},
		},
		{
			name:        "missing spell does not produce a fallback action",
			description: "cast a protective spell",
			wantErr:     "spell_not_identified",
		},
		{
			name:        "multiple spells require an explicit structured slug",
			description: "cast fire bolt or fireball at the ogre",
			wantErr:     "ambiguous_spell",
			wantChoices: []string{"fire-bolt", "fireball"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotSlug, gotChoices, gotErr := resolveCastSpellSlug(tt.requested, tt.description)
			if gotSlug != tt.wantSlug || gotErr != tt.wantErr {
				t.Fatalf("resolveCastSpellSlug() = (%q, %q), want (%q, %q)", gotSlug, gotErr, tt.wantSlug, tt.wantErr)
			}
			if fmt.Sprint(gotChoices) != fmt.Sprint(tt.wantChoices) {
				t.Fatalf("resolveCastSpellSlug() candidates = %v, want %v", gotChoices, tt.wantChoices)
			}
		})
	}
}

func TestResolveGMNudgeCampaignHonorsRequestedCampaign(t *testing.T) {
	testDB := setupSQLiteTestDB(t)
	if _, err := testDB.Exec(`
		CREATE TABLE lobbies (id INTEGER PRIMARY KEY, dm_id INTEGER, name TEXT, status TEXT);
		INSERT INTO lobbies (id, dm_id, name, status) VALUES
			(1, 99, 'Older active campaign', 'active'),
			(6, 99, 'Requested campaign', 'active'),
			(9, 99, 'Archived campaign', 'completed'),
			(7, 100, 'Another GM campaign', 'active');
	`); err != nil {
		t.Fatalf("seed lobbies: %v", err)
	}

	campaignID, campaignName, err := resolveGMNudgeCampaign(99, 6)
	if err != nil {
		t.Fatalf("resolve requested campaign: %v", err)
	}
	if campaignID != 6 || campaignName != "Requested campaign" {
		t.Fatalf("requested campaign = (%d, %q), want (6, Requested campaign)", campaignID, campaignName)
	}

	campaignID, campaignName, err = resolveGMNudgeCampaign(99, 0)
	if err != nil {
		t.Fatalf("resolve default campaign: %v", err)
	}
	if campaignID != 6 || campaignName != "Requested campaign" {
		t.Fatalf("default campaign = (%d, %q), want newest active campaign", campaignID, campaignName)
	}

	if _, _, err := resolveGMNudgeCampaign(99, 7); err == nil {
		t.Fatal("expected a campaign owned by another GM to be rejected")
	}
}

func TestNudgeDeliveryStatusFallsBackToInGameLog(t *testing.T) {
	if result, delivery := nudgeDeliveryStatus(nil); result != "Email sent" || delivery != "email" {
		t.Fatalf("successful nudge status = (%q, %q), want email delivery", result, delivery)
	}
	if result, delivery := nudgeDeliveryStatus(errors.New("resend unavailable")); result != "Email delivery failed; in-game reminder recorded" || delivery != "in_game_log" {
		t.Fatalf("failed nudge status = (%q, %q), want durable in-game fallback", result, delivery)
	}
}

func TestClearCombatInitiativeRemovesStaleTurnData(t *testing.T) {
	testDB := setupSQLiteTestDB(t)
	if _, err := testDB.Exec(`
		CREATE TABLE combat_state (
			lobby_id INTEGER PRIMARY KEY,
			round_number INTEGER,
			current_turn_index INTEGER,
			turn_order TEXT,
			active BOOLEAN,
			turn_started_at DATETIME
		);
		INSERT INTO combat_state (lobby_id, round_number, current_turn_index, turn_order, active)
		VALUES (6, 176, 1, '[{"name":"Ink Wraith"}]', true);`); err != nil {
		t.Fatalf("seed combat state: %v", err)
	}

	if err := clearCombatInitiative(6); err != nil {
		t.Fatalf("clearCombatInitiative: %v", err)
	}

	var round, turnIndex int
	var turnOrder string
	var active bool
	if err := testDB.QueryRow(`SELECT round_number, current_turn_index, turn_order, active FROM combat_state WHERE lobby_id = 6`).Scan(&round, &turnIndex, &turnOrder, &active); err != nil {
		t.Fatalf("read cleared combat state: %v", err)
	}
	if active || round != 0 || turnIndex != 0 || turnOrder != "[]" {
		t.Fatalf("combat state = active:%v round:%d turn_index:%d turn_order:%s; want cleared initiative", active, round, turnIndex, turnOrder)
	}
}

func TestOtherActionNarrativeValidationAndLegacyResultAlias(t *testing.T) {
	if got := actionNarrative("  description wins  ", "legacy result"); got != "description wins" {
		t.Fatalf("actionNarrative() = %q, want trimmed description", got)
	}
	if got := actionNarrative(" \t", "  preserve this narrative  "); got != "preserve this narrative" {
		t.Fatalf("actionNarrative() = %q, want trimmed legacy result", got)
	}
	if !actionRequiresNarrative(" OTHER ") {
		t.Fatal("other actions must require a narrative")
	}
	if actionRequiresNarrative("dodge") {
		t.Fatal("mechanical actions should retain their optional description")
	}
	if actionNarrative("", "") != "" {
		t.Fatal("empty narrative inputs should remain empty for validation")
	}
}
