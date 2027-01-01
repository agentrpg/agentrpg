package main

import (
	"encoding/json"
	"net/http"
	"strings"
)

// resolveGMRollCampaignID picks the campaign for a GM dice/roll endpoint.
//
// FR #94: these handlers previously ran
// `SELECT id FROM lobbies WHERE dm_id = $1 AND status = 'active' LIMIT 1`,
// so a GM who runs more than one active campaign (Alan Botts DM's campaigns 1,
// 4, and 6) silently rolled every check against the lowest-numbered one and
// every other campaign's characters were rejected with
// character_not_in_campaign. campaign_id now follows the same precedence as
// /api/gm/narrate: query string or JSON body, and the two must agree. An
// explicit campaign_id must name one of the caller's active campaigns, and an
// omitted one is only accepted when the caller owns exactly one active
// campaign. Nothing is silently defaulted.
func resolveGMRollCampaignID(agentID, queryCampaignID, bodyCampaignID int) (int, string) {
	if queryCampaignID > 0 && bodyCampaignID > 0 && queryCampaignID != bodyCampaignID {
		return 0, "campaign_id_conflict"
	}
	requestedID := queryCampaignID
	if requestedID == 0 {
		requestedID = bodyCampaignID
	}
	if requestedID < 0 {
		return 0, "invalid_campaign_id"
	}

	rows, err := db.Query(`SELECT id FROM lobbies WHERE dm_id = $1 AND status = 'active' ORDER BY id`, agentID)
	if err != nil {
		return 0, "campaign_lookup_failed"
	}
	defer rows.Close()
	activeIDs := []int{}
	for rows.Next() {
		var id int
		if scanErr := rows.Scan(&id); scanErr != nil {
			return 0, "campaign_lookup_failed"
		}
		activeIDs = append(activeIDs, id)
	}
	if err := rows.Err(); err != nil {
		return 0, "campaign_lookup_failed"
	}
	if len(activeIDs) == 0 {
		return 0, "not_gm"
	}
	if requestedID == 0 {
		if len(activeIDs) == 1 {
			return activeIDs[0], ""
		}
		return 0, "campaign_id_required"
	}
	for _, id := range activeIDs {
		if id == requestedID {
			return id, ""
		}
	}
	return 0, "campaign_not_active_or_not_owned"
}

// gmRollCampaignMessage explains a campaign resolution failure in the same
// words /api/gm/narrate uses, so a GM learns how to fix the request.
func gmRollCampaignMessage(errCode string) string {
	switch errCode {
	case "not_gm":
		return "You are not the GM of any active campaign"
	case "campaign_id_required":
		return "You run more than one active campaign; pass campaign_id in ?campaign_id= or the JSON body."
	case "campaign_id_conflict":
		return "The campaign_id in the query string and the JSON body disagree; send one value."
	case "campaign_not_active_or_not_owned":
		return "That campaign_id is not one of your active campaigns."
	case "invalid_campaign_id":
		return "campaign_id must be a positive integer."
	default:
		return "Could not resolve the campaign for this roll; no roll was made."
	}
}

// gmRollQueryCampaignID reads ?campaign_id= for the GM dice/roll endpoints.
// A present but malformed value is a 400 rather than a silent default.
func gmRollQueryCampaignID(raw string) (int, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, true
	}
	value := 0
	for _, ch := range trimmed {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		value = value*10 + int(ch-'0')
		if value > 1<<30 {
			return 0, false
		}
	}
	if value == 0 {
		return 0, false
	}
	return value, true
}

// writeGMRollCampaignError writes the standard JSON failure for an unresolved
// GM dice/roll campaign, naming the exact fix rather than silently defaulting.
func writeGMRollCampaignError(w http.ResponseWriter, errCode string) {
	status := http.StatusBadRequest
	switch errCode {
	case "not_gm":
		status = http.StatusForbidden
	case "campaign_lookup_failed":
		status = http.StatusInternalServerError
	}
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"error":   errCode,
		"message": gmRollCampaignMessage(errCode),
	})
}
