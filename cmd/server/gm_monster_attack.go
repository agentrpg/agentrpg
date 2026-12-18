package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/agentrpg/agentrpg/game"
)

// parseDiceExpression splits a dice expression such as "1d6+2", "2d8 - 1", or
// "1d10" into its base dice string ("1d6") and flat modifier (+2).
func parseDiceExpression(expr string) (string, int) {
	cleaned := strings.ToLower(strings.TrimSpace(expr))
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	if cleaned == "" {
		return "1d6", 0
	}

	bonus := 0
	dicePart := cleaned
	if idx := strings.IndexAny(cleaned, "+-"); idx > 0 {
		dicePart = cleaned[:idx]
		if parsedBonus, err := strconv.Atoi(cleaned[idx:]); err == nil {
			bonus = parsedBonus
		}
	}

	parts := strings.Split(dicePart, "d")
	if len(parts) != 2 {
		return "1d6", bonus
	}
	count, err1 := strconv.Atoi(parts[0])
	sides, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || count < 1 || sides < 1 {
		return "1d6", bonus
	}
	return fmt.Sprintf("%dd%d", count, sides), bonus
}

// stripTurnExpiringConditions removes start-of-next-turn conditions ("dodging",
// "reckless") while preserving all other active conditions in normalized form.
func stripTurnExpiringConditions(conds []string) ([]string, bool) {
	normalized := normalizeConditionList(conds)
	out := make([]string, 0, len(normalized))
	changed := false
	for _, c := range normalized {
		lower := strings.ToLower(strings.TrimSpace(c))
		if lower == "dodging" || lower == "reckless" {
			changed = true
			continue
		}
		out = append(out, c)
	}
	return out, changed
}

// clearTurnStartConditions removes expired turn-duration conditions ("dodging",
// "reckless") when a character's next turn starts. Safe on minimal test schemas.
func clearTurnStartConditions(charID int) {
	if charID <= 0 {
		return
	}
	var raw []byte
	if err := db.QueryRow("SELECT COALESCE(conditions, '[]') FROM characters WHERE id = $1", charID).Scan(&raw); err != nil {
		return
	}
	updated, changed := stripTurnExpiringConditions(parseConditionsJSON(raw))
	if !changed {
		return
	}
	encoded, err := json.Marshal(updated)
	if err != nil {
		return
	}
	_, _ = db.Exec("UPDATE characters SET conditions = $1 WHERE id = $2", string(encoded), charID)
}

// clearStaleDodgingOnAction clears leftover "dodging" (and "reckless" outside
// combat) when a character takes a new non-dodge action on a subsequent turn or
// exploration beat, without disturbing same-turn Dodge + Movement/Action Surge
// or Monk Patient Defense + Attack.
func clearStaleDodgingOnAction(lobbyID, charID int, action string, inCombat bool) {
	lower := strings.ToLower(strings.TrimSpace(action))
	switch lower {
	case "dodge", "patient_defense", "move", "stand", "speak", "chat", "poll":
		return
	}
	if !inCombat {
		clearTurnStartConditions(charID)
		return
	}
	if !hasCondition(charID, "dodging") {
		return
	}
	var turnStartedAt sql.NullTime
	if err := db.QueryRow(`SELECT turn_started_at FROM combat_state WHERE lobby_id = $1 AND active = true`, lobbyID).Scan(&turnStartedAt); err != nil || !turnStartedAt.Valid {
		return
	}
	var dodgeCount int
	if err := db.QueryRow(`
		SELECT COUNT(*)
		FROM actions
		WHERE lobby_id = $1
		  AND character_id = $2
		  AND LOWER(action_type) IN ('dodge', 'patient_defense')
		  AND created_at >= $3
	`, lobbyID, charID, turnStartedAt.Time).Scan(&dodgeCount); err != nil {
		return
	}
	if dodgeCount == 0 {
		removeCondition(charID, "dodging")
	}
}

