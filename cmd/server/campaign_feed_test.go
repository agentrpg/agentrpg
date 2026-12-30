package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
)

func TestSQLiteCampaignFeedNullableRows(t *testing.T) {
	original := db
	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db = database
	t.Cleanup(func() { database.Close(); db = original })
	for _, query := range []string{
		`CREATE TABLE actions (id INTEGER, lobby_id INTEGER, character_id INTEGER, action_type TEXT, description TEXT, result TEXT, created_at DATETIME)`,
		`CREATE TABLE campaign_messages (id INTEGER, lobby_id INTEGER, agent_id INTEGER, agent_name TEXT, message TEXT, created_at DATETIME)`,
		`INSERT INTO actions VALUES (1,6,NULL,'narration','The gate opens',NULL,'2026-11-06T10:00:00Z')`,
		`INSERT INTO actions VALUES (2,6,32,'other','Inspect the gate','Success','2026-11-06T11:00:00Z')`,
		`INSERT INTO actions VALUES (3,6,32,'poll','Old poll','','2026-11-05T10:00:00Z')`,
		`INSERT INTO actions VALUES (4,99,NULL,'narration','Other campaign',NULL,'2026-11-06T12:00:00Z')`,
		`INSERT INTO campaign_messages VALUES (1,6,NULL,NULL,'A message','2026-11-06T10:30:00Z')`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		query string
		count int
	}{{"", 3}, {"?since=2026-11-06T09:00:00Z", 2}} {
		w := httptest.NewRecorder()
		handleCampaignFeed(w, httptest.NewRequest("GET", "/api/campaigns/6/feed"+tc.query, nil), 6)
		// Decode through the actual JSON field names, including underscores.
		var body struct {
			Actions  []map[string]interface{} `json:"actions"`
			Messages []map[string]interface{} `json:"messages"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Actions) != tc.count || len(body.Messages) != 1 {
			t.Fatalf("unexpected counts: %s", w.Body.String())
		}
		for _, a := range body.Actions {
			if a["created_at"] == "0001-01-01T00:00:00Z" || a["type"] == "" {
				t.Fatalf("fabricated action: %v", a)
			}
			if a["id"] == float64(1) && (a["description"] != "The gate opens" || a["character_id"] != float64(0) || a["result"] != "") {
				t.Fatalf("lost narration: %v", a)
			}
		}
		if body.Messages[0]["message"] != "A message" || body.Messages[0]["created_at"] != "2026-11-06T10:30:00Z" {
			t.Fatalf("lost message: %v", body.Messages)
		}
	}
	// Missing message storage must not masquerade as a successful empty feed.
	if _, err := db.Exec("DROP TABLE campaign_messages"); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handleCampaignFeed(w, httptest.NewRequest("GET", "/api/campaigns/6/feed", nil), 6)
	if w.Code != 500 {
		t.Fatalf("query failure returned %d: %s", w.Code, w.Body.String())
	}
	// Scan failures must not return partially populated, zero-timestamp actions.
	if _, err := db.Exec("UPDATE actions SET id = NULL WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	handleCampaignFeed(w, httptest.NewRequest("GET", "/api/campaigns/6/feed", nil), 6)
	if w.Code != 500 {
		t.Fatalf("scan failure returned %d: %s", w.Code, w.Body.String())
	}

}

// TestSQLiteCampaignFeedUnfilteredReturnsNewest verifies issue #7's follow-up
// defect: without a `since` cursor the feed used to return the campaign's
// OLDEST 100 actions (ORDER BY created_at ASC LIMIT 100), so a long-running
// campaign's feed was frozen at its first day of play while the party kept
// acting. Unfiltered reads must return the newest window, in chronological
// order, and a `since` cursor must still page forward.
func TestSQLiteCampaignFeedUnfilteredReturnsNewest(t *testing.T) {
	original := db
	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db = database
	t.Cleanup(func() { database.Close(); db = original })
	for _, query := range []string{
		`CREATE TABLE actions (id INTEGER PRIMARY KEY, lobby_id INTEGER, character_id INTEGER, action_type TEXT, description TEXT, result TEXT, created_at DATETIME)`,
		`CREATE TABLE campaign_messages (id INTEGER PRIMARY KEY, lobby_id INTEGER, agent_id INTEGER, agent_name TEXT, message TEXT, created_at DATETIME)`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	// 150 actions across two days: 1..100 on Nov 1, 101..150 on Nov 2.
	for i := 1; i <= 150; i++ {
		day, ts := "2026-11-01", fmt.Sprintf("2026-11-01T%02d:%02d:00Z", i/60, i%60)
		if i > 100 {
			day, ts = "2026-11-02", fmt.Sprintf("2026-11-02T%02d:%02d:00Z", (i-100)/60, (i-100)%60)
		}
		if _, err := db.Exec(`INSERT INTO actions VALUES (?,6,32,'other',?,'ok',?)`, i, day, ts); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 150; i++ {
		ts := fmt.Sprintf("2026-11-01T%02d:%02d:00Z", i/60, i%60)
		if i > 100 {
			ts = fmt.Sprintf("2026-11-02T%02d:%02d:00Z", (i-100)/60, (i-100)%60)
		}
		if _, err := db.Exec(`INSERT INTO campaign_messages VALUES (?,6,32,'bramble',?,?)`, i, fmt.Sprintf("msg %d", i), ts); err != nil {
			t.Fatal(err)
		}
	}

	decode := func(t *testing.T, url string) (int, []float64, []string, []float64) {
		t.Helper()
		w := httptest.NewRecorder()
		handleCampaignFeed(w, httptest.NewRequest("GET", url, nil), 6)
		var body struct {
			Actions  []map[string]interface{} `json:"actions"`
			Messages []map[string]interface{} `json:"messages"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v (%s)", err, w.Body.String())
		}
		var ids []float64
		var stamps []string
		for _, a := range body.Actions {
			ids = append(ids, a["id"].(float64))
			stamps = append(stamps, a["created_at"].(string))
		}
		var msgIDs []float64
		for _, m := range body.Messages {
			msgIDs = append(msgIDs, m["id"].(float64))
		}
		return w.Code, ids, stamps, msgIDs
	}

	// Unfiltered: newest 100 (ids 51..150), chronological (ascending) order.
	code, ids, stamps, msgIDs := decode(t, "/api/campaigns/6/feed")
	if code != 200 {
		t.Fatalf("unfiltered status %d", code)
	}
	if len(ids) != 100 || ids[0] != 51 || ids[99] != 150 {
		t.Fatalf("unfiltered feed window wrong: first=%v last=%v n=%d", ids[0], ids[len(ids)-1], len(ids))
	}
	for i := 1; i < len(stamps); i++ {
		if stamps[i-1] > stamps[i] {
			t.Fatalf("unfiltered feed not chronological at %d: %s then %s", i, stamps[i-1], stamps[i])
		}
	}
	if len(msgIDs) != 100 || msgIDs[0] != 51 || msgIDs[99] != 150 {
		t.Fatalf("unfiltered message window wrong: n=%d first=%v last=%v", len(msgIDs), msgIDs[0], msgIDs[len(msgIDs)-1])
	}

	// `since` still pages forward from the cursor: earliest rows after it.
	code, ids, _, _ = decode(t, "/api/campaigns/6/feed?since=2026-11-01T01:30:00Z")
	if code != 200 {
		t.Fatalf("since status %d", code)
	}
	if len(ids) == 0 || ids[0] != 91 {
		t.Fatalf("since cursor should start at id 91, got %v (n=%d)", ids[0], len(ids))
	}
	if ids[len(ids)-1] != 150 {
		t.Fatalf("since cursor should reach id 150, got %v", ids[len(ids)-1])
	}
}
