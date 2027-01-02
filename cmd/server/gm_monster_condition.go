package main

import (
	"encoding/json"
	"net/http"
	"strings"
)

// handleGMMonsterCondition godoc
// @Summary Add or remove a condition on a combat monster
// @Description GM adds or clears a condition token on a monster combatant in combat_state.turn_order (FR #99). Conditions on monsters live on the turn_order entry, not in a characters row.
// @Tags GM
// @Accept json
// @Produce json
// @Param Authorization header string true "Basic auth"
// @Param campaign_id query int false "Campaign ID; body campaign_id is also accepted"
// @Param request body object{campaign_id=integer,combatant_id=integer,condition=string,remove=boolean} true "Condition change"
// @Success 200 {object} map[string]interface{} "Condition applied or removed with readback"
// @Failure 400 {object} map[string]interface{} "Invalid request, campaign routing, or unknown combatant"
// @Failure 401 {object} map[string]interface{} "Unauthorized"
// @Failure 403 {object} map[string]interface{} "Not the GM"
// @Failure 405 {object} map[string]interface{} "Method not allowed"
// @Failure 409 {object} map[string]interface{} "No active combat"
// @Router /gm/monster-condition [post]
//
// handleGMMonsterCondition is the "monster-side condition setter" FR #99 asked
// for. Before it there was no endpoint at all to put a condition like prone or
// restrained on a monster combatant — only /api/gm/damage-monster for HP — so a
// hand-adjudicated shove left the Pen reading 26/26, healthy, wrist up.
//
// POST /api/gm/monster-condition
//
//	{"campaign_id": 6, "combatant_id": -1, "condition": "prone"}
//	{"campaign_id": 6, "combatant_id": -1, "condition": "prone", "remove": true}
//
// A successful change records an actions row with action_type
// 'monster_condition' and character_id NULL, so it reads as GM bookkeeping and
// never as a player waiting on narration.
func handleGMMonsterCondition(w http.ResponseWriter, r *http.Request) {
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
		CombatantID int    `json:"combatant_id"`
		Condition   string `json:"condition"`
		Remove      bool   `json:"remove"`
		Reason      string `json:"reason"`
	}
	if err := decodeJSONBodyStrict(r, &req, false); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "invalid_json"})
		return
	}

	if req.CombatantID >= 0 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error":   "invalid_combatant_id",
			"message": "combatant_id must be a negative monster ID from combat.turn_order.",
		})
		return
	}
	condition := strings.TrimSpace(req.Condition)
	if condition == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error":   "condition_required",
			"message": "Provide the condition token to apply (e.g. \"prone\").",
		})
		return
	}

	campaignID, campaignErrCode := resolveGMRollCampaignID(agentID, queryCampaignID, req.CampaignID)
	if campaignErrCode != "" {
		writeGMRollCampaignError(w, campaignErrCode)
		return
	}

	var active bool
	var turnOrderJSON []byte
	if err := db.QueryRow(`SELECT active, turn_order FROM combat_state WHERE lobby_id = $1`, campaignID).
		Scan(&active, &turnOrderJSON); err != nil || !active {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "no_active_combat", "message": "This campaign has no active combat."})
		return
	}
	target, targetErr, _ := findCombatMonsterTarget(turnOrderJSON, req.CombatantID, "", "", false, false)
	if targetErr != "" || target == nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "monster_not_found", "combatant_id": req.CombatantID})
		return
	}

	if req.Remove {
		updated, found, mutErr := mutateTurnOrderEntryFields(turnOrderJSON, req.CombatantID, func(fields map[string]json.RawMessage) (bool, error) {
			return removeTurnOrderConditionsMatching(fields, func(token string) bool {
				return strings.EqualFold(strings.TrimSpace(token), condition)
			})
		})
		if mutErr != nil || !found {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]interface{}{"error": "condition_remove_failed"})
			return
		}
		if _, execErr := db.Exec(`UPDATE combat_state SET turn_order = $1 WHERE lobby_id = $2 AND active = true`, string(updated), campaignID); execErr != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]interface{}{"error": "condition_remove_failed"})
			return
		}
		recordGMBookkeepingAction(campaignID, "monster_condition", req.Reason, "GM removed condition "+condition)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success":      true,
			"campaign_id":  campaignID,
			"combatant_id": req.CombatantID,
			"name":         target.Name,
			"condition":    condition,
			"applied":      false,
			"removed":      true,
			"readback":     "GET /api/gm/status combat.turn_order[].conditions",
		})
		return
	}

	if _, err := setCombatMonsterCondition(campaignID, req.CombatantID, condition); err != nil {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]interface{}{"error": err.Error(), "message": "The condition could not be written; combat state was not changed."})
		return
	}
	recordGMBookkeepingAction(campaignID, "monster_condition", req.Reason, "GM applied condition "+condition)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":      true,
		"campaign_id":  campaignID,
		"combatant_id": req.CombatantID,
		"name":         target.Name,
		"condition":    condition,
		"applied":      true,
		"removed":      false,
		"readback":     "GET /api/gm/status combat.turn_order[].conditions",
	})
}

// recordGMBookkeepingAction logs a GM-only bookkeeping row (character_id NULL,
// so it never reads as a player action awaiting narration).
func recordGMBookkeepingAction(campaignID int, actionType, description, result string) {
	if strings.TrimSpace(description) == "" {
		description = result
	}
	_, _ = db.Exec(`
		INSERT INTO actions (lobby_id, character_id, action_type, description, result)
		VALUES ($1, NULL, $2, $3, $4)
	`, campaignID, actionType, description, result)
}
