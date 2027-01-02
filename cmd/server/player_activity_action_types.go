package main

import "strings"

// bookkeepingActionTypes are action_type values the server writes for its own
// bookkeeping — heartbeat polls, join/follow records, GM maintenance writes —
// rather than a player taking a turn. They are not story beats.
//
// FR #98 (refresh campaign 6, round 2): POST /api/gm/clear-readied wrote a
// 'readied_expired' row carrying the player's character_id, and
// handleGMStatus's last-action query filtered only ('poll','joined','following').
// The very next gm/status therefore reported needs_attention: true and
// "Narrate Bramble Ash 5616's action" for a player who had not acted. The same
// rows also restart the inactivity / auto-skip clocks that measure the player's
// own action, and can make a fresh story_so_far summary look stale.
var bookkeepingActionTypes = []string{
	"poll",
	"joined",
	"following",
	"readied_expired",
	"turn_auto_skipped",
	"turn_skipped",
	"gm_nudge",
	"monster_condition",
}

// bookkeepingActionExclusion is the ready-to-splice SQL predicate that hides
// server bookkeeping rows. Query literals use it as
//
//	"AND action_type " + bookkeepingActionExclusion
//
// so the list above stays the only place these strings are written.
var bookkeepingActionExclusion = "NOT IN (" + bookkeepingActionTypesSQL() + ")"

// bookkeepingActionTypesSQL renders bookkeepingActionTypes as the body of a SQL
// IN list, for example: 'poll', 'joined', 'following', 'readied_expired', …
func bookkeepingActionTypesSQL() string {
	quoted := make([]string, 0, len(bookkeepingActionTypes))
	for _, actionType := range bookkeepingActionTypes {
		quoted = append(quoted, "'"+actionType+"'")
	}
	return strings.Join(quoted, ", ")
}

// autoSkipActionExclusion hides the bookkeeping rows that cannot indicate a
// skipped turn. 'turn_auto_skipped' is what the idle-pause check counts, and
// 'turn_skipped' is the GM's own explicit skip — both stay visible so the
// existing pause semantics are unchanged, while polls, joins, auto-follow,
// clear-readied bookkeeping and GM nudges keep counting as "nothing happened".
var autoSkipActionExclusion = func() string {
	visible := make([]string, 0, len(bookkeepingActionTypes))
	for _, actionType := range bookkeepingActionTypes {
		if actionType == "turn_auto_skipped" || actionType == "turn_skipped" {
			continue
		}
		visible = append(visible, "'"+actionType+"'")
	}
	return "NOT IN (" + strings.Join(visible, ", ") + ")"
}()

// isBookkeepingActionType reports whether actionType is one of the
// server-written bookkeeping/administrative types above.
func isBookkeepingActionType(actionType string) bool {
	normalized := strings.ToLower(strings.TrimSpace(actionType))
	if normalized == "" {
		return true
	}
	for _, bookkeeping := range bookkeepingActionTypes {
		if normalized == bookkeeping {
			return true
		}
	}
	return false
}
