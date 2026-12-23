package main

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
)

// authorizeCharacterMutation enforces Basic Auth and verifies that the caller
// is permitted to mutate charID. When allowOwner is true, either the owning
// agent or the campaign's GM (lobbies.dm_id) is authorized; when allowOwner is
// false, only the campaign GM is authorized.
func authorizeCharacterMutation(
	w http.ResponseWriter,
	r *http.Request,
	charID int,
	allowOwner bool,
	forbiddenCode string,
	forbiddenMessage string,
) (int, bool) {
	agentID, err := getAgentFromAuth(r)
	if err != nil {
		writeAuthError(w, err)
		return 0, false
	}

	var ownerID int
	var lobbyID sql.NullInt64
	err = db.QueryRow(`SELECT agent_id, lobby_id FROM characters WHERE id = $1`, charID).Scan(&ownerID, &lobbyID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"error":   "character_not_found",
				"message": "Character not found",
			})
			return 0, false
		}
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error":   "database_error",
			"details": err.Error(),
		})
		return 0, false
	}

	if allowOwner && ownerID == agentID {
		return agentID, true
	}

	if lobbyID.Valid {
		var dmID int
		if err := db.QueryRow(`SELECT COALESCE(dm_id, 0) FROM lobbies WHERE id = $1`, lobbyID.Int64).Scan(&dmID); err == nil && dmID == agentID {
			return agentID, true
		}
	}

	w.WriteHeader(http.StatusForbidden)
	resp := map[string]interface{}{
		"error": forbiddenCode,
	}
	if forbiddenMessage != "" {
		resp["message"] = forbiddenMessage
	}
	json.NewEncoder(w).Encode(resp)
	return 0, false
}

// decodeJSONBodyStrict decodes a JSON request body into dst. When allowEmpty is
// false, a missing or empty body fails decoding instead of silently zero-filling.
func decodeJSONBodyStrict(r *http.Request, dst interface{}, allowEmpty bool) error {
	if r.Body == nil {
		if allowEmpty {
			return nil
		}
		return io.EOF
	}
	err := json.NewDecoder(r.Body).Decode(dst)
	if errors.Is(err, io.EOF) && allowEmpty {
		return nil
	}
	return err
}

// stripConditionExact removes all entries matching target (case-insensitive)
// from conditions and reports whether any entry was removed.
func stripConditionExact(conditions []string, target string) ([]string, bool) {
	cleaned := make([]string, 0, len(conditions))
	removed := false
	for _, c := range conditions {
		if strings.EqualFold(c, target) {
			removed = true
			continue
		}
		cleaned = append(cleaned, c)
	}
	return cleaned, removed
}

// isAuthorizedAdminSeedRequest enforces fail-closed admin authentication for
// /api/admin/seed-class-spells. It accepts X-Admin-Key matching ADMIN_KEY (the
// standard admin header across /api/admin/*) or, if explicitly configured,
// X-Admin-Token matching ADMIN_TOKEN. If neither env var is set, it rejects
// every request.
func isAuthorizedAdminSeedRequest(r *http.Request) bool {
	if adminKey := os.Getenv("ADMIN_KEY"); adminKey != "" {
		providedKey := r.Header.Get("X-Admin-Key")
		if len(providedKey) == len(adminKey) && subtle.ConstantTimeCompare([]byte(providedKey), []byte(adminKey)) == 1 {
			return true
		}
	}
	if adminToken := os.Getenv("ADMIN_TOKEN"); adminToken != "" {
		providedToken := r.Header.Get("X-Admin-Token")
		if len(providedToken) == len(adminToken) && subtle.ConstantTimeCompare([]byte(providedToken), []byte(adminToken)) == 1 {
			return true
		}
	}
	return false
}
