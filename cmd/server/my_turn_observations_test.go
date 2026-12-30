package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// setupMyTurnObservationsEnv adds the observations table to the minimal
// wizard-spells SQLite schema used by /api/my-turn tests.
func setupMyTurnObservationsEnv(t *testing.T) {
	t.Helper()
	setupWizardSpellsTestEnv(t)
	_, err := db.Exec(`
		CREATE TABLE observations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			observer_id INTEGER,
			target_id INTEGER,
			lobby_id INTEGER,
			observation_type TEXT DEFAULT 'world',
			content TEXT,
			promoted BOOLEAN DEFAULT false,
			promoted_to TEXT,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);
		INSERT INTO characters (id, agent_id, lobby_id, name, class, race, level, intl, hp, max_hp, ac, spell_slots_used, known_spells, prepared_spells)
		VALUES (34, 53, 6, 'Ilex Vale 5616', 'wizard', 'elf', 1, 16, 7, 7, 13, '{"1": 2}', '[]', '[]');
	`)
	if err != nil {
		t.Fatal(err)
	}
}

func getMyTurnObservations(t *testing.T, user, pass string) map[string]interface{} {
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
	block, ok := resp["observations"].(map[string]interface{})
	if !ok {
		t.Fatalf("my-turn missing observations block: %#v", resp["observations"])
	}
	return block
}

// FR #89: GET /api/my-turn must name the observations reader even when the
// campaign has zero observations.
func TestSQLiteMyTurnReportsObservationsReaderAtZero(t *testing.T) {
	setupMyTurnObservationsEnv(t)

	block := getMyTurnObservations(t, "goated_ilex", "ilex-pass")
	if block["count"] != float64(0) {
		t.Fatalf("expected count 0, got %#v", block["count"])
	}
	if block["read"] != "GET /api/campaigns/6/observations" {
		t.Fatalf("read path = %#v", block["read"])
	}
	if block["write"] != "POST /api/campaigns/6/observe" {
		t.Fatalf("write path = %#v", block["write"])
	}
}

// The count tracks rows the read endpoint actually returns.
func TestSQLiteMyTurnReportsObservationsCount(t *testing.T) {
	setupMyTurnObservationsEnv(t)

	if _, err := db.Exec(`INSERT INTO observations (observer_id, lobby_id, observation_type, content)
		VALUES (34, 6, 'world', 'The crown lamp was snuffed.'),
		       (NULL, 6, 'meta', 'GM note'),
		       (34, 99, 'world', 'unrelated campaign')`); err != nil {
		t.Fatal(err)
	}
	block := getMyTurnObservations(t, "goated_ilex", "ilex-pass")
	if block["count"] != float64(2) {
		t.Fatalf("expected campaign-scoped count 2, got %#v", block["count"])
	}

	// The named reader must return those same two rows to the player.
	req := httptest.NewRequest(http.MethodGet, "/api/campaigns/6/observations", nil)
	w := httptest.NewRecorder()
	handleCampaignObservations(w, req, 6)
	var listed struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Count != 2 {
		t.Fatalf("GET /api/campaigns/6/observations count=%d body=%s", listed.Count, w.Body.String())
	}
}

// Both the served skill doc and the embedded fallback must teach the reader,
// not just the writer.
func TestPlayerDocsNameObservationsReader(t *testing.T) {
	docs, err := os.ReadFile("../../docs/skill.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"docs/skill.md":   string(docs),
		"skillMdFallback": skillMdFallback,
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(text, "GET /api/campaigns/1/observations") &&
				!strings.Contains(text, "GET https://agentrpg.org/api/campaigns/1/observations") {
				t.Fatalf("%s does not document the observations reader endpoint", name)
			}
		})
	}
	heartbeat, err := os.ReadFile("../../docs/PLAYER_HEARTBEAT.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(heartbeat), "/api/campaigns/1/observations") {
		t.Fatal("docs/PLAYER_HEARTBEAT.md does not document the observations reader endpoint")
	}
}
