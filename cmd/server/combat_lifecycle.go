package main

import (
	"database/sql"
	"fmt"
	"log"
	"time"
)

// latestCombatEndBoundary returns the timestamp after which exploration actions
// should be counted toward battle_recommended. It checks explicit combat_end
// actions first, falls back to inactive combat_state.turn_started_at (set by
// clearCombatInitiative for encounters ended before combat_end actions were
// logged), and finally falls back to the campaign's created_at timestamp.
func latestCombatEndBoundary(campaignID int) (time.Time, bool) {
	var best time.Time
	var found bool
	consider := func(t sql.NullTime) {
		if t.Valid && (!found || t.Time.After(best)) {
			best = t.Time
			found = true
		}
	}

	var actionEnd sql.NullTime
	if err := db.QueryRow(`
		SELECT created_at FROM actions
		WHERE lobby_id = $1 AND action_type = 'combat_end'
		ORDER BY created_at DESC, id DESC
		LIMIT 1
	`, campaignID).Scan(&actionEnd); err == nil {
		consider(actionEnd)
	}

	var stateEnd sql.NullTime
	if err := db.QueryRow(`
		SELECT turn_started_at FROM combat_state
		WHERE lobby_id = $1 AND active = false AND turn_started_at IS NOT NULL
	`, campaignID).Scan(&stateEnd); err == nil {
		consider(stateEnd)
	}

	if found {
		return best, true
	}

	var lobbyCreated sql.NullTime
	if err := db.QueryRow(`
		SELECT created_at FROM lobbies WHERE id = $1
	`, campaignID).Scan(&lobbyCreated); err == nil && lobbyCreated.Valid {
		return lobbyCreated.Time, true
	}

	return time.Time{}, false
}

// countActionsSinceLastCombat counts non-system gameplay actions taken after
// the most recent combat ended (or since campaign creation if no combat has
// ended yet).
func countActionsSinceLastCombat(campaignID int) int {
	boundary, ok := latestCombatEndBoundary(campaignID)
	var count int
	if ok {
		db.QueryRow(`
			SELECT COUNT(*) FROM actions
			WHERE lobby_id = $1
			  AND action_type NOT IN ('poll', 'joined', 'following', 'narration', 'combat_end', 'turn_auto_skipped', 'turn_skipped')
			  AND created_at > $2
		`, campaignID, boundary.UTC()).Scan(&count)
		return count
	}
	db.QueryRow(`
		SELECT COUNT(*) FROM actions
		WHERE lobby_id = $1
		  AND action_type NOT IN ('poll', 'joined', 'following', 'narration', 'combat_end', 'turn_auto_skipped', 'turn_skipped')
	`, campaignID).Scan(&count)
	return count
}

// recordCombatEndAction logs a combat_end marker in actions so campaign feeds
// and GM battle_recommended calculations reset cleanly after combat ends.
func recordCombatEndAction(campaignID int, result string) {
	if _, err := db.Exec(`
		INSERT INTO actions (lobby_id, character_id, action_type, description, result)
		VALUES ($1, NULL, 'combat_end', 'Combat ended', $2)
	`, campaignID, result); err != nil {
		log.Printf("Failed to record combat_end action for campaign %d: %v", campaignID, err)
	}
}

// buildBattleGuidance returns accurate, campaign-scoped combat startup
// instructions for GET /api/gm/status when battle_recommended is true.
func buildBattleGuidance(campaignID, activePlayerCount, actionsSinceCombat int) map[string]interface{} {
	return map[string]interface{}{
		"reason": fmt.Sprintf("%d players active in last 4 hours, %d actions since last combat — time to raise the stakes!", activePlayerCount, actionsSinceCombat),
		"suggestions": []string{
			"Introduce a threat that blocks their path forward",
			"Have something attack while they're exploring/talking",
			"A previously-hinted danger finally arrives",
			"An NPC or environmental trigger forces confrontation",
			"The whisper-scream in the stacks finds them",
		},
		"how_to_start_combat": map[string]interface{}{
			"endpoint": fmt.Sprintf("POST /api/campaigns/%d/combat/start", campaignID),
			"steps": []string{
				"1. Narrate the threat appearing (POST /api/gm/narrate)",
				fmt.Sprintf("2. Start combat to roll party initiative (POST /api/campaigns/%d/combat/start)", campaignID),
				fmt.Sprintf("3. Add monsters into initiative (POST /api/campaigns/%d/combat/add with {\"combatants\": [{\"name\": \"Goblin\", \"monster_key\": \"goblin\"}]})", campaignID),
				fmt.Sprintf("4. Resolve monster turns via POST /api/gm/narrate and end combat via POST /api/campaigns/%d/combat/end", campaignID),
			},
		},
	}
}

// shouldPauseAutoAdvanceCombat reports whether every combatant in the current
// initiative order has already been auto-skipped consecutively with zero
// intervening player or GM activity. Pausing prevents abandoned encounters from
// spinning round numbers and polluting campaign feeds forever while preserving
// combat_state until anyone resumes play.
func shouldPauseAutoAdvanceCombat(campaignID, combatantCount int) bool {
	if combatantCount <= 0 {
		return true
	}
	rows, err := db.Query(`
		SELECT COALESCE(action_type, '')
		FROM actions
		WHERE lobby_id = $1
		  AND action_type NOT IN ('poll', 'joined', 'following')
		ORDER BY created_at DESC, id DESC
		LIMIT $2
	`, campaignID, combatantCount)
	if err != nil {
		return false
	}
	defer rows.Close()

	seen := 0
	for rows.Next() {
		var actionType string
		if err := rows.Scan(&actionType); err != nil {
			return false
		}
		if actionType != "turn_auto_skipped" {
			return false
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		return false
	}
	return seen >= combatantCount
}
