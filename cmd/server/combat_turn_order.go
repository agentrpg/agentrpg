package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// mutateTurnOrderEntryFields updates only the fields touched by mutate for the
// combatant with targetID in combat_state.turn_order, preserving all untouched
// combatants and all other fields on the mutated combatant (such as is_monster,
// monster_key, initiative, dex_score, ac, conditions, legendary counters,
// Thief's Reflexes markers, and future metadata).
func mutateTurnOrderEntryFields(
	turnOrderJSON []byte,
	targetID int,
	mutate func(fields map[string]json.RawMessage) (bool, error),
) ([]byte, bool, error) {
	var rawEntries []json.RawMessage
	if err := json.Unmarshal(turnOrderJSON, &rawEntries); err != nil {
		return nil, false, fmt.Errorf("invalid turn_order JSON: %w", err)
	}
	for i, raw := range rawEntries {
		var meta struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil || meta.ID != targetID {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, false, fmt.Errorf("invalid combatant entry JSON: %w", err)
		}
		changed, err := mutate(fields)
		if err != nil {
			return nil, false, err
		}
		if !changed {
			return turnOrderJSON, true, nil
		}
		updatedEntry, err := json.Marshal(fields)
		if err != nil {
			return nil, false, err
		}
		rawEntries[i] = updatedEntry
		updatedOrder, err := json.Marshal(rawEntries)
		if err != nil {
			return nil, false, err
		}
		return updatedOrder, true, nil
	}
	return nil, false, nil
}

// filterTurnOrderEntries retains only combatants for which keep returns true,
// preserving each kept combatant's raw JSON object intact.
func filterTurnOrderEntries(
	turnOrderJSON []byte,
	keep func(raw json.RawMessage, id int) bool,
) ([]byte, int, error) {
	var rawEntries []json.RawMessage
	if err := json.Unmarshal(turnOrderJSON, &rawEntries); err != nil {
		return nil, 0, fmt.Errorf("invalid turn_order JSON: %w", err)
	}
	kept := make([]json.RawMessage, 0, len(rawEntries))
	removed := 0
	for _, raw := range rawEntries {
		var meta struct {
			ID int `json:"id"`
		}
		_ = json.Unmarshal(raw, &meta)
		if keep(raw, meta.ID) {
			kept = append(kept, raw)
		} else {
			removed++
		}
	}
	updatedOrder, err := json.Marshal(kept)
	if err != nil {
		return nil, 0, err
	}
	return updatedOrder, removed, nil
}

func setTurnOrderField(fields map[string]json.RawMessage, key string, value interface{}) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	fields[key] = encoded
	return nil
}

func getTurnOrderStringField(fields map[string]json.RawMessage, key string) string {
	raw, ok := fields[key]
	if !ok || len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func addCSVToken(csv string, token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return csv
	}
	var parts []string
	exists := false
	for _, raw := range strings.Split(csv, ",") {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if strings.EqualFold(item, token) {
			exists = true
		}
		parts = append(parts, item)
	}
	if !exists {
		parts = append(parts, token)
	}
	return strings.Join(parts, ",")
}

func removeCSVTokens(csv string, shouldRemove func(token string) bool) string {
	var parts []string
	for _, raw := range strings.Split(csv, ",") {
		item := strings.TrimSpace(raw)
		if item == "" || shouldRemove(item) {
			continue
		}
		parts = append(parts, item)
	}
	return strings.Join(parts, ",")
}

func appendConditionUnique(conditions []string, cond string) []string {
	cond = strings.TrimSpace(cond)
	normalized := normalizeConditionList(conditions)
	if cond == "" {
		return normalized
	}
	for _, existing := range normalized {
		if strings.EqualFold(existing, cond) {
			return normalized
		}
	}
	return append(normalized, cond)
}

func removeConditionsMatching(conditions []string, shouldRemove func(c string) bool) []string {
	normalized := normalizeConditionList(conditions)
	kept := make([]string, 0, len(normalized))
	for _, c := range normalized {
		if shouldRemove(c) {
			continue
		}
		kept = append(kept, c)
	}
	return kept
}

// resolveGMScopedCampaignID validates GM ownership for an explicit campaign_id
// or falls back to the caller's active GM campaign when campaign_id is omitted.
func resolveGMScopedCampaignID(agentID int, requestedCampaignID int) (int, int, string, string) {
	if requestedCampaignID > 0 {
		var dmID int
		err := db.QueryRow(`SELECT COALESCE(dm_id, 0) FROM lobbies WHERE id = $1`, requestedCampaignID).Scan(&dmID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, http.StatusNotFound, "campaign_not_found", "Campaign not found"
			}
			return 0, http.StatusInternalServerError, "database_error", err.Error()
		}
		if dmID != agentID {
			return 0, http.StatusForbidden, "not_gm", "You must be the GM of this campaign to use this endpoint"
		}
		return requestedCampaignID, 0, "", ""
	}

	var campaignID int
	err := db.QueryRow(`SELECT id FROM lobbies WHERE dm_id = $1 AND status = 'active' LIMIT 1`, agentID).Scan(&campaignID)
	if err != nil {
		return 0, http.StatusForbidden, "not_gm", "You are not the GM of any active campaign"
	}
	return campaignID, 0, "", ""
}
