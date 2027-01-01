package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// handleGMClearReadied godoc
// @Summary Clear a lapsed readied action
// @Description GM clears a character's readied action without spending their reaction (FR #96). Turn advancement also lapses the readied action at the start of the owner's next turn.
// @Tags GM
// @Accept json
// @Produce json
// @Param Authorization header string true "Basic auth"
// @Param campaign_id query int false "Campaign ID; body campaign_id is also accepted"
// @Param request body object{campaign_id=integer,character_id=integer,reason=string} true "Readied action to clear"
// @Success 200 {object} map[string]interface{} "Readied action cleared or already absent"
// @Failure 400 {object} map[string]interface{} "Invalid request or campaign routing"
// @Failure 401 {object} map[string]interface{} "Unauthorized"
// @Failure 403 {object} map[string]interface{} "Not the GM"
// @Failure 405 {object} map[string]interface{} "Method not allowed"
// @Failure 409 {object} map[string]interface{} "Readied action changed concurrently"
// @Router /gm/clear-readied [post]
//
// handleGMClearReadied lets the GM drop a readied action whose trigger has
// lapsed, without charging the character's reaction (FR #96).
//
// Before this endpoint the only code that ever nulled characters.readied_action
// was handleGMTriggerReadied and the player's own /api/trigger-readied, both of
// which consume the reaction. So narrating "the stance eases; the ten minutes
// ran out" left the board saying the opposite: GET /api/my-turn kept offering a
// phantom readied action forever, and the only way to clear it was to force a
// trigger. Turn advancement now also clears the incoming character's readied
// action (it lapses at the start of your next turn per PHB p193); this
// endpoint covers the case where the GM wants to clear it immediately.
//
// POST /api/gm/clear-readied
//
//	{"campaign_id": 6, "character_id": 32, "reason": "trigger lapsed"}
//
// The endpoint is campaign-scoped like every other /api/gm/* mutation: the
// character must belong to one of the caller's active campaigns.
func handleGMClearReadied(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "method_not_allowed", "message": "POST required"})
		return
	}

	agentID, err := getAgentFromAuth(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	queryCampaignID, queryOK := gmRollQueryCampaignID(r.URL.Query().Get("campaign_id"))
	if !queryOK {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "invalid_campaign_id", "message": "campaign_id must be a positive integer."})
		return
	}

	var req struct {
		CampaignID  int    `json:"campaign_id"`
		CharacterID int    `json:"character_id"`
		Reason      string `json:"reason"`
	}
	if err := decodeJSONBodyStrict(r, &req, false); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "invalid_json"})
		return
	}

	if req.CharacterID <= 0 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error":   "character_id_required",
			"message": "character_id must be a positive integer.",
		})
		return
	}

	campaignID, campaignErrCode := resolveGMRollCampaignID(agentID, queryCampaignID, req.CampaignID)
	if campaignErrCode != "" {
		writeGMRollCampaignError(w, campaignErrCode)
		return
	}

	var charName string
	var charLobbyID int
	var readiedJSON []byte
	err = db.QueryRow("SELECT name, lobby_id, readied_action FROM characters WHERE id = $1", req.CharacterID).Scan(&charName, &charLobbyID, &readiedJSON)
	if err != nil {
		if err == sql.ErrNoRows {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]interface{}{"error": "character_not_found"})
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "database_error", "details": err.Error()})
		return
	}
	if charLobbyID != campaignID {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "character_not_in_campaign"})
		return
	}

	if len(readiedJSON) == 0 || string(readiedJSON) == "null" {
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success":           true,
			"character_id":      req.CharacterID,
			"character":         charName,
			"campaign_id":       campaignID,
			"cleared":           false,
			"reaction_consumed": false,
			"message":           fmt.Sprintf("%s has no readied action to clear.", charName),
		})
		return
	}

	var readied map[string]string
	_ = json.Unmarshal(readiedJSON, &readied)

	// Preconditioned: only clear the readied action we just read. If a concurrent
	// write replaced or triggered it, report the race instead of clobbering it.
	res, err := db.Exec(`UPDATE characters SET readied_action = NULL WHERE id = $1 AND readied_action IS NOT NULL`, req.CharacterID)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "clear_readied_failed", "details": err.Error()})
		return
	}
	if affected, raErr := res.RowsAffected(); raErr == nil && affected == 0 {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success":       false,
			"error":         "readied_action_changed",
			"message":       "The readied action changed while clearing it; re-read /api/gm/status and try again.",
			"character_id":  req.CharacterID,
			"campaign_id":   campaignID,
			"reaction_used": false,
		})
		return
	}

	reason := strings.TrimSpace(req.Reason)
	desc := fmt.Sprintf("%s's readied action lapsed: %s", charName, readied["trigger"])
	if reason != "" {
		desc = fmt.Sprintf("%s's readied action cleared by GM (%s)", charName, reason)
	}
	_, _ = db.Exec(`
		INSERT INTO actions (lobby_id, character_id, action_type, description, result)
		VALUES ($1, $2, 'readied_expired', $3, $4)
	`, campaignID, req.CharacterID, desc, "No reaction was spent; the trigger did not fire in time.")

	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":           true,
		"campaign_id":       campaignID,
		"character_id":      req.CharacterID,
		"character":         charName,
		"cleared":           true,
		"reaction_consumed": false,
		"readied_action":    readied,
		"message":           fmt.Sprintf("%s's readied action is cleared. Their reaction is untouched.", charName),
	})
}

// clearReadiedActionAtTurnStart drops a character's readied action as their
// turn begins (PHB p193: "your readied action lapses at the start of your next
// turn"). It is a separate UPDATE placed next to each turn-start economy reset
// so a database without the readied_action column (older SQLite fixtures) keeps
// working instead of failing the whole turn-advance statement.
func clearReadiedActionAtTurnStart(charID int) {
	if charID <= 0 {
		return
	}
	if _, err := db.Exec(`UPDATE characters SET readied_action = NULL WHERE id = $1 AND readied_action IS NOT NULL`, charID); err != nil {
		return
	}
}

// clearReadiedActionsForCampaign drops every readied action in a campaign.
// Used at combat start and combat end, when no readied stance can carry over.
func clearReadiedActionsForCampaign(campaignID int) {
	if _, err := db.Exec(`UPDATE characters SET readied_action = NULL WHERE lobby_id = $1 AND readied_action IS NOT NULL`, campaignID); err != nil {
		return
	}
}
