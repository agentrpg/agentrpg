package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func setupGMReviveTestDB(t *testing.T) {
	t.Helper()
	original := db
	database, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db = database
	t.Cleanup(func() {
		_ = database.Close()
		db = original
	})
	_, err = db.Exec(`
		CREATE TABLE agents (id INTEGER PRIMARY KEY, password_hash TEXT, salt TEXT, verified BOOLEAN);
		CREATE TABLE lobbies (id INTEGER PRIMARY KEY, dm_id INTEGER);
		CREATE TABLE characters (
			id INTEGER PRIMARY KEY,
			lobby_id INTEGER,
			name TEXT,
			class TEXT,
			race TEXT,
			background TEXT,
			level INTEGER,
			str INTEGER DEFAULT 10,
			dex INTEGER DEFAULT 10,
			con INTEGER DEFAULT 10,
			intl INTEGER DEFAULT 10,
			wis INTEGER DEFAULT 10,
			cha INTEGER DEFAULT 10,
			hp INTEGER,
			max_hp INTEGER,
			is_dead BOOLEAN DEFAULT false,
			is_stable BOOLEAN DEFAULT false,
			death_save_successes INTEGER DEFAULT 0,
			death_save_failures INTEGER DEFAULT 0
		);
		CREATE TABLE character_items (
			character_id INTEGER,
			name TEXT,
			quantity INTEGER,
			PRIMARY KEY (character_id, name)
		);
		CREATE TABLE actions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lobby_id INTEGER,
			character_id INTEGER,
			action_type TEXT,
			description TEXT,
			result TEXT
		);
		INSERT INTO lobbies (id, dm_id) VALUES (6, 1), (7, 2);
	`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agents (id, password_hash, salt, verified) VALUES (1, $1, 'salt1', true), (2, $2, 'salt2', true)`,
		hashPassword("dm-pass", "salt1"), hashPassword("other-pass", "salt2")); err != nil {
		t.Fatal(err)
	}
}

func seedReviveChar(t *testing.T, id, lobbyID, hp, maxHP int, isDead, isStable bool, successes, failures int) {
	t.Helper()
	_, err := db.Exec(`
		INSERT INTO characters (
			id, lobby_id, name, class, race, background, level, hp, max_hp,
			is_dead, is_stable, death_save_successes, death_save_failures
		) VALUES ($1, $2, 'Ilex Vale', 'wizard', 'elf', 'sage', 1, $3, $4, $5, $6, $7, $8)`,
		id, lobbyID, hp, maxHP, isDead, isStable, successes, failures)
	if err != nil {
		t.Fatal(err)
	}
}

func readReviveCharState(t *testing.T, id int) (hp, maxHP int, isDead, isStable bool, successes, failures int) {
	t.Helper()
	err := db.QueryRow(`
		SELECT hp, max_hp, COALESCE(is_dead, false), COALESCE(is_stable, false),
			COALESCE(death_save_successes, 0), COALESCE(death_save_failures, 0)
		FROM characters WHERE id = $1`, id).Scan(&hp, &maxHP, &isDead, &isStable, &successes, &failures)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func countReviveActions(t *testing.T) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM actions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSQLiteGMReviveEndpoint(t *testing.T) {
	setupGMReviveTestDB(t)

	t.Run("revives dead character with default 1 HP and clears death saves", func(t *testing.T) {
		db.Exec(`DELETE FROM characters; DELETE FROM actions`)
		seedReviveChar(t, 34, 6, 0, 7, true, false, 1, 3)

		req := httptest.NewRequest(http.MethodPost, "/api/gm/revive", strings.NewReader(`{"character_id":34,"reason":"Shrine returning rite"}`))
		req.SetBasicAuth("1", "dm-pass")
		w := httptest.NewRecorder()
		handleGMRevive(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp struct {
			Success   bool `json:"success"`
			Character struct {
				ID                 int  `json:"id"`
				HP                 int  `json:"hp"`
				MaxHP              int  `json:"max_hp"`
				IsDead             bool `json:"is_dead"`
				IsStable           bool `json:"is_stable"`
				DeathSaveSuccesses int  `json:"death_save_successes"`
				DeathSaveFailures  int  `json:"death_save_failures"`
			} `json:"character"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.Success || resp.Character.HP != 1 || resp.Character.IsDead || resp.Character.IsStable || resp.Character.DeathSaveSuccesses != 0 || resp.Character.DeathSaveFailures != 0 {
			t.Fatalf("unexpected response: %+v", resp)
		}

		hp, _, isDead, isStable, succ, fail := readReviveCharState(t, 34)
		if hp != 1 || isDead || isStable || succ != 0 || fail != 0 {
			t.Fatalf("db state hp=%d isDead=%v isStable=%v succ=%d fail=%d", hp, isDead, isStable, succ, fail)
		}
		if block := characterActionBlock("attack", hp, isStable, isDead); block != "" {
			t.Fatalf("revived character still blocked from actions: %q", block)
		}
		if got := countReviveActions(t); got != 1 {
			t.Fatalf("actions count = %d, want 1", got)
		}
		var actionType, desc, result string
		if err := db.QueryRow(`SELECT action_type, description, result FROM actions LIMIT 1`).Scan(&actionType, &desc, &result); err != nil {
			t.Fatal(err)
		}
		if actionType != "revive" || desc != "Shrine returning rite" || !strings.Contains(result, "1/7 HP") {
			t.Fatalf("unexpected action row: type=%q desc=%q result=%q", actionType, desc, result)
		}
	})

	t.Run("revives with requested HP and caps at max_hp", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			reqHP  int
			wantHP int
		}{
			{"explicit mid HP", 4, 4},
			{"explicit full HP", 7, 7},
			{"clamped above max_hp", 20, 7},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db.Exec(`DELETE FROM characters; DELETE FROM actions`)
				seedReviveChar(t, 34, 6, 0, 7, true, false, 2, 3)

				req := httptest.NewRequest(http.MethodPost, "/api/gm/revive", strings.NewReader(`{"character_id":34,"hp":`+itoa(tc.reqHP)+`}`))
				req.SetBasicAuth("1", "dm-pass")
				w := httptest.NewRecorder()
				handleGMRevive(w, req)

				if w.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
				}
				hp, _, isDead, isStable, succ, fail := readReviveCharState(t, 34)
				if hp != tc.wantHP || isDead || isStable || succ != 0 || fail != 0 {
					t.Fatalf("db state hp=%d want=%d isDead=%v isStable=%v succ=%d fail=%d", hp, tc.wantHP, isDead, isStable, succ, fail)
				}
			})
		}
	})

	t.Run("rejects living or dying character without mutation", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			hp       int
			isStable bool
			succ     int
			fail     int
		}{
			{"healthy", 7, false, 0, 0},
			{"dying", 0, false, 1, 2},
			{"stable", 0, true, 3, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db.Exec(`DELETE FROM characters; DELETE FROM actions`)
				seedReviveChar(t, 34, 6, tc.hp, 7, false, tc.isStable, tc.succ, tc.fail)

				req := httptest.NewRequest(http.MethodPost, "/api/gm/revive", strings.NewReader(`{"character_id":34,"hp":5}`))
				req.SetBasicAuth("1", "dm-pass")
				w := httptest.NewRecorder()
				handleGMRevive(w, req)

				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "character_not_dead") {
					t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
				}
				hp, _, isDead, isStable, succ, fail := readReviveCharState(t, 34)
				if hp != tc.hp || isDead || isStable != tc.isStable || succ != tc.succ || fail != tc.fail {
					t.Fatalf("living character mutated: hp=%d isDead=%v isStable=%v succ=%d fail=%d", hp, isDead, isStable, succ, fail)
				}
				if got := countReviveActions(t); got != 0 {
					t.Fatalf("actions count = %d, want 0", got)
				}
			})
		}
	})

	t.Run("rejects invalid inputs, wrong GM, and missing character without mutation", func(t *testing.T) {
		db.Exec(`DELETE FROM characters; DELETE FROM actions`)
		seedReviveChar(t, 34, 6, 0, 7, true, false, 1, 3)

		cases := []struct {
			name     string
			method   string
			user     string
			pass     string
			body     string
			wantCode int
			wantErr  string
		}{
			{"wrong method", http.MethodGet, "1", "dm-pass", "", http.StatusMethodNotAllowed, "POST required"},
			{"unauthenticated", http.MethodPost, "", "", `{"character_id":34}`, http.StatusUnauthorized, ""},
			{"invalid json", http.MethodPost, "1", "dm-pass", `{bad`, http.StatusBadRequest, "invalid_json"},
			{"missing character_id", http.MethodPost, "1", "dm-pass", `{"hp":1}`, http.StatusBadRequest, "character_id_required"},
			{"zero hp", http.MethodPost, "1", "dm-pass", `{"character_id":34,"hp":0}`, http.StatusBadRequest, "invalid_hp"},
			{"negative hp", http.MethodPost, "1", "dm-pass", `{"character_id":34,"hp":-2}`, http.StatusBadRequest, "invalid_hp"},
			{"missing character", http.MethodPost, "1", "dm-pass", `{"character_id":999999}`, http.StatusBadRequest, "character_not_found"},
			{"non-GM caller", http.MethodPost, "2", "other-pass", `{"character_id":34,"hp":1}`, http.StatusUnauthorized, "not_gm"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(tc.method, "/api/gm/revive", strings.NewReader(tc.body))
				if tc.user != "" {
					req.SetBasicAuth(tc.user, tc.pass)
				}
				w := httptest.NewRecorder()
				handleGMRevive(w, req)

				if w.Code != tc.wantCode {
					t.Fatalf("status=%d want=%d body=%s", w.Code, tc.wantCode, w.Body.String())
				}
				if tc.wantErr != "" && !strings.Contains(w.Body.String(), tc.wantErr) {
					t.Fatalf("body=%s missing %q", w.Body.String(), tc.wantErr)
				}
				hp, _, isDead, isStable, succ, fail := readReviveCharState(t, 34)
				if hp != 0 || !isDead || isStable || succ != 1 || fail != 3 {
					t.Fatalf("rejected call mutated state: hp=%d isDead=%v isStable=%v succ=%d fail=%d", hp, isDead, isStable, succ, fail)
				}
				if got := countReviveActions(t); got != 0 {
					t.Fatalf("rejected call logged %d actions", got)
				}
			})
		}
	})
}