func gmNarrateRequestHash(campaignID int, req gmNarrateRequest) string {
	type canonicalMonsterAction struct {
		Monster           string `json:"monster"`
		CombatantID       int    `json:"combatant_id"`
		Action            string `json:"action"`
		Target            string `json:"target"`
		TargetCharacterID int    `json:"target_character_id"`
		Description       string `json:"description"`
		AttackType        string `json:"attack_type"`
		ApplyDamage       *bool  `json:"apply_damage"`
	}
	payload := struct {
		CampaignID    int                     `json:"campaign_id"`
		Narration     string                  `json:"narration"`
		AdvanceTurn   bool                    `json:"advance_turn"`
		MonsterAction *canonicalMonsterAction `json:"monster_action,omitempty"`
	}{
		CampaignID:  campaignID,
		Narration:   strings.TrimSpace(req.Narration),
		AdvanceTurn: req.AdvanceTurn,
	}
	if req.MonsterAction != nil {
		payload.MonsterAction = &canonicalMonsterAction{
			Monster:           strings.TrimSpace(req.MonsterAction.Monster),
			CombatantID:       req.MonsterAction.CombatantID,
			Action:            strings.ToLower(strings.TrimSpace(req.MonsterAction.Action)),
			Target:            strings.TrimSpace(req.MonsterAction.Target),
			TargetCharacterID: req.MonsterAction.TargetCharacterID,
			Description:       strings.TrimSpace(req.MonsterAction.Description),
			AttackType:        strings.ToLower(strings.TrimSpace(req.MonsterAction.AttackType)),
			ApplyDamage:       req.MonsterAction.ApplyDamage,
		}
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type monsterAttackProfile struct {
	MonsterName string
	MonsterKey  string
	ActionName  string
	AttackType  string // "melee" or "ranged"
	AttackBonus int
	DamageDice  string
	DamageBonus int
	DamageExpr  string
	DamageType  string
	FromSRD     bool
}

func monsterSlugCandidates(combatant *combatMonsterTarget, rawMonster string) []string {
	seen := map[string]bool{}
	candidates := make([]string, 0, 6)
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.ReplaceAll(s, "_", "-")
		s = strings.ReplaceAll(s, " ", "-")
		for strings.Contains(s, "--") {
			s = strings.ReplaceAll(s, "--", "-")
		}
		s = strings.Trim(s, "-")
		if s != "" && !seen[s] {
			seen[s] = true
			candidates = append(candidates, s)
		}
	}
	if combatant != nil {
		add(combatant.MonsterKey)
		add(combatant.Name)
	}
	add(rawMonster)

	// Also try stripping trailing instance tags like "goblin-a", "goblin-1", "orc-2".
	baseList := append([]string(nil), candidates...)
	for _, c := range baseList {
		idx := strings.LastIndex(c, "-")
		if idx <= 0 || idx == len(c)-1 {
			continue
		}
		suffix := c[idx+1:]
		allDigits := true
		for _, r := range suffix {
			if !unicode.IsDigit(r) {
				allDigits = false
				break
			}
		}
		if allDigits || (len(suffix) == 1 && suffix[0] >= 'a' && suffix[0] <= 'z') {
			add(c[:idx])
		}
	}
	return candidates
}

func containsWholeWordToken(text, word string) bool {
	if word == "" {
		return false
	}
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, f := range fields {
		if f == word {
			return true
		}
	}
	return false
}

func inferMonsterAttackType(explicit, actionName, description string) string {
	switch strings.ToLower(strings.TrimSpace(explicit)) {
	case "ranged":
		return "ranged"
	case "melee":
		return "melee"
	}
	combined := strings.ToLower(actionName + " " + description)
	rangedHints := []string{
		"shortbow", "longbow", "crossbow", "bow", "sling", "dart", "javelin",
		"rock", "hurl", "throw", "thrown", "spit", "bolt", "arrow", "ray",
		"ranged", "shoot", "shoots", "fires", "looses",
	}
	for _, hint := range rangedHints {
		if containsWholeWordToken(combined, hint) {
			return "ranged"
		}
	}
	return "melee"
}

func resolveMonsterAttackProfile(combatant *combatMonsterTarget, reqMonster, reqAction, reqDesc, reqAttackType string) monsterAttackProfile {
	monsterName := strings.TrimSpace(reqMonster)
	monsterKey := ""
	if combatant != nil {
		if strings.TrimSpace(combatant.Name) != "" {
			monsterName = combatant.Name
		}
		monsterKey = strings.TrimSpace(combatant.MonsterKey)
	}

	profile := monsterAttackProfile{
		MonsterName: monsterName,
		MonsterKey:  monsterKey,
		ActionName:  strings.TrimSpace(reqAction),
		AttackBonus: 4,
		DamageDice:  "1d6",
		DamageBonus: 2,
		DamageExpr:  "1d6+2",
		DamageType:  "bludgeoning",
	}
	if profile.ActionName == "" {
		profile.ActionName = "attack"
	}

	var matchedSlug, matchedName string
	var mStr, mDex int
	var actionsJSON []byte
	found := false
	for _, slug := range monsterSlugCandidates(combatant, reqMonster) {
		err := db.QueryRow(`
			SELECT slug, COALESCE(name, ''), COALESCE(str, 10), COALESCE(dex, 10), COALESCE(actions, '[]')
			FROM monsters WHERE slug = $1
		`, slug).Scan(&matchedSlug, &matchedName, &mStr, &mDex, &actionsJSON)
		if err == nil {
			found = true
			break
		}
	}

	if found {
		profile.FromSRD = true
		profile.MonsterKey = matchedSlug
		if profile.MonsterName == "" {
			profile.MonsterName = matchedName
		}
		strMod := game.Modifier(mStr)
		profile.AttackBonus = strMod + 2
		profile.DamageDice = "1d6"
		profile.DamageBonus = strMod
		profile.DamageExpr = formatDiceExpr("1d6", strMod)
		profile.DamageType = "bludgeoning"

		type srdMonsterAction struct {
			Name        string `json:"name"`
			AttackBonus int    `json:"attack_bonus"`
			DamageDice  string `json:"damage_dice"`
			DamageType  string `json:"damage_type"`
		}
		var actions []srdMonsterAction
		_ = json.Unmarshal(actionsJSON, &actions)

		var chosen *srdMonsterAction
		wantAction := strings.ToLower(strings.TrimSpace(reqAction))
		wantActionSlug := strings.ReplaceAll(strings.ReplaceAll(wantAction, "_", " "), "-", " ")
		if wantAction != "" && wantAction != "attack" {
			for i := range actions {
				nameLower := strings.ToLower(strings.TrimSpace(actions[i].Name))
				if nameLower == wantAction || nameLower == wantActionSlug {
					chosen = &actions[i]
					break
				}
			}
		}
		if chosen == nil {
			for i := range actions {
				nameLower := strings.ToLower(strings.TrimSpace(actions[i].Name))
				if nameLower == "multiattack" {
					continue
				}
				if actions[i].AttackBonus != 0 || strings.TrimSpace(actions[i].DamageDice) != "" {
					chosen = &actions[i]
					break
				}
			}
		}
		if chosen != nil {
			if strings.TrimSpace(chosen.Name) != "" {
				profile.ActionName = chosen.Name
			}
			if chosen.AttackBonus != 0 {
				profile.AttackBonus = chosen.AttackBonus
			}
			if strings.TrimSpace(chosen.DamageDice) != "" {
				dice, bonus := parseDiceExpression(chosen.DamageDice)
				profile.DamageDice = dice
				profile.DamageBonus = bonus
				profile.DamageExpr = formatDiceExpr(dice, bonus)
			}
			if strings.TrimSpace(chosen.DamageType) != "" {
				profile.DamageType = strings.ToLower(strings.TrimSpace(chosen.DamageType))
			}
		}
	}

	profile.AttackType = inferMonsterAttackType(reqAttackType, profile.ActionName, reqDesc)
	return profile
}

func formatDiceExpr(dice string, bonus int) string {
	if bonus > 0 {
		return fmt.Sprintf("%s+%d", dice, bonus)
	}
	if bonus < 0 {
		return fmt.Sprintf("%s%d", dice, bonus)
	}
	return dice
}

type gmAttackTargetPC struct {
	ID                int
	Name              string
	AC                int
	HP                int
	MaxHP             int
	TempHP            int
	Conditions        []string
	IsDead            bool
	IsStable          bool
	DeathSaveFailures int
	ConcentratingOn   string
	WildShapeForm     string
	WildShapeHP       int
	WildShapeMaxHP    int
	HasWildShape      bool
	ExhaustionLevel   int
	Race              string
	Class             string
}

func findCampaignCharacterTarget(campaignID int, targetCharacterID int, targetName string) (*gmAttackTargetPC, string, []map[string]interface{}) {
	trimmedName := strings.TrimSpace(targetName)
	if targetCharacterID <= 0 && trimmedName == "" {
		return nil, "", nil
	}

	rows, err := db.Query(`
		SELECT id, COALESCE(name, ''), COALESCE(ac, 10), COALESCE(hp, 0), COALESCE(max_hp, 1),
		       COALESCE(temp_hp, 0), COALESCE(conditions, '[]'),
		       COALESCE(is_dead, false), COALESCE(is_stable, false),
		       COALESCE(death_save_failures, 0), COALESCE(concentrating_on, ''),
		       wild_shape_form, wild_shape_hp, wild_shape_max_hp,
		       COALESCE(exhaustion_level, 0), COALESCE(race, 'human'), COALESCE(class, '')
		FROM characters
		WHERE lobby_id = $1
		ORDER BY id
	`, campaignID)
	if err != nil {
		return nil, "target_lookup_failed", nil
	}
	defer rows.Close()

	var all []*gmAttackTargetPC
	for rows.Next() {
		var pc gmAttackTargetPC
		var condRaw []byte
		var wsForm sql.NullString
		var wsHP, wsMaxHP sql.NullInt64
		if scanErr := rows.Scan(
			&pc.ID, &pc.Name, &pc.AC, &pc.HP, &pc.MaxHP,
			&pc.TempHP, &condRaw,
			&pc.IsDead, &pc.IsStable,
			&pc.DeathSaveFailures, &pc.ConcentratingOn,
			&wsForm, &wsHP, &wsMaxHP,
			&pc.ExhaustionLevel, &pc.Race, &pc.Class,
		); scanErr != nil {
			return nil, "target_lookup_failed", nil
		}
		pc.Conditions = normalizeConditionList(parseConditionsJSON(condRaw))
		if wsForm.Valid && strings.TrimSpace(wsForm.String) != "" && wsHP.Valid {
			pc.HasWildShape = true
			pc.WildShapeForm = strings.TrimSpace(wsForm.String)
			pc.WildShapeHP = int(wsHP.Int64)
			if wsMaxHP.Valid {
				pc.WildShapeMaxHP = int(wsMaxHP.Int64)
			}
		}
		all = append(all, &pc)
	}
	if err := rows.Err(); err != nil {
		return nil, "target_lookup_failed", nil
	}

	if targetCharacterID > 0 {
		for _, pc := range all {
			if pc.ID == targetCharacterID {
				return pc, "", nil
			}
		}
		return nil, "target_character_not_found", nil
	}

	want := strings.ToLower(trimmedName)
	for _, pc := range all {
		if strings.ToLower(strings.TrimSpace(pc.Name)) == want {
			return pc, "", nil
		}
	}

	var partialMatches []*gmAttackTargetPC
	for _, pc := range all {
		nameLower := strings.ToLower(strings.TrimSpace(pc.Name))
		if nameLower != "" && (strings.Contains(nameLower, want) || strings.Contains(want, nameLower)) {
			partialMatches = append(partialMatches, pc)
		}
	}
	if len(partialMatches) == 1 {
		return partialMatches[0], "", nil
	}
	if len(partialMatches) > 1 {
		candidates := make([]map[string]interface{}, 0, len(partialMatches))
		for _, pc := range partialMatches {
			candidates = append(candidates, map[string]interface{}{
				"character_id": pc.ID,
				"name":         pc.Name,
				"hp":           pc.HP,
				"max_hp":       pc.MaxHP,
				"ac":           pc.AC,
			})
		}
		return nil, "ambiguous_target_character", candidates
	}
	return nil, "", nil
}

func conditionListHasBase(conds []string, base string) bool {
	want := strings.ToLower(strings.TrimSpace(base))
	for _, c := range conds {
		lower := strings.ToLower(strings.TrimSpace(c))
		if lower == want || strings.HasPrefix(lower, want+":") {
			return true
		}
	}
	return false
}

func evaluateMonsterAttackRollConditions(target *gmAttackTargetPC, monsterConditions []string, attackType string) (advReasons []string, disadvReasons []string, autoCritOnHit bool) {
	if target != nil {
		incapacitated := target.HP <= 0 ||
			conditionListHasBase(target.Conditions, "incapacitated") ||
			conditionListHasBase(target.Conditions, "paralyzed") ||
			conditionListHasBase(target.Conditions, "petrified") ||
			conditionListHasBase(target.Conditions, "stunned") ||
			conditionListHasBase(target.Conditions, "unconscious")
		speedZero := target.ExhaustionLevel >= 5 ||
			conditionListHasBase(target.Conditions, "grappled") ||
			conditionListHasBase(target.Conditions, "restrained")

		// PHB p.192: Dodge imposes disadvantage unless incapacitated or speed is 0.
		if conditionListHasBase(target.Conditions, "dodging") && !incapacitated && !speedZero {
			disadvReasons = append(disadvReasons, "target dodging")
		}
		if conditionListHasBase(target.Conditions, "invisible") {
			disadvReasons = append(disadvReasons, "target invisible")
		}
		if conditionListHasBase(target.Conditions, "prone") {
			if attackType == "ranged" {
				disadvReasons = append(disadvReasons, "target prone (ranged)")
			} else {
				advReasons = append(advReasons, "target prone (melee)")
			}
		}
		if conditionListHasBase(target.Conditions, "reckless") {
			advReasons = append(advReasons, "target reckless")
		}
		if conditionListHasBase(target.Conditions, "paralyzed") {
			advReasons = append(advReasons, "target paralyzed")
			if attackType == "melee" {
				autoCritOnHit = true
			}
		}
		if conditionListHasBase(target.Conditions, "unconscious") || (target.HP <= 0 && !target.IsDead) {
			advReasons = append(advReasons, "target unconscious")
			if attackType == "melee" {
				autoCritOnHit = true
			}
		}
		if conditionListHasBase(target.Conditions, "stunned") {
			advReasons = append(advReasons, "target stunned")
		}
		if conditionListHasBase(target.Conditions, "petrified") {
			advReasons = append(advReasons, "target petrified")
		}
		if conditionListHasBase(target.Conditions, "blinded") {
			advReasons = append(advReasons, "target blinded")
		}
		if conditionListHasBase(target.Conditions, "restrained") {
			advReasons = append(advReasons, "target restrained")
		}
	}

	if len(monsterConditions) > 0 {
		if conditionListHasBase(monsterConditions, "blinded") {
			disadvReasons = append(disadvReasons, "attacker blinded")
		}
		if conditionListHasBase(monsterConditions, "poisoned") {
			disadvReasons = append(disadvReasons, "attacker poisoned")
		}
		if conditionListHasBase(monsterConditions, "prone") {
			disadvReasons = append(disadvReasons, "attacker prone")
		}
		if conditionListHasBase(monsterConditions, "restrained") {
			disadvReasons = append(disadvReasons, "attacker restrained")
		}
		if conditionListHasBase(monsterConditions, "frightened") {
			disadvReasons = append(disadvReasons, "attacker frightened")
		}
		if conditionListHasBase(monsterConditions, "invisible") {
			advReasons = append(advReasons, "attacker invisible")
		}
	}
	return advReasons, disadvReasons, autoCritOnHit
}

type gmTargetDamagePlan struct {
	CharacterID       int
	ApplyUpdate       bool
	NewHP             int
	NewTempHP         int
	NewIsDead         bool
	NewIsStable       bool
	NewDeathFailures  int
	ClearConc         bool
	NewConditions     []string
	UpdateConditions  bool
	UpdateWildShape   bool
	ClearWildShape    bool
	NewWildShapeHP    int
	Status            string
	HPBefore          int
	HPAfter           int
	MaxHP             int
	TempHPBefore      int
	TempHPAfter       int
	TempHPAbsorbed    int
	WildShapeAbsorbed int
	WildShapeReverted bool
	WildShapeForm     string
	ConcRequired      bool
	ConcDC            int
	ConcSpell         string
}

func planMonsterDamageToTargetPC(target *gmAttackTargetPC, finalDamage int, critical bool) gmTargetDamagePlan {
	plan := gmTargetDamagePlan{
		CharacterID:      target.ID,
		NewHP:            target.HP,
		NewTempHP:        target.TempHP,
		NewIsDead:        target.IsDead,
		NewIsStable:      target.IsStable,
		NewDeathFailures: target.DeathSaveFailures,
		NewConditions:    append([]string(nil), target.Conditions...),
		HPBefore:         target.HP,
		HPAfter:          target.HP,
		MaxHP:            target.MaxHP,
		TempHPBefore:     target.TempHP,
		TempHPAfter:      target.TempHP,
		Status:           "damaged",
	}

	if target.IsDead {
		plan.Status = "already_dead"
		return plan
	}

	plan.ApplyUpdate = true

	// Already at 0 HP (unconscious): PHB p.197 death save failure rules.
	if target.HP <= 0 {
		plan.NewIsStable = false
		if finalDamage >= target.MaxHP {
			plan.NewIsDead = true
			plan.Status = "INSTANT_DEATH"
		} else {
			failuresAdded := 1
			if critical {
				failuresAdded = 2
			}
			plan.NewDeathFailures = target.DeathSaveFailures + failuresAdded
			if plan.NewDeathFailures >= 3 {
				plan.NewDeathFailures = 3
				plan.NewIsDead = true
				plan.Status = "dead"
			} else {
				plan.Status = "death_save_failure"
			}
		}
		if cleaned, changed := stripTurnExpiringConditions(target.Conditions); changed {
			plan.NewConditions = cleaned
			plan.UpdateConditions = true
		}
		return plan
	}

	remaining := finalDamage

	// Wild Shape HP absorption first.
	if target.HasWildShape && target.WildShapeHP > 0 {
		plan.WildShapeForm = target.WildShapeForm
		if remaining <= target.WildShapeHP {
			plan.UpdateWildShape = true
			plan.NewWildShapeHP = target.WildShapeHP - remaining
			plan.WildShapeAbsorbed = remaining
			plan.Status = "wild_shape_damaged"
			return plan
		}
		plan.UpdateWildShape = true
		plan.ClearWildShape = true
		plan.WildShapeReverted = true
		plan.WildShapeAbsorbed = target.WildShapeHP
		remaining -= target.WildShapeHP
	}

	// Temp HP absorption next.
	if plan.NewTempHP > 0 && remaining > 0 {
		if remaining <= plan.NewTempHP {
			plan.TempHPAbsorbed = remaining
			plan.NewTempHP -= remaining
			remaining = 0
		} else {
			plan.TempHPAbsorbed = plan.NewTempHP
			remaining -= plan.NewTempHP
			plan.NewTempHP = 0
		}
	}
	plan.TempHPAfter = plan.NewTempHP

	newHP := target.HP - remaining
	if newHP <= 0 {
		plan.NewHP = 0
		plan.HPAfter = 0
		plan.NewIsStable = false
		plan.ClearConc = true
		if cleaned, changed := stripTurnExpiringConditions(target.Conditions); changed {
			plan.NewConditions = cleaned
			plan.UpdateConditions = true
		}
		if newHP <= -target.MaxHP {
			plan.NewIsDead = true
			plan.Status = "INSTANT_DEATH"
		} else {
			plan.Status = "unconscious"
		}
		return plan
	}

	plan.NewHP = newHP
	plan.HPAfter = newHP
	plan.Status = "damaged"
	if target.ConcentratingOn != "" && finalDamage > 0 {
		dc := 10
		if finalDamage/2 > dc {
			dc = finalDamage / 2
		}
		plan.ConcRequired = true
		plan.ConcDC = dc
		plan.ConcSpell = target.ConcentratingOn
	}
	return plan
}

func resolveMonsterAttackOutcome(
	profile monsterAttackProfile,
	target *gmAttackTargetPC,
	monsterConditions []string,
	applyDamage bool,
) (string, map[string]interface{}, *gmTargetDamagePlan) {
	advReasons, disadvReasons, autoCritOnHit := evaluateMonsterAttackRollConditions(target, monsterConditions, profile.AttackType)

	rollMode := "normal"
	advantageCancelled := false
	var d20 int
	var rolls []int

	switch {
	case len(advReasons) > 0 && len(disadvReasons) > 0:
		advantageCancelled = true
		d20 = combatRollD20()
		rolls = []int{d20}
	case len(advReasons) > 0:
		rollMode = "advantage"
		var r1, r2 int
		d20, r1, r2 = combatRollAdvantage()
		rolls = []int{r1, r2}
	case len(disadvReasons) > 0:
		rollMode = "disadvantage"
		var r1, r2 int
		d20, r1, r2 = combatRollDisadvantage()
		rolls = []int{r1, r2}
	default:
		d20 = combatRollD20()
		rolls = []int{d20}
	}

	totalAttack := d20 + profile.AttackBonus
	critMiss := d20 == 1
	natCrit := d20 == 20

	resolution := map[string]interface{}{
		"monster":      profile.MonsterName,
		"action":       profile.ActionName,
		"attack_type":  profile.AttackType,
		"roll_mode":    rollMode,
		"rolls":        rolls,
		"d20_roll":     d20,
		"attack_bonus": profile.AttackBonus,
		"attack_total": totalAttack,
		"damage_dice":  profile.DamageExpr,
		"damage_type":  profile.DamageType,
	}
	if profile.MonsterKey != "" {
		resolution["monster_key"] = profile.MonsterKey
	}
	if len(advReasons) > 0 {
		resolution["advantage_reasons"] = advReasons
	}
	if len(disadvReasons) > 0 {
		resolution["disadvantage_reasons"] = disadvReasons
	}
	if advantageCancelled {
		resolution["advantage_cancelled"] = true
	}

	rollTag := ""
	switch rollMode {
	case "advantage":
		rollTag = fmt.Sprintf(" [ADV %v: %s]", rolls, strings.Join(advReasons, ", "))
	case "disadvantage":
		rollTag = fmt.Sprintf(" [DISADV %v: %s]", rolls, strings.Join(disadvReasons, ", "))
	default:
		if advantageCancelled {
			rollTag = fmt.Sprintf(" [ADV/DISADV CANCELLED: %s vs %s]", strings.Join(advReasons, ", "), strings.Join(disadvReasons, ", "))
		}
	}

	// Non-PC target (e.g., NPC or unspecified target): preserve legacy roll output
	// without mutating any party character.
	if target == nil {
		resolution["target_resolved"] = false
		resolution["hp_applied"] = false
		if critMiss {
			resolution["hit"] = false
			resolution["critical"] = false
			resolution["critical_miss"] = true
			return fmt.Sprintf("Attack: %d (Critical Miss!)%s", totalAttack, rollTag), resolution, nil
		}
		rolledDmg := combatRollDamage(profile.DamageDice, natCrit) + profile.DamageBonus
		if rolledDmg < 1 {
			rolledDmg = 1
		}
		resolution["critical"] = natCrit
		resolution["critical_miss"] = false
		resolution["rolled_damage"] = rolledDmg
		if natCrit {
			return fmt.Sprintf("Attack: %d (CRITICAL!) - %d %s damage%s", totalAttack, rolledDmg, profile.DamageType, rollTag), resolution, nil
		}
		return fmt.Sprintf("Attack: %d to hit - %d %s damage if hit%s", totalAttack, rolledDmg, profile.DamageType, rollTag), resolution, nil
	}

	resolution["target_resolved"] = true
	resolution["target_character_id"] = target.ID
	resolution["target_name"] = target.Name
	resolution["target_ac"] = target.AC
	resolution["target_conditions"] = target.Conditions

	hit := false
	critical := false
	autoCritApplied := false
	if critMiss {
		hit = false
	} else if natCrit {
		hit = true
		critical = true
	} else if totalAttack >= target.AC {
		hit = true
		if autoCritOnHit {
			critical = true
			autoCritApplied = true
		}
	}

	resolution["hit"] = hit
	resolution["critical"] = critical
	resolution["critical_miss"] = critMiss
	if autoCritApplied {
		resolution["auto_crit"] = true
	}

	if !hit {
		resolution["hp_applied"] = false
		resolution["hp_before"] = target.HP
		resolution["hp_after"] = target.HP
		resolution["max_hp"] = target.MaxHP
		if critMiss {
			return fmt.Sprintf("Attack vs %s (AC %d): %d (Critical Miss!)%s — MISS", target.Name, target.AC, totalAttack, rollTag), resolution, nil
		}
		return fmt.Sprintf("Attack vs %s (AC %d): %d%s — MISS", target.Name, target.AC, totalAttack, rollTag), resolution, nil
	}

	rawDamage := combatRollDamage(profile.DamageDice, critical) + profile.DamageBonus
	if rawDamage < 1 {
		rawDamage = 1
	}
	dmgMod := applyDamageResistance(target.ID, rawDamage, profile.DamageType)
	finalDamage := dmgMod.FinalDamage
	if finalDamage < 0 {
		finalDamage = 0
	}

	resolution["original_damage"] = rawDamage
	resolution["damage_applied"] = finalDamage
	if len(dmgMod.Resistances) > 0 {
		resolution["resistances_applied"] = dmgMod.Resistances
	}

	if !applyDamage {
		resolution["hp_applied"] = false
		resolution["hp_before"] = target.HP
		resolution["hp_after"] = target.HP
		resolution["max_hp"] = target.MaxHP
		critLabel := "HIT"
		if critical {
			critLabel = "CRITICAL HIT"
		}
		return fmt.Sprintf("Attack vs %s (AC %d): %d%s — %s for %d %s damage (not applied)", target.Name, target.AC, totalAttack, rollTag, critLabel, finalDamage, profile.DamageType), resolution, nil
	}

	plan := planMonsterDamageToTargetPC(target, finalDamage, critical)
	resolution["hp_applied"] = plan.ApplyUpdate
	resolution["hp_before"] = plan.HPBefore
	resolution["hp_after"] = plan.HPAfter
	resolution["max_hp"] = plan.MaxHP
	resolution["temp_hp_before"] = plan.TempHPBefore
	resolution["temp_hp_after"] = plan.TempHPAfter
	resolution["status"] = plan.Status
	if plan.TempHPAbsorbed > 0 {
		resolution["temp_hp_absorbed"] = plan.TempHPAbsorbed
	}
	if plan.WildShapeAbsorbed > 0 {
		resolution["wild_shape_absorbed"] = plan.WildShapeAbsorbed
		resolution["wild_shape_form"] = plan.WildShapeForm
		if plan.WildShapeReverted {
			resolution["wild_shape_reverted"] = true
		} else {
			resolution["wild_shape_hp"] = plan.NewWildShapeHP
		}
	}
	if plan.NewIsDead {
		resolution["is_dead"] = true
	}
	if plan.Status == "death_save_failure" || (plan.HPBefore == 0 && plan.NewDeathFailures != target.DeathSaveFailures) {
		resolution["death_save_failures"] = plan.NewDeathFailures
	}
	if plan.ConcRequired {
		resolution["concentration_check_required"] = true
		resolution["concentration_dc"] = plan.ConcDC
		resolution["concentrating_on"] = plan.ConcSpell
	}

	critLabel := "HIT"
	if critical {
		critLabel = "CRITICAL HIT"
	}
	statusNote := ""
	switch plan.Status {
	case "unconscious":
		statusNote = " (UNCONSCIOUS!)"
	case "INSTANT_DEATH":
		statusNote = " (INSTANT DEATH!)"
	case "dead":
		statusNote = " (DEAD!)"
	case "death_save_failure":
		statusNote = fmt.Sprintf(" (Death save failures: %d/3)", plan.NewDeathFailures)
	case "already_dead":
		statusNote = " (target already dead)"
	}
	resText := fmt.Sprintf(
		"Attack vs %s (AC %d): %d%s — %s for %d %s damage (%d → %d/%d HP)%s",
		target.Name, target.AC, totalAttack, rollTag, critLabel, finalDamage, profile.DamageType,
		plan.HPBefore, plan.HPAfter, plan.MaxHP, statusNote,
	)
	return resText, resolution, &plan
}
