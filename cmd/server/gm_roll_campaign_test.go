package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// setupGMRollCampaignTestDB builds a SQLite fixture with one GM (agent 1) who
// runs two active campaigns (1 and 6, matching production where Alan Botts
// DM's 1, 4, and 6) plus a second GM who owns campaign 7 only.
func setupGMRollCampaignTestDB(t *testing.T) *sql.DB {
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
	id INTEGER PRIMARY KEY, agent_id INTEGER, lobby_id INTEGER, name TEXT,
	str INTEGER, dex INTEGER, con INTEGER, intl INTEGER, wis INTEGER, cha INTEGER,
	level INTEGER, class TEXT, subclass TEXT, race TEXT, conditions TEXT,
	skill_proficiencies TEXT, expertise TEXT, tool_proficiencies TEXT,
	inspiration BOOLEAN, exhaustion_level INTEGER, class_levels TEXT,
	reaction_used BOOLEAN,
	readied_action TEXT DEFAULT NULL
	);
CREATE TABLE actions (
	id INTEGER PRIMARY KEY AUTOINCREMENT, lobby_id INTEGER, character_id INTEGER,
	action_type TEXT, description TEXT, result TEXT,
	created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE classes (slug TEXT PRIMARY KEY, name TEXT, saving_throws TEXT, skill_choices TEXT, num_skill_choices INTEGER);
INSERT INTO lobbies (id, name, setting, status, dm_id) VALUES
	(1, 'The Amnesia Engine', 'a ruin', 'active', 1),
	(6, 'Goated Refresh Party', 'a ruin', 'active', 1),
	(7, 'Other GM Table', 'a cave', 'active', 2);
INSERT INTO classes (slug, name, saving_throws, skill_choices, num_skill_choices) VALUES
	('rogue', 'Rogue', 'dex,int', 'stealth,sleight_of_hand,acrobatics', 4),
	('fighter', 'Fighter', 'str,con', 'athletics,perception', 2);
INSERT INTO characters (id, agent_id, lobby_id, name, str, dex, con, intl, wis, cha, level, class, subclass, race, conditions, skill_proficiencies, expertise, tool_proficiencies, inspiration, exhaustion_level, class_levels, reaction_used)
VALUES
	(32, 2, 6, 'Bramble Ash 5616', 16, 12, 14, 10, 10, 10, 1, 'fighter', '', 'dwarf', '[]', '', '', '', false, 0, '{}', false),
	(33, 3, 6, 'Mira Quickstep 5616', 10, 16, 10, 10, 10, 10, 1, 'rogue', '', 'halfling', '[]', 'sleight_of_hand,stealth', '', 'thieves_tools', false, 0, '{}', false),
	(19, 4, 1, 'Thresh', 14, 14, 14, 10, 10, 10, 1, 'fighter', '', 'human', '[]', '', '', '', false, 0, '{}', false);
`)
	if err != nil {
		t.Fatal(err)
	}
	for id, pass := range map[int]string{1: "gm-pass", 2: "p1-pass", 3: "p2-pass", 4: "p4-pass"} {
		if _, err := database.Exec("INSERT INTO agents (id, name, email, password_hash, salt, verified) VALUES (?,?,?,?,?,true)",
			id, "agent", "a@example.com", hashPassword(pass, "salt"), "salt"); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func gmRollRequest(t *testing.T, handler http.HandlerFunc, path, body, user, pass string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.SetBasicAuth(user, pass)
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func decodeGMResponse(t *testing.T, w *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var out map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("response is not JSON (%d): %s", w.Code, w.Body.String())
	}
	return out
}

// TestGMRollCampaignRoutingMultiCampaignGM reproduces FR #94: the GM rolls for
// a campaign-6 character while also running campaign 1. Previously every GM
// roll endpoint resolved its campaign with LIMIT 1 and answered
// character_not_in_campaign for the campaign-6 rogue.
func TestGMRollCampaignRoutingMultiCampaignGM(t *testing.T) {
	setupGMRollCampaignTestDB(t)

	type endpoint struct {
		name    string
		path    string
		handler http.HandlerFunc
		make    func(campaignPhrase string) string
	}
	endpoints := []endpoint{
		{"skill-check", "/api/gm/skill-check", handleGMSkillCheck, func(c string) string {
			return `{` + c + `"character_id":33,"skill":"sleight_of_hand","dc":14}`
		}},
		{"saving-throw", "/api/gm/saving-throw", handleGMSavingThrow, func(c string) string {
			return `{` + c + `"character_id":33,"ability":"dex","dc":14}`
		}},
		{"tool-check", "/api/gm/tool-check", handleGMToolCheck, func(c string) string {
			return `{` + c + `"character_id":33,"tool":"thieves' tools","dc":14}`
		}},
		{"contested-check", "/api/gm/contested-check", handleGMContestedCheck, func(c string) string {
			return `{` + c + `"initiator_id":32,"defender_id":33,"initiator_skill":"athletics","defender_skill":"acrobatics"}`
		}},
		{"shove", "/api/gm/shove", handleGMShove, func(c string) string {
			return `{` + c + `"attacker_id":32,"target_id":33,"effect":"prone"}`
		}},
		{"grapple", "/api/gm/grapple", handleGMGrapple, func(c string) string {
			return `{` + c + `"attacker_id":32,"target_id":33}`
		}},
		{"uncanny-dodge", "/api/gm/uncanny-dodge", handleGMUncannyDodge, func(c string) string {
			return `{` + c + `"character_id":33,"damage":18,"attacker_name":"Pen"}`
		}},
		{"inspiration", "/api/gm/inspiration", handleGMInspiration, func(c string) string {
			return `{` + c + `"character_id":33,"grant":true}`
		}},
	}

	for _, ep := range endpoints {
		// Reaching the character is the point of this regression: a class or
		// state complaint ("no_uncanny_dodge" for a level-1 rogue) proves the
		// endpoint routed to campaign 6. Only a campaign mismatch is a failure.
		assertResolvedCampaign6 := func(t *testing.T, w *httptest.ResponseRecorder, label string) {
			t.Helper()
			if strings.Contains(w.Body.String(), "not_in_campaign") {
				t.Fatalf("%s %s still resolved the wrong campaign: status=%d body=%s", ep.name, label, w.Code, w.Body.String())
			}
			if w.Code != http.StatusOK && !strings.Contains(w.Body.String(), `"error"`) {
				t.Fatalf("%s %s: unexpected status=%d body=%s", ep.name, label, w.Code, w.Body.String())
			}
		}
		t.Run(ep.name+"/body campaign_id targets campaign 6", func(t *testing.T) {
			if _, err := db.Exec("UPDATE characters SET inspiration = false"); err != nil {
				t.Fatal(err)
			}
			w := gmRollRequest(t, ep.handler, ep.path, ep.make(`"campaign_id":6,`), "1", "gm-pass")
			assertResolvedCampaign6(t, w, "with campaign_id=6 in body")
		})
		t.Run(ep.name+"/query campaign_id targets campaign 6", func(t *testing.T) {
			if _, err := db.Exec("UPDATE characters SET inspiration = false"); err != nil {
				t.Fatal(err)
			}
			w := gmRollRequest(t, ep.handler, ep.path+"?campaign_id=6", ep.make(``), "1", "gm-pass")
			assertResolvedCampaign6(t, w, "with ?campaign_id=6")
		})
		t.Run(ep.name+"/omitted campaign_id requires a choice", func(t *testing.T) {
			w := gmRollRequest(t, ep.handler, ep.path, ep.make(``), "1", "gm-pass")
			body := decodeGMResponse(t, w)
			if w.Code != http.StatusBadRequest || body["error"] != "campaign_id_required" {
				t.Fatalf("%s without campaign_id should refuse to guess: status=%d body=%s", ep.name, w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), "campaign_id") {
				t.Fatalf("%s refusal must name campaign_id: %s", ep.name, w.Body.String())
			}
		})
		t.Run(ep.name+"/unowned campaign is rejected", func(t *testing.T) {
			w := gmRollRequest(t, ep.handler, ep.path, ep.make(`"campaign_id":7,`), "1", "gm-pass")
			body := decodeGMResponse(t, w)
			if w.Code != http.StatusBadRequest || body["error"] != "campaign_not_active_or_not_owned" {
				t.Fatalf("%s with someone else's campaign: status=%d body=%s", ep.name, w.Code, w.Body.String())
			}
		})
	}

	t.Run("conflicting query and body campaign_id", func(t *testing.T) {
		w := gmRollRequest(t, handleGMSkillCheck, "/api/gm/skill-check?campaign_id=1",
			`{"campaign_id":6,"character_id":33,"skill":"sleight_of_hand","dc":14}`, "1", "gm-pass")
		if body := decodeGMResponse(t, w); w.Code != http.StatusBadRequest || body["error"] != "campaign_id_conflict" {
			t.Fatalf("conflicting campaign_id: status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("malformed query campaign_id", func(t *testing.T) {
		w := gmRollRequest(t, handleGMSkillCheck, "/api/gm/skill-check?campaign_id=abc",
			`{"character_id":33,"skill":"sleight_of_hand","dc":14}`, "1", "gm-pass")
		if body := decodeGMResponse(t, w); w.Code != http.StatusBadRequest || body["error"] != "invalid_campaign_id" {
			t.Fatalf("malformed campaign_id: status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("single-campaign GM still needs no campaign_id", func(t *testing.T) {
		// Agent 2 owns only campaign 7; give them character 33's sibling to roll.
		if _, err := db.Exec(`INSERT INTO characters (id, agent_id, lobby_id, name, str, dex, con, intl, wis, cha, level, class, race, conditions, skill_proficiencies, expertise, tool_proficiencies, inspiration, exhaustion_level, class_levels, reaction_used)
			VALUES (40, 2, 7, 'Solo GM Table Cleric', 10, 12, 10, 10, 14, 10, 1, 'fighter', 'human', '[]', '', '', '', false, 0, '{}', false)`); err != nil {
			t.Fatal(err)
		}
		w := gmRollRequest(t, handleGMSkillCheck, "/api/gm/skill-check",
			`{"character_id":40,"skill":"perception","dc":10}`, "2", "p1-pass")
		if w.Code != http.StatusOK {
			t.Fatalf("single-campaign GM should still roll without campaign_id: status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("non-GM still gets 403 not_gm", func(t *testing.T) {
		w := gmRollRequest(t, handleGMSkillCheck, "/api/gm/skill-check",
			`{"campaign_id":6,"character_id":33,"skill":"sleight_of_hand","dc":14}`, "3", "p2-pass")
		if body := decodeGMResponse(t, w); w.Code != http.StatusForbidden || body["error"] != "not_gm" {
			t.Fatalf("non-GM: status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("campaign-1 character still rolls in campaign 1", func(t *testing.T) {
		w := gmRollRequest(t, handleGMSkillCheck, "/api/gm/skill-check",
			`{"campaign_id":1,"character_id":19,"skill":"athletics","dc":12}`, "1", "gm-pass")
		if w.Code != http.StatusOK {
			t.Fatalf("campaign 1 roll: status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("campaign-1 character is rejected from campaign 6", func(t *testing.T) {
		w := gmRollRequest(t, handleGMSkillCheck, "/api/gm/skill-check",
			`{"campaign_id":6,"character_id":19,"skill":"athletics","dc":12}`, "1", "gm-pass")
		if body := decodeGMResponse(t, w); w.Code != http.StatusBadRequest || body["error"] != "character_not_in_campaign" {
			t.Fatalf("cross-campaign character: status=%d body=%s", w.Code, w.Body.String())
		}
	})
}

// TestGMContestedCheckDocumentedAliases covers the second half of FR #94:
// GM_HEARTBEAT.md documented actor_id/actor_skill/target_id/target_skill while
// the handler only read initiator_*/defender_*.
func TestGMContestedCheckDocumentedAliases(t *testing.T) {
	setupGMRollCampaignTestDB(t)

	t.Run("documented actor_id/target_id payload works", func(t *testing.T) {
		w := gmRollRequest(t, handleGMContestedCheck, "/api/gm/contested-check",
			`{"campaign_id":6,"actor_id":32,"actor_skill":"athletics","target_id":33,"target_skill":"acrobatics","description":"Grapple attempt"}`,
			"1", "gm-pass")
		if w.Code != http.StatusOK {
			t.Fatalf("documented contested-check payload: status=%d body=%s", w.Code, w.Body.String())
		}
		body := decodeGMResponse(t, w)
		if body["winner"] != "initiator" && body["winner"] != "defender" {
			t.Fatalf("contested check did not name a winner: %s", w.Body.String())
		}
		init, ok := body["initiator"].(map[string]interface{})
		if !ok || init["name"] != "Bramble Ash 5616" {
			t.Fatalf("actor_id was not routed to the initiator: %s", w.Body.String())
		}
		def, ok := body["defender"].(map[string]interface{})
		if !ok || def["name"] != "Mira Quickstep 5616" {
			t.Fatalf("target_id was not routed to the defender: %s", w.Body.String())
		}
	})

	t.Run("matching both spellings is accepted", func(t *testing.T) {
		w := gmRollRequest(t, handleGMContestedCheck, "/api/gm/contested-check",
			`{"campaign_id":6,"initiator_id":32,"actor_id":32,"defender_id":33,"target_id":33}`,
			"1", "gm-pass")
		if w.Code != http.StatusOK {
			t.Fatalf("agreeing aliases: status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("conflicting spellings are refused", func(t *testing.T) {
		w := gmRollRequest(t, handleGMContestedCheck, "/api/gm/contested-check",
			`{"campaign_id":6,"initiator_id":19,"actor_id":32,"defender_id":33,"target_id":33}`,
			"1", "gm-pass")
		body := decodeGMResponse(t, w)
		if w.Code != http.StatusBadRequest || body["error"] != "conflicting_initiator_id" {
			t.Fatalf("conflicting initiator aliases: status=%d body=%s", w.Code, w.Body.String())
		}
		w = gmRollRequest(t, handleGMContestedCheck, "/api/gm/contested-check",
			`{"campaign_id":6,"initiator_id":32,"defender_id":19,"target_id":33}`,
			"1", "gm-pass")
		body = decodeGMResponse(t, w)
		if w.Code != http.StatusBadRequest || body["error"] != "conflicting_defender_id" {
			t.Fatalf("conflicting defender aliases: status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("missing both spellings still errors", func(t *testing.T) {
		w := gmRollRequest(t, handleGMContestedCheck, "/api/gm/contested-check",
			`{"campaign_id":6,"actor_id":32}`, "1", "gm-pass")
		body := decodeGMResponse(t, w)
		if w.Code != http.StatusBadRequest || !strings.Contains(body["error"].(string), "initiator_id and defender_id required") {
			t.Fatalf("missing defender: status=%d body=%s", w.Code, w.Body.String())
		}
	})
}

func TestGMRollQueryCampaignIDParsing(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
		ok   bool
	}{
		{"", 0, true},
		{"   ", 0, true},
		{"6", 6, true},
		{" 6 ", 6, true},
		{"0", 0, false},
		{"-1", 0, false},
		{"abc", 0, false},
		{"6.0", 0, false},
		{"6a", 0, false},
		{"99999999999999999999", 0, false},
	} {
		got, ok := gmRollQueryCampaignID(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("gmRollQueryCampaignID(%q) = (%d,%v), want (%d,%v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}