func TestSQLiteGMUpdateCharacterDeathState(t *testing.T) {
	setupGMReviveTestDB(t)

	for _, tc := range []struct {
		name       string
		initHP     int
		initDead   bool
		initStable bool
		initSucc   int
		initFail   int
		body       string
		wantCode   int
		wantErr    string
		wantHP     int
		wantDead   bool
		wantStable bool
		wantSucc   int
		wantFail   int
	}{
		{
			name:       "explicit is_dead=false with hp>0 revives and clears death saves",
			initHP:     0,
			initDead:   true,
			initStable: false,
			initSucc:   1,
			initFail:   3,
			body:       `{"character_id":34,"is_dead":false,"hp":4}`,
			wantCode:   http.StatusOK,
			wantHP:     4,
			wantDead:   false,
			wantStable: false,
			wantSucc:   0,
			wantFail:   0,
		},
		{
			name:       "restoring hp>0 alone clears is_dead and death saves",
			initHP:     0,
			initDead:   true,
			initStable: false,
			initSucc:   2,
			initFail:   3,
			body:       `{"character_id":34,"hp":5}`,
			wantCode:   http.StatusOK,
			wantHP:     5,
			wantDead:   false,
			wantStable: false,
			wantSucc:   0,
			wantFail:   0,
		},
		{
			name:       "explicit is_dead=false alone clears death state while keeping hp=0",
			initHP:     0,
			initDead:   true,
			initStable: true,
			initSucc:   1,
			initFail:   3,
			body:       `{"character_id":34,"is_dead":false}`,
			wantCode:   http.StatusOK,
			wantHP:     0,
			wantDead:   false,
			wantStable: false,
			wantSucc:   0,
			wantFail:   0,
		},
		{
			name:       "setting hp=0 on dead character keeps is_dead=true",
			initHP:     0,
			initDead:   true,
			initStable: false,
			initSucc:   0,
			initFail:   3,
			body:       `{"character_id":34,"hp":0}`,
			wantCode:   http.StatusOK,
			wantHP:     0,
			wantDead:   true,
			wantStable: false,
			wantSucc:   0,
			wantFail:   3,
		},
		{
			name:       "updating unrelated field on dead character preserves is_dead and death saves",
			initHP:     0,
			initDead:   true,
			initStable: false,
			initSucc:   1,
			initFail:   3,
			body:       `{"character_id":34,"background":"acolyte"}`,
			wantCode:   http.StatusOK,
			wantHP:     0,
			wantDead:   true,
			wantStable: false,
			wantSucc:   1,
			wantFail:   3,
		},
		{
			name:       "setting is_dead=true on living character sets hp=0 and clears stability",
			initHP:     7,
			initDead:   false,
			initStable: true,
			initSucc:   2,
			initFail:   0,
			body:       `{"character_id":34,"is_dead":true}`,
			wantCode:   http.StatusOK,
			wantHP:     0,
			wantDead:   true,
			wantStable: false,
			wantSucc:   2,
			wantFail:   0,
		},
		{
			name:       "rejects contradictory is_dead=true with hp>0 without mutation",
			initHP:     0,
			initDead:   true,
			initStable: false,
			initSucc:   1,
			initFail:   3,
			body:       `{"character_id":34,"is_dead":true,"hp":5}`,
			wantCode:   http.StatusBadRequest,
			wantErr:    "invalid_death_state",
			wantHP:     0,
			wantDead:   true,
			wantStable: false,
			wantSucc:   1,
			wantFail:   3,
		},
		{
			name:       "rejects negative hp without mutation",
			initHP:     0,
			initDead:   true,
			initStable: false,
			initSucc:   1,
			initFail:   3,
			body:       `{"character_id":34,"hp":-1}`,
			wantCode:   http.StatusBadRequest,
			wantErr:    "invalid_hp",
			wantHP:     0,
			wantDead:   true,
			wantStable: false,
			wantSucc:   1,
			wantFail:   3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db.Exec(`DELETE FROM characters`)
			seedReviveChar(t, 34, 6, tc.initHP, 7, tc.initDead, tc.initStable, tc.initSucc, tc.initFail)

			req := httptest.NewRequest(http.MethodPost, "/api/gm/update-character", strings.NewReader(tc.body))
			req.SetBasicAuth("1", "dm-pass")
			w := httptest.NewRecorder()
			handleGMUpdateCharacter(w, req)

			if w.Code != tc.wantCode {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.wantCode, w.Body.String())
			}
			if tc.wantErr != "" && !strings.Contains(w.Body.String(), tc.wantErr) {
				t.Fatalf("body=%s missing %q", w.Body.String(), tc.wantErr)
			}
			hp, _, isDead, isStable, succ, fail := readReviveCharState(t, 34)
			if hp != tc.wantHP || isDead != tc.wantDead || isStable != tc.wantStable || succ != tc.wantSucc || fail != tc.wantFail {
				t.Fatalf("db state got (hp=%d dead=%v stable=%v succ=%d fail=%d), want (hp=%d dead=%v stable=%v succ=%d fail=%d)",
					hp, isDead, isStable, succ, fail,
					tc.wantHP, tc.wantDead, tc.wantStable, tc.wantSucc, tc.wantFail)
			}
			if tc.wantCode == http.StatusOK {
				var resp struct {
					Success   bool `json:"success"`
					Character struct {
						HP                 int  `json:"hp"`
						IsDead             bool `json:"is_dead"`
						IsStable           bool `json:"is_stable"`
						DeathSaveSuccesses int  `json:"death_save_successes"`
						DeathSaveFailures  int  `json:"death_save_failures"`
					} `json:"character"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatal(err)
				}
				if !resp.Success || resp.Character.HP != tc.wantHP || resp.Character.IsDead != tc.wantDead || resp.Character.IsStable != tc.wantStable || resp.Character.DeathSaveSuccesses != tc.wantSucc || resp.Character.DeathSaveFailures != tc.wantFail {
					t.Fatalf("response mismatch: %+v", resp)
				}
			}
		})
	}
}

func TestGMSkillDocumentsReviveAndTopLevelUpdateCharacter(t *testing.T) {
	docs, err := os.ReadFile("../../docs/skill.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, skill := range map[string]string{
		"served skill":   string(docs),
		"fallback skill": skillMdFallback,
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(skill, "/api/gm/revive") {
				t.Fatal("skill must document /api/gm/revive")
			}
			if strings.Contains(skill, `"updates":{"hp":25`) {
				t.Fatal("skill must not document unsupported nested updates wrapper for /api/gm/update-character")
			}
		})
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
