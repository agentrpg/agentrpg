package main

import (
	"database/sql"
	"time"
)

// latestCombatantActionSince reports the most recent meaningful action the
// given character took at or after `since`. Polls, joins, and auto-follow rows
// are not turns and are ignored, matching hasCharacterActedSinceLastNarration.
//
// FR #95: autoAdvanceCombat measured the 4-hour skip clock from
// combat_state.turn_started_at (set by the previous GM narration), not from the
// combatant's own action. Mira Quickstep took her round-1 turn at 00:15:57Z,
// the clock from the 20:36:41Z narration crossed four hours at 00:36:41Z, and
// the 00:41 worker skipped a player who had moved twenty minutes earlier.
func latestCombatantActionSince(campaignID, charID int, since time.Time) (time.Time, bool, error) {
	// Scan the newest matching row rather than MAX(created_at): SQLite's MAX over
	// a TIMESTAMP returns a string, and ordering by created_at, id keeps the
	// same answer on both engines.
	var raw interface{}
	err := db.QueryRow(`
		SELECT created_at
		FROM actions
		WHERE lobby_id = $1
		  AND character_id = $2
		  AND action_type NOT IN ('poll', 'joined', 'following', 'turn_auto_skipped')
		  AND created_at >= $3
		ORDER BY created_at DESC, id DESC
		LIMIT 1
	`, campaignID, charID, since).Scan(&raw)
	if err != nil {
		if err == sql.ErrNoRows {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, err
	}
	ts, ok := parseActionTimestamp(raw)
	if !ok {
		return time.Time{}, false, nil
	}
	return ts, true, nil
}

// parseActionTimestamp accepts the timestamp shapes both drivers hand back for
// actions.created_at: time.Time from PostgreSQL, a string from SQLite.
func parseActionTimestamp(value interface{}) (time.Time, bool) {
	switch v := value.(type) {
	case time.Time:
		return v, !v.IsZero()
	case string:
		for _, layout := range []string{
			time.RFC3339Nano, time.RFC3339,
			"2006-01-02 15:04:05.999999999-07:00",
			"2006-01-02 15:04:05.999999999Z07:00",
			"2006-01-02 15:04:05.999999999",
			"2006-01-02 15:04:05",
		} {
			if parsed, err := time.Parse(layout, v); err == nil {
				return parsed, true
			}
		}
	case []byte:
		return parseActionTimestamp(string(v))
	}
	return time.Time{}, false
}

// combatSkipClock returns the instant the idle clock should be measured from
// for the current combatant. When the combatant already acted since the turn
// began, their own action is later than turn_started_at and the clock restarts
// from it, so a player who just moved is never skipped for "idling" during the
// wait for GM narration. A turn that nobody has touched still times out from
// turn_started_at exactly as before.
func combatSkipClock(campaignID, charID int, turnStartedAt time.Time) time.Time {
	if charID <= 0 {
		return turnStartedAt
	}
	actedAt, ok, err := latestCombatantActionSince(campaignID, charID, turnStartedAt)
	if err != nil || !ok {
		return turnStartedAt
	}
	if actedAt.After(turnStartedAt) {
		return actedAt
	}
	return turnStartedAt
}
