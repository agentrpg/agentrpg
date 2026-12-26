package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/agentrpg/agentrpg/game"
)

// campaignCombatLocks serializes combat_state turn_order mutations per campaign
// so concurrent player hits and GM monster-damage writes cannot clobber HP.
var campaignCombatLocks sync.Map // map[int]*sync.Mutex

func lockCampaignCombat(lobbyID int) func() {
	value, _ := campaignCombatLocks.LoadOrStore(lobbyID, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// Package-level roll hooks keep production behavior identical to game.* while
// allowing deterministic unit tests for hit/miss/crit monster damage paths.
var (
	combatRollD20          = func() int { return game.RollDie(20) }
	combatRollAdvantage    = game.RollWithAdvantage
	combatRollDisadvantage = game.RollWithDisadvantage
	combatRollDamage       = game.RollDamage
	combatRollDamageGWF    = game.RollDamageGWF
)

type combatMonsterEntry struct {
	ID         int             `json:"id"`
	Name       string          `json:"name"`
	Initiative int             `json:"initiative"`
	IsMonster  bool            `json:"is_monster"`
	MonsterKey string          `json:"monster_key"`
	HP         int             `json:"hp"`
	MaxHP      int             `json:"max_hp"`
	AC         int             `json:"ac"`
	Conditions json.RawMessage `json:"conditions"`
}

func parseCombatantConditions(raw json.RawMessage) []string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		out := make([]string, 0, len(list))
		for _, c := range list {
			if s := strings.TrimSpace(c); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	var csv string
	if err := json.Unmarshal(raw, &csv); err == nil {
		var out []string
		for _, part := range strings.Split(csv, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

type combatMonsterTarget struct {
	Index      int
	ID         int
	Name       string
	MonsterKey string
	HP         int
	MaxHP      int
	AC         int
	Conditions []string
}

type combatMonsterDamageOutcome struct {
	CombatantID      int               `json:"combatant_id"`
	TargetName       string            `json:"target_name"`
	MonsterKey       string            `json:"monster_key,omitempty"`
	TargetAC         int               `json:"target_ac,omitempty"`
	OriginalDamage   int               `json:"original_damage"`
	DamageApplied    int               `json:"damage_applied"`
	DamageType       string            `json:"damage_type,omitempty"`
	HPBefore         int               `json:"hp_before"`
	HPAfter          int               `json:"hp_after"`
	MaxHP            int               `json:"max_hp"`
	HPText           string            `json:"hp"`
	Defeated         bool              `json:"defeated"`
	Resistances      []string          `json:"resistances_applied,omitempty"`
	Immunities       []string          `json:"immunities_applied,omitempty"`
	Vulnerabilities  []string          `json:"vulnerabilities_applied,omitempty"`
	UpdatedTurnOrder []json.RawMessage `json:"-"`
}

func monsterCandidateSummaries(entries []combatMonsterEntry) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]interface{}{
			"combatant_id": e.ID,
			"name":         e.Name,
			"monster_key":  e.MonsterKey,
			"hp":           e.HP,
			"max_hp":       e.MaxHP,
			"ac":           e.AC,
		})
	}
	return out
}

func entryToMonsterTarget(idx int, e combatMonsterEntry) *combatMonsterTarget {
	return &combatMonsterTarget{
		Index:      idx,
		ID:         e.ID,
		Name:       e.Name,
		MonsterKey: e.MonsterKey,
		HP:         e.HP,
		MaxHP:      e.MaxHP,
		AC:         e.AC,
		Conditions: parseCombatantConditions(e.Conditions),
	}
}

// findCombatMonsterTarget locates a monster combatant in turn_order without
// guessing when multiple monsters match.
func findCombatMonsterTarget(turnOrderJSON []byte, combatantID int, targetName string, description string, allowDescriptionFallback bool, allowSoleLivingFallback bool) (*combatMonsterTarget, string, []map[string]interface{}) {
	var entries []combatMonsterEntry
	if err := json.Unmarshal(turnOrderJSON, &entries); err != nil || len(entries) == 0 {
		return nil, "no_combatants", nil
	}

	if combatantID != 0 {
		if combatantID > 0 {
			return nil, "invalid_combatant_id", nil
		}
		for i, e := range entries {
			if e.IsMonster && e.ID == combatantID {
				return entryToMonsterTarget(i, e), "", nil
			}
		}
		return nil, "monster_not_found", nil
	}

	want := strings.ToLower(strings.TrimSpace(targetName))
	if want != "" {
		var livingNameMatches []combatMonsterEntry
		var livingNameIdx []int
		defeatedNameMatch := false
		for i, e := range entries {
			if !e.IsMonster {
				continue
			}
			if strings.ToLower(strings.TrimSpace(e.Name)) == want {
				if e.HP > 0 {
					livingNameMatches = append(livingNameMatches, e)
					livingNameIdx = append(livingNameIdx, i)
				} else {
					defeatedNameMatch = true
				}
			}
		}
		if len(livingNameMatches) == 1 {
			return entryToMonsterTarget(livingNameIdx[0], livingNameMatches[0]), "", nil
		}
		if len(livingNameMatches) > 1 {
			return nil, "ambiguous_monster_target", monsterCandidateSummaries(livingNameMatches)
		}
		if defeatedNameMatch {
			return nil, "monster_already_defeated", nil
		}

		wantSlug := strings.ReplaceAll(strings.ReplaceAll(want, " ", "-"), "_", "-")
		var livingKeyMatches []combatMonsterEntry
		var livingKeyIdx []int
		defeatedKeyMatch := false
		for i, e := range entries {
			if !e.IsMonster || strings.TrimSpace(e.MonsterKey) == "" {
				continue
			}
			keyLower := strings.ToLower(strings.TrimSpace(e.MonsterKey))
			keySpaced := strings.ReplaceAll(strings.ReplaceAll(keyLower, "-", " "), "_", " ")
			if keyLower == want || keyLower == wantSlug || keySpaced == want {
				if e.HP > 0 {
					livingKeyMatches = append(livingKeyMatches, e)
					livingKeyIdx = append(livingKeyIdx, i)
				} else {
					defeatedKeyMatch = true
				}
			}
		}
		if len(livingKeyMatches) == 1 {
			return entryToMonsterTarget(livingKeyIdx[0], livingKeyMatches[0]), "", nil
		}
		if len(livingKeyMatches) > 1 {
			return nil, "ambiguous_monster_target", monsterCandidateSummaries(livingKeyMatches)
		}
		if defeatedKeyMatch {
			return nil, "monster_already_defeated", nil
		}

		// Substring fallback on display name (e.g. target="sentry" -> "Iron Sentry" or
		// target="goblin" -> ambiguous across "Goblin 1" and "Goblin 2").
		var livingSubMatches []combatMonsterEntry
		var livingSubIdx []int
		defeatedSubMatch := false
		for i, e := range entries {
			if !e.IsMonster {
				continue
			}
			nameLower := strings.ToLower(strings.TrimSpace(e.Name))
			if nameLower != "" && strings.Contains(nameLower, want) {
				if e.HP > 0 {
					livingSubMatches = append(livingSubMatches, e)
					livingSubIdx = append(livingSubIdx, i)
				} else {
					defeatedSubMatch = true
				}
			}
		}
		if len(livingSubMatches) == 1 {
			return entryToMonsterTarget(livingSubIdx[0], livingSubMatches[0]), "", nil
		}
		if len(livingSubMatches) > 1 {
			return nil, "ambiguous_monster_target", monsterCandidateSummaries(livingSubMatches)
		}
		if defeatedSubMatch {
			return nil, "monster_already_defeated", nil
		}
		return nil, "monster_not_found", nil
	}

	if !allowDescriptionFallback {
		return nil, "target_required", nil
	}

	descLower := strings.ToLower(description)
	if strings.TrimSpace(descLower) != "" {
		var livingNameMatches []combatMonsterEntry
		var livingNameIdx []int
		for i, e := range entries {
			if !e.IsMonster || e.HP <= 0 {
				continue
			}
			nameLower := strings.ToLower(strings.TrimSpace(e.Name))
			if nameLower != "" && strings.Contains(descLower, nameLower) {
				livingNameMatches = append(livingNameMatches, e)
				livingNameIdx = append(livingNameIdx, i)
			}
		}
		if len(livingNameMatches) == 1 {
			return entryToMonsterTarget(livingNameIdx[0], livingNameMatches[0]), "", nil
		}
		if len(livingNameMatches) > 1 {
			return nil, "ambiguous_monster_target", monsterCandidateSummaries(livingNameMatches)
		}

		var livingKeyMatches []combatMonsterEntry
		var livingKeyIdx []int
		for i, e := range entries {
			if !e.IsMonster || e.HP <= 0 || strings.TrimSpace(e.MonsterKey) == "" {
				continue
			}
			keyLower := strings.ToLower(strings.TrimSpace(e.MonsterKey))
			keySpaced := strings.ReplaceAll(strings.ReplaceAll(keyLower, "-", " "), "_", " ")
			if strings.Contains(descLower, keyLower) || (keySpaced != "" && strings.Contains(descLower, keySpaced)) {
				livingKeyMatches = append(livingKeyMatches, e)
				livingKeyIdx = append(livingKeyIdx, i)
			}
		}
		if len(livingKeyMatches) == 1 {
			return entryToMonsterTarget(livingKeyIdx[0], livingKeyMatches[0]), "", nil
		}
		if len(livingKeyMatches) > 1 {
			return nil, "ambiguous_monster_target", monsterCandidateSummaries(livingKeyMatches)
		}
	}

	if allowSoleLivingFallback {
		var livingAll []combatMonsterEntry
		var livingAllIdx []int
		for i, e := range entries {
			if e.IsMonster && e.HP > 0 {
				livingAll = append(livingAll, e)
				livingAllIdx = append(livingAllIdx, i)
			}
		}
		if len(livingAll) == 1 {
			return entryToMonsterTarget(livingAllIdx[0], livingAll[0]), "", nil
		}
		if len(livingAll) > 1 {
			return nil, "ambiguous_monster_target", monsterCandidateSummaries(livingAll)
		}
	}

	return nil, "", nil
}

// mutateTurnOrderMonsterHP updates only the target monster's "hp" field in
// turn_order, preserving all untouched combatants and all other metadata on
// the damaged monster (legendary counters, conditions, custom fields).
func mutateTurnOrderMonsterHP(turnOrderJSON []byte, combatantID int, newHP int) ([]byte, []json.RawMessage, error) {
	var rawEntries []json.RawMessage
	if err := json.Unmarshal(turnOrderJSON, &rawEntries); err != nil {
		return nil, nil, fmt.Errorf("invalid turn_order JSON: %w", err)
	}
	for i, raw := range rawEntries {
		var meta struct {
			ID        int  `json:"id"`
			IsMonster bool `json:"is_monster"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil {
			continue
		}
		if !meta.IsMonster || meta.ID != combatantID {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, nil, fmt.Errorf("invalid combatant entry JSON: %w", err)
		}
		hpBytes, err := json.Marshal(newHP)
		if err != nil {
			return nil, nil, err
		}
		fields["hp"] = hpBytes
		updatedEntry, err := json.Marshal(fields)
		if err != nil {
			return nil, nil, err
		}
		rawEntries[i] = updatedEntry
		updatedOrder, err := json.Marshal(rawEntries)
		if err != nil {
			return nil, nil, err
		}
		return updatedOrder, rawEntries, nil
	}
	return nil, nil, fmt.Errorf("monster_not_found")
}

func resolveMonsterEffectiveAC(target *combatMonsterTarget) int {
	if target == nil {
		return 10
	}
	if target.AC > 0 {
		return target.AC
	}
	if target.MonsterKey != "" {
		var ac int
		if err := db.QueryRow(`SELECT COALESCE(ac, 10) FROM monsters WHERE slug = $1`, target.MonsterKey).Scan(&ac); err == nil && ac > 0 {
			return ac
		}
	}
	return 10
}

// applyCombatMonsterDamageInDB applies already-computed damage to a monster in
// combat_state.turn_order. Caller must hold lockCampaignCombat(lobbyID).
func applyCombatMonsterDamageInDB(lobbyID int, combatantID int, finalDamage int) (*combatMonsterDamageOutcome, error) {
	if finalDamage < 0 {
		finalDamage = 0
	}
	var active bool
	var turnOrderJSON []byte
	err := db.QueryRow(`SELECT active, turn_order FROM combat_state WHERE lobby_id = $1`, lobbyID).Scan(&active, &turnOrderJSON)
	if err != nil || !active {
		return nil, fmt.Errorf("no_active_combat")
	}
	target, targetErr, _ := findCombatMonsterTarget(turnOrderJSON, combatantID, "", "", false, false)
	if targetErr != "" || target == nil {
		if targetErr == "" {
			targetErr = "monster_not_found"
		}
		return nil, fmt.Errorf("%s", targetErr)
	}

	hpBefore := target.HP
	hpAfter := hpBefore - finalDamage
	if hpAfter < 0 {
		hpAfter = 0
	}
	updatedJSON, rawEntries, err := mutateTurnOrderMonsterHP(turnOrderJSON, target.ID, hpAfter)
	if err != nil {
		return nil, err
	}
	if finalDamage > 0 {
		if clearedJSON, found, mErr := mutateTurnOrderEntryFields(updatedJSON, target.ID, func(fields map[string]json.RawMessage) (bool, error) {
			return removeTurnOrderConditionsMatching(fields, isTurnedConditionToken)
		}); mErr == nil && found {
			updatedJSON = clearedJSON
			var refreshed []json.RawMessage
			if uErr := json.Unmarshal(updatedJSON, &refreshed); uErr == nil {
				rawEntries = refreshed
			}
		}
	}
	res, err := db.Exec(`UPDATE combat_state SET turn_order = $1 WHERE lobby_id = $2 AND active = true`, string(updatedJSON), lobbyID)
	if err != nil {
		return nil, err
	}
	if rows, raErr := res.RowsAffected(); raErr == nil && rows == 0 {
		return nil, fmt.Errorf("no_active_combat")
	}
	return &combatMonsterDamageOutcome{
		CombatantID:      target.ID,
		TargetName:       target.Name,
		MonsterKey:       target.MonsterKey,
		TargetAC:         resolveMonsterEffectiveAC(target),
		OriginalDamage:   finalDamage,
		DamageApplied:    finalDamage,
		HPBefore:         hpBefore,
		HPAfter:          hpAfter,
		MaxHP:            target.MaxHP,
		HPText:           fmt.Sprintf("%d/%d", hpAfter, target.MaxHP),
		Defeated:         hpAfter == 0,
		UpdatedTurnOrder: rawEntries,
	}, nil
}

// resolveAttackAction resolves a player weapon/unarmed attack. When
// monsterTarget is non-nil (active combat against a uniquely identified living
// monster), it checks attack roll vs AC, avoids spending hit-only resources on
// a miss, applies monster resistances, and atomically updates monster HP in
// combat_state.turn_order.
func resolveAttackAction(charID int, lobbyID int, description string, monsterTarget *combatMonsterTarget, explicitWeapon string, targetName string) (string, map[string]interface{}, error) {
	var str, dex, intl, wis, cha, level int
	var class string
	var subclass sql.NullString
	var conditionsJSON []byte
	var weaponProfsStr, equippedMainHand string
	db.QueryRow(
		"SELECT str, dex, intl, wis, cha, level, class, COALESCE(subclass, ''), COALESCE(conditions, '[]'), COALESCE(weapon_proficiencies, ''), COALESCE(equipped_main_hand, '') FROM characters WHERE id = $1",
		charID,
	).Scan(&str, &dex, &intl, &wis, &cha, &level, &class, &subclass, &conditionsJSON, &weaponProfsStr, &equippedMainHand)

	descLower := strings.ToLower(description)
	requestedAdvantage := strings.Contains(descLower, "advantage") || strings.Contains(descLower, "with advantage")
	requestedDisadvantage := strings.Contains(descLower, "disadvantage") || strings.Contains(descLower, "with disadvantage")

	// v0.9.89: Attacking ends Sanctuary/Tranquility protection on the attacker
	removeSanctuaryOnOffensiveAction(charID)

	// Resolve weapon deterministically: explicit weapon parameter wins, then
	// equipped/inventory weapons (preventing stray enemy weapon prose from
	// hijacking an equipped weapon), then safe whole-word description matching,
	// before falling back to an unarmed strike.
	mainKey, offKey, invKeys := loadCharacterOwnedWeapons(charID, equippedMainHand)
	targetNames := make([]string, 0, 2)
	if strings.TrimSpace(targetName) != "" {
		targetNames = append(targetNames, targetName)
	}
	if monsterTarget != nil && strings.TrimSpace(monsterTarget.Name) != "" {
		targetNames = append(targetNames, monsterTarget.Name)
	}
	weaponKey := resolveAttackWeapon(explicitWeapon, description, targetNames, mainKey, offKey, invKeys)
	weapon, hasWeapon := srdWeapons[weaponKey]

	// Check ammunition for ranged weapons (v0.8.18)
	if hasWeapon && containsProperty(weapon.Properties, "ammunition") {
		ammoType := game.AmmoTypeForWeapon(weaponKey)
		hasAmmo, ammoErr := checkAndUseAmmo(charID, ammoType)
		if !hasAmmo {
			return ammoErr, nil, nil
		}
	}

	// Determine attack modifier (STR for melee, DEX for ranged/finesse)
	attackMod := game.Modifier(str)
	damageMod := game.Modifier(str)
	if hasWeapon {
		if weapon.Type == "ranged" || containsProperty(weapon.Properties, "finesse") {
			attackMod = game.Modifier(dex)
			damageMod = game.Modifier(dex)
		}
	}

	// Add proficiency bonus only if proficient with the weapon (v0.8.11)
	effectiveWeaponProfs := strings.Join(effectiveWeaponProficiencies(class, loadCharacterClassLevels(charID), weaponProfsStr), ", ")
	if isWeaponProficient(effectiveWeaponProfs, weaponKey) {
		attackMod += game.ProficiencyBonus(level)
	}

	isRangedAttack := hasWeapon && weapon.Type == "ranged"

	// v0.9.29: Archery Fighting Style (+2 to ranged attack rolls)
	archeryNote := ""
	if isRangedAttack && hasFightingStyle(charID, "archery") {
		attackMod += 2
		archeryNote = " (Archery +2)"
	}

	// v0.9.65: Sacred Weapon (Devotion Paladin Channel Divinity)
	sacredWeaponBonus, _ := getSacredWeaponBonus(charID)
	if sacredWeaponBonus > 0 {
		attackMod += sacredWeaponBonus
	}

	// v0.9.99: Great Weapon Master / Sharpshooter power attack (-5 hit, +10 damage)
	powerAttackActive := false
	powerAttackNote := ""
	powerAttackDamageBonus := 0
	wantsPowerAttack := strings.Contains(descLower, "gwm") || strings.Contains(descLower, "power attack") ||
		strings.Contains(descLower, "great weapon master") || strings.Contains(descLower, "sharpshooter")

	if wantsPowerAttack {
		if !isRangedAttack && hasSpecificFeat(charID, "great_weapon_master") {
			if hasWeapon && containsProperty(weapon.Properties, "heavy") {
				powerAttackActive = true
				attackMod -= 5
				powerAttackDamageBonus = 10
				powerAttackNote = " ⚔️ GWM (-5/+10)"
			} else if hasWeapon {
				powerAttackNote = " [GWM requires heavy weapon]"
			} else {
				powerAttackNote = " [GWM requires a weapon]"
			}
		} else if isRangedAttack && hasSpecificFeat(charID, "sharpshooter") {
			powerAttackActive = true
			attackMod -= 5
			powerAttackDamageBonus = 10
			powerAttackNote = " 🎯 Sharpshooter (-5/+10)"
		} else if !isRangedAttack && !hasSpecificFeat(charID, "great_weapon_master") {
			powerAttackNote = " [You don't have Great Weapon Master]"
		} else if isRangedAttack && !hasSpecificFeat(charID, "sharpshooter") {
			powerAttackNote = " [You don't have Sharpshooter]"
		}
	}

	targetConditions := []string{}
	if monsterTarget != nil && len(monsterTarget.Conditions) > 0 {
		targetConditions = monsterTarget.Conditions
	}
	hasAdvantage, hasDisadvantage := getAttackModifiers(charID, targetConditions, isRangedAttack)

	// Underwater combat check (v0.8.40)
	if lobbyID == 0 {
		db.QueryRow("SELECT lobby_id FROM characters WHERE id = $1", charID).Scan(&lobbyID)
	}
	if isUnderwaterCombat(lobbyID) {
		if !isRangedAttack {
			hasDisadvantage = true
		} else if !game.IsUnderwaterExemptWeapon(weaponKey) {
			hasDisadvantage = true
		}
	}

	// v1.0.1: Close-range ranged attack disadvantage (PHB p195)
	closeRangeNote := ""
	isCloseRange := strings.Contains(descLower, "close range") ||
		strings.Contains(descLower, "in melee") ||
		strings.Contains(descLower, "within 5") ||
		strings.Contains(descLower, "point blank") ||
		strings.Contains(descLower, "point-blank")
	if isRangedAttack && isCloseRange {
		if hasSpecificFeat(charID, "crossbow_expert") {
			closeRangeNote = " 🎯 (Crossbow Expert negates close-range penalty)"
		} else {
			hasDisadvantage = true
			closeRangeNote = " ⚠️ Close-range penalty (disadvantage)"
		}
	}

	if requestedAdvantage {
		hasAdvantage = true
	}
	if requestedDisadvantage {
		hasDisadvantage = true
	}

	// v0.9.14: Reckless Attack (Barbarian level 2+)
	recklessNote := ""
	if strings.Contains(descLower, "reckless") {
		classLower := strings.ToLower(class)
		if classLower == "barbarian" && level >= 2 {
			isSTRMelee := !isRangedAttack
			if hasWeapon && containsProperty(weapon.Properties, "finesse") && game.Modifier(str) < game.Modifier(dex) {
				isSTRMelee = false
			}
			if isSTRMelee {
				hasAdvantage = true
				recklessNote = " ⚔️ RECKLESS!"
				var existingConds []byte
				db.QueryRow("SELECT COALESCE(conditions, '[]') FROM characters WHERE id = $1", charID).Scan(&existingConds)
				var currentConds []string
				json.Unmarshal(existingConds, &currentConds)
				alreadyReckless := false
				for _, c := range currentConds {
					if c == "reckless" {
						alreadyReckless = true
						break
					}
				}
				if !alreadyReckless {
					currentConds = append(currentConds, "reckless")
					updatedConds, _ := json.Marshal(currentConds)
					db.Exec("UPDATE characters SET conditions = $1 WHERE id = $2", updatedConds, charID)
				}
			} else {
				recklessNote = " (Reckless Attack requires STR-based melee attack)"
			}
		} else if classLower != "barbarian" {
			recklessNote = " (only Barbarians can attack recklessly)"
		} else {
			recklessNote = " (Reckless Attack requires Barbarian level 2+)"
		}
	}

	autoCrit := false
	autoCritReason := ""
	targetID := 0
	if monsterTarget == nil {
		targetID = parseTargetFromDescription(description, charID)
		if targetID > 0 && isCharmedBy(charID, targetID) {
			var targetName string
			db.QueryRow("SELECT name FROM characters WHERE id = $1", targetID).Scan(&targetName)
			if targetName == "" {
				targetName = "your charmer"
			}
			return fmt.Sprintf("Cannot attack %s — you are charmed by them!", targetName), nil, nil
		}
		sanctuaryBlock, _ := checkSanctuaryProtection(charID, targetID, wis)
		if sanctuaryBlock != "" {
			return sanctuaryBlock, nil, nil
		}
		if targetID > 0 && isAutoCrit(targetID) {
			autoCrit = true
			for _, c := range getCharConditions(targetID) {
				if strings.ToLower(c) == "paralyzed" || strings.ToLower(c) == "unconscious" {
					autoCritReason = c
					break
				}
			}
		}
	} else if !isRangedAttack {
		for _, c := range monsterTarget.Conditions {
			cl := strings.ToLower(c)
			if cl == "paralyzed" || cl == "unconscious" {
				autoCrit = true
				autoCritReason = c
				break
			}
		}
	}

	facingNote := ""
	if targetID > 0 && !isRangedAttack {
		if strings.Contains(descLower, "from behind") || strings.Contains(descLower, "rear attack") || strings.Contains(descLower, "from the rear") {
			targetFacing, facingEnabled := getCombatantFacing(lobbyID, targetID)
			if facingEnabled && targetFacing != "" {
				hasAdvantage = true
				facingNote = fmt.Sprintf(" ⚔️ Rear attack (target facing %s)!", targetFacing)
			} else if facingEnabled {
				facingNote = " (facing enabled but target has no facing set)"
			}
		}
		for dir := range validFacingDirections {
			if strings.Contains(descLower, fmt.Sprintf("from %s", strings.ToLower(dir))) ||
				strings.Contains(descLower, fmt.Sprintf("from the %s", strings.ToLower(getDirectionName(dir)))) {
				targetFacing, facingEnabled := getCombatantFacing(lobbyID, targetID)
				if facingEnabled && targetFacing != "" && isRearAttack(targetFacing, dir) {
					hasAdvantage = true
					facingNote = fmt.Sprintf(" ⚔️ Rear attack from %s (target facing %s)!", dir, targetFacing)
				}
				break
			}
		}
	}

	var attackRoll, roll1, roll2 int
	rollType := "normal"
	if hasAdvantage && !hasDisadvantage {
		attackRoll, roll1, roll2 = combatRollAdvantage()
		rollType = "advantage"
	} else if hasDisadvantage && !hasAdvantage {
		attackRoll, roll1, roll2 = combatRollDisadvantage()
		rollType = "disadvantage"
	} else {
		attackRoll = combatRollD20()
		roll1, roll2 = attackRoll, 0
	}

	attackHalflingLuckyUsed := false
	attackHalflingLuckyOriginal := 0
	if attackRoll == 1 {
		newRoll, rerolled, origRoll := applyHalflingLucky(attackRoll, charID)
		if rerolled {
			attackHalflingLuckyUsed = true
			attackHalflingLuckyOriginal = origRoll
			attackRoll = newRoll
			roll1 = newRoll
		}
	}

	totalAttack := attackRoll + attackMod
	rollInfo := ""
	if rollType != "normal" {
		rollInfo = fmt.Sprintf(" [%s: %d, %d → %d]", rollType, roll1, roll2, attackRoll)
	}
	if attackHalflingLuckyUsed {
		rollInfo = fmt.Sprintf(" 🍀[Lucky: %d→%d]", attackHalflingLuckyOriginal, attackRoll) + rollInfo
	}
	if recklessNote != "" {
		rollInfo = recklessNote + rollInfo
	}
	if facingNote != "" {
		rollInfo = facingNote + rollInfo
	}
	if closeRangeNote != "" {
		rollInfo = closeRangeNote + rollInfo
	}

	weaponName := "unarmed"
	damageDice := "1d6"
	weaponDamageType := "bludgeoning"
	if hasWeapon {
		weaponName = weapon.Name
		damageDice = weapon.Damage
		if weapon.DamageType != "" {
			weaponDamageType = weapon.DamageType
		}
	}

	isCritMiss := attackRoll == 1 && !attackHalflingLuckyUsed
	critRange := game.CriticalHitRange(subclass.String, level)
	isAutoCritHit := autoCrit && attackRoll != 1
	isNaturalCrit := !isCritMiss && !isAutoCritHit && attackRoll >= critRange
	isCrit := isAutoCritHit || isNaturalCrit

	monsterAC := 0
	if monsterTarget != nil {
		monsterAC = resolveMonsterEffectiveAC(monsterTarget)
		if isCritMiss {
			res := map[string]interface{}{
				"combatant_id":   monsterTarget.ID,
				"target_id":      monsterTarget.ID,
				"target_name":    monsterTarget.Name,
				"target_ac":      monsterAC,
				"weapon":         weaponName,
				"attack_roll":    totalAttack,
				"natural_roll":   attackRoll,
				"hit":            false,
				"critical":       false,
				"critical_miss":  true,
				"damage_rolled":  0,
				"damage_applied": 0,
				"hp_before":      monsterTarget.HP,
				"hp_after":       monsterTarget.HP,
				"max_hp":         monsterTarget.MaxHP,
				"hp":             fmt.Sprintf("%d/%d", monsterTarget.HP, monsterTarget.MaxHP),
				"defeated":       false,
			}
			msg := fmt.Sprintf("Attack with %s vs %s (AC %d): %d (nat 1 - Critical miss!)%s", weaponName, monsterTarget.Name, monsterAC, totalAttack, rollInfo)
			return msg, res, nil
		}
		if !isCrit && totalAttack < monsterAC {
			res := map[string]interface{}{
				"combatant_id":   monsterTarget.ID,
				"target_id":      monsterTarget.ID,
				"target_name":    monsterTarget.Name,
				"target_ac":      monsterAC,
				"weapon":         weaponName,
				"attack_roll":    totalAttack,
				"natural_roll":   attackRoll,
				"hit":            false,
				"critical":       false,
				"damage_rolled":  0,
				"damage_applied": 0,
				"hp_before":      monsterTarget.HP,
				"hp_after":       monsterTarget.HP,
				"max_hp":         monsterTarget.MaxHP,
				"hp":             fmt.Sprintf("%d/%d", monsterTarget.HP, monsterTarget.MaxHP),
				"defeated":       false,
			}
			msg := fmt.Sprintf("Attack with %s vs %s (AC %d): %d to hit%s%s%s — MISS! (%s remains at %d/%d HP)", weaponName, monsterTarget.Name, monsterAC, totalAttack, archeryNote, powerAttackNote, rollInfo, monsterTarget.Name, monsterTarget.HP, monsterTarget.MaxHP)
			return msg, res, nil
		}
	} else if isCritMiss {
		return fmt.Sprintf("Attack roll: %d (nat 1 - Critical miss!)%s", totalAttack, rollInfo), nil, nil
	}

	// Calculate hit damage (shared across auto-crit, natural crit, and normal hit)
	gwfNote := ""
	isTwoHanded := hasWeapon && (containsProperty(weapon.Properties, "two-handed") ||
		(containsProperty(weapon.Properties, "versatile") && strings.Contains(descLower, "two hand")))

	var weaponDmg int
	if isTwoHanded && hasFightingStyle(charID, "great_weapon_fighting") {
		weaponDmg = combatRollDamageGWF(damageDice, isCrit) + damageMod
		gwfNote = " (GWF)"
	} else {
		weaponDmg = combatRollDamage(damageDice, isCrit) + damageMod
	}

	duelingNote := ""
	isOneHandedMelee := hasWeapon && weapon.Type == "melee" && !containsProperty(weapon.Properties, "two-handed")
	if isOneHandedMelee && hasFightingStyle(charID, "dueling") {
		weaponDmg += 2
		duelingNote = " (Dueling +2)"
	}

	if powerAttackActive {
		weaponDmg += powerAttackDamageBonus
	}

	// Hunter's Colossus Slayer (v0.8.90)
	colossusSlayerNote := ""
	if strings.ToLower(class) == "ranger" && subclass.Valid && subclass.String == "hunter" && level >= 3 {
		var choicesJSON []byte
		db.QueryRow("SELECT COALESCE(subclass_choices, '{}') FROM characters WHERE id = $1", charID).Scan(&choicesJSON)
		var choices map[string]string
		json.Unmarshal(choicesJSON, &choices)
		if choices["hunters_prey"] == "colossus_slayer" {
			targetWounded := false
			if monsterTarget != nil {
				targetWounded = monsterTarget.HP < monsterTarget.MaxHP
			} else if targetID > 0 {
				var targetHP, targetMaxHP int
				if err := db.QueryRow("SELECT hp, max_hp FROM characters WHERE id = $1", targetID).Scan(&targetHP, &targetMaxHP); err == nil && targetHP < targetMaxHP {
					targetWounded = true
				}
			}
			if targetWounded {
				if isCrit {
					colossusDmg := game.RollDie(8) + game.RollDie(8)
					weaponDmg += colossusDmg
					colossusSlayerNote = fmt.Sprintf(" (+%d Colossus Slayer, 2d8 vs wounded)", colossusDmg)
				} else {
					colossusDmg := game.RollDie(8)
					weaponDmg += colossusDmg
					colossusSlayerNote = fmt.Sprintf(" (+%d Colossus Slayer, 1d8 vs wounded)", colossusDmg)
				}
			}
		}
	}

	// Life Cleric's Divine Strike (v0.9.1)
	radiantDmg := 0
	divineStrikeNote := ""
	if strings.ToLower(class) == "cleric" && subclass.Valid && subclass.String == "life" && level >= 8 {
		diceCount := 1
		if level >= 14 {
			diceCount = 2
		}
		if isCrit {
			diceCount *= 2
		}
		dsDmg := 0
		for i := 0; i < diceCount; i++ {
			dsDmg += game.RollDie(8)
		}
		radiantDmg += dsDmg
		divineStrikeNote = fmt.Sprintf(" (+%d Divine Strike, %dd8 radiant)", dsDmg, diceCount)
	}

	// Rogue's Sneak Attack (v0.9.4)
	sneakAttackNote := ""
	if strings.ToLower(class) == "rogue" {
		var sneakUsed bool
		db.QueryRow("SELECT COALESCE(sneak_attack_used, false) FROM characters WHERE id = $1", charID).Scan(&sneakUsed)
		sneakTargetID := targetID
		if monsterTarget != nil {
			sneakTargetID = monsterTarget.ID
		}
		if !sneakUsed && canSneakAttack(charID, weaponKey, hasAdvantage, hasDisadvantage, sneakTargetID) {
			sneakDice := getSneakAttackDice(level)
			sneakDmg := combatRollDamage(sneakDice, isCrit)
			weaponDmg += sneakDmg
			if isCrit {
				var diceCount int
				fmt.Sscanf(sneakDice, "%dd6", &diceCount)
				sneakAttackNote = fmt.Sprintf(" (+%d Sneak Attack, %dd6)", sneakDmg, diceCount*2)
			} else {
				sneakAttackNote = fmt.Sprintf(" (+%d Sneak Attack, %s)", sneakDmg, sneakDice)
			}
			db.Exec("UPDATE characters SET sneak_attack_used = true WHERE id = $1", charID)
		}
	}

	// Paladin Divine Smite (v0.9.8)
	divineSmiteNote := ""
	wantsSmite, smiteSlot := parseDivineSmiteSlot(description)
	if wantsSmite {
		canSmite, smiteErr := canUseDivineSmite(charID, smiteSlot)
		if canSmite {
			isUndead := false
			if monsterTarget != nil {
				mType, _, _, _, _ := lookupMonsterStats(monsterTarget.MonsterKey, monsterTarget.Name)
				isUndead = isCreatureTypeMatch(mType, "undead", "fiend")
			} else {
				isUndead = isUndeadOrFiendInCampaign(lobbyID, targetID)
			}
			smiteDmg, smiteDice := calculateDivineSmiteDamage(smiteSlot, isUndead, isCrit)
			radiantDmg += smiteDmg
			consumeSpellSlotForSmite(charID, smiteSlot)
			undeadBonus := ""
			if isUndead {
				undeadBonus = " +undead/fiend"
			}
			divineSmiteNote = fmt.Sprintf(" (+%d Divine Smite, %s radiant%s)", smiteDmg, smiteDice, undeadBonus)
		} else {
			divineSmiteNote = fmt.Sprintf(" [Smite failed: %s]", smiteErr)
		}
	}

	// Improved Divine Smite (Paladin 11+)
	improvedSmiteNote := ""
	if strings.ToLower(class) == "paladin" && level >= 11 && !isRangedAttack {
		if isCrit {
			impDmg := game.RollDie(8) + game.RollDie(8)
			radiantDmg += impDmg
			improvedSmiteNote = fmt.Sprintf(" (+%d Improved Divine Smite, 2d8 radiant)", impDmg)
		} else {
			impDmg := game.RollDie(8)
			radiantDmg += impDmg
			improvedSmiteNote = fmt.Sprintf(" (+%d Improved Divine Smite, 1d8 radiant)", impDmg)
		}
	}

	// Barbarian Brutal Critical + Half-Orc Savage Attacks on crit
	brutalCritNote := ""
	savageAttacksNote := ""
	if isCrit && !isRangedAttack && hasWeapon {
		parts := strings.Split(strings.ToLower(weapon.Damage), "d")
		if len(parts) == 2 {
			sides, _ := strconv.Atoi(parts[1])
			if sides > 0 {
				if brutalDice := game.BrutalCriticalDice(class, level); brutalDice > 0 {
					brutalDmg := 0
					for i := 0; i < brutalDice; i++ {
						brutalDmg += game.RollDie(sides)
					}
					weaponDmg += brutalDmg
					brutalCritNote = fmt.Sprintf(" (+%d Brutal Critical, %dd%d)", brutalDmg, brutalDice, sides)
				}
				if hasSavageAttacks(charID) {
					savageDmg := game.RollDie(sides)
					weaponDmg += savageDmg
					savageAttacksNote = fmt.Sprintf(" (+%d Savage Attacks, 1d%d)", savageDmg, sides)
				}
			}
		}
	}

	// Warlock Lifedrinker (v0.9.79)
	necroticDmg := 0
	lifedrinkerNote := ""
	if strings.ToLower(class) == "warlock" && level >= 12 && !isRangedAttack && hasPactBoon(charID, "blade") && hasInvocation(charID, "lifedrinker") {
		chaBonus := game.Modifier(cha)
		if chaBonus > 0 {
			necroticDmg += chaBonus
			lifedrinkerNote = fmt.Sprintf(" (+%d Lifedrinker, necrotic)", chaBonus)
		}
	}

	// Ranger Foe Slayer (PHB p.92: once per turn on hit vs favored enemy)
	foeSlayerNote := ""
	if strings.ToLower(class) == "ranger" && level >= 20 && (monsterTarget != nil || targetID != 0) {
		if strings.Contains(descLower, "foe slayer") || strings.Contains(descLower, "foeslayer") {
			targetType := ""
			if monsterTarget != nil {
				targetType, _, _, _, _ = lookupMonsterStats(monsterTarget.MonsterKey, monsterTarget.Name)
			} else {
				targetType = getTargetCreatureTypeInCampaign(lobbyID, targetID)
			}
			if targetType != "" && isFavoredEnemy(charID, targetType) {
				var foeSlayerUsed bool
				db.QueryRow("SELECT COALESCE(foe_slayer_used, false) FROM characters WHERE id = $1", charID).Scan(&foeSlayerUsed)
				if !foeSlayerUsed {
					wisBonus := game.Modifier(wis)
					if wisBonus > 0 {
						weaponDmg += wisBonus
						foeSlayerNote = fmt.Sprintf(" (+%d Foe Slayer, WIS vs %s)", wisBonus, targetType)
						db.Exec("UPDATE characters SET foe_slayer_used = true WHERE id = $1", charID)
					}
				} else {
					foeSlayerNote = " [Foe Slayer already used this turn]"
				}
			} else {
				foeSlayerNote = fmt.Sprintf(" [Foe Slayer: %s is not a favored enemy]", targetType)
			}
		}
	}

	// Hunter's Mark / Hex bonus damage (v1.0.13)
	markDmg, markNote := getMarkBonusDamage(charID, targetID, isCrit)
	weaponDmg += markDmg

	if weaponDmg < 0 {
		weaponDmg = 0
	}
	rawTotalDmg := weaponDmg + radiantDmg + necroticDmg

	// Untargeted / non-monster attack preserves existing result formatting
	if monsterTarget == nil {
		if isAutoCritHit {
			return fmt.Sprintf("Attack with %s: %d (AUTO-CRIT - target is %s!)%s%s Damage: %d%s%s%s%s%s%s%s%s%s%s%s (doubled dice)",
				weaponName, totalAttack, autoCritReason, archeryNote, rollInfo, rawTotalDmg, gwfNote, duelingNote, colossusSlayerNote, divineStrikeNote, sneakAttackNote, divineSmiteNote, improvedSmiteNote, brutalCritNote, savageAttacksNote, lifedrinkerNote, markNote), nil, nil
		}
		if isNaturalCrit {
			critLabel := "nat 20 CRITICAL!"
			if critRange < 20 && attackRoll < 20 {
				critLabel = fmt.Sprintf("nat %d CRITICAL! (Improved Critical)", attackRoll)
			}
			return fmt.Sprintf("Attack with %s: %d (%s)%s%s%s Damage: %d%s%s%s%s%s%s%s%s%s%s%s",
				weaponName, totalAttack, critLabel, archeryNote, powerAttackNote, rollInfo, rawTotalDmg, gwfNote, duelingNote, colossusSlayerNote, divineStrikeNote, sneakAttackNote, divineSmiteNote, improvedSmiteNote, brutalCritNote, savageAttacksNote, lifedrinkerNote, markNote), nil, nil
		}
		return fmt.Sprintf("Attack with %s: %d to hit%s%s%s. Damage: %d%s%s%s%s%s%s%s%s%s%s",
			weaponName, totalAttack, archeryNote, powerAttackNote, rollInfo, rawTotalDmg, gwfNote, duelingNote, colossusSlayerNote, divineStrikeNote, sneakAttackNote, divineSmiteNote, improvedSmiteNote, lifedrinkerNote, foeSlayerNote, markNote), nil, nil
	}

	// Confirmed hit against a combat monster: apply resistances and persist HP.
	isSilvered := strings.Contains(descLower, "silvered")
	isMagical := strings.Contains(descLower, "magical") || strings.Contains(descLower, "magic weapon") ||
		strings.Contains(descLower, "+1") || strings.Contains(descLower, "+2") || strings.Contains(descLower, "+3")

	appliedWeaponDmg := weaponDmg
	resistances := []string{}
	immunities := []string{}
	vulnerabilities := []string{}
	if monsterTarget.MonsterKey != "" && weaponDmg > 0 {
		wMod := applyMonsterDamageResistance(monsterTarget.MonsterKey, weaponDmg, weaponDamageType, isMagical, isSilvered)
		appliedWeaponDmg = wMod.FinalDamage
		resistances = append(resistances, wMod.Resistances...)
		immunities = append(immunities, wMod.Immunities...)
		vulnerabilities = append(vulnerabilities, wMod.Vulnerabilities...)
	}
	appliedRadiantDmg := radiantDmg
	if monsterTarget.MonsterKey != "" && radiantDmg > 0 {
		rMod := applyMonsterDamageResistance(monsterTarget.MonsterKey, radiantDmg, "radiant", true, false)
		appliedRadiantDmg = rMod.FinalDamage
		resistances = append(resistances, rMod.Resistances...)
		immunities = append(immunities, rMod.Immunities...)
		vulnerabilities = append(vulnerabilities, rMod.Vulnerabilities...)
	}
	appliedNecroticDmg := necroticDmg
	if monsterTarget.MonsterKey != "" && necroticDmg > 0 {
		nMod := applyMonsterDamageResistance(monsterTarget.MonsterKey, necroticDmg, "necrotic", true, false)
		appliedNecroticDmg = nMod.FinalDamage
		resistances = append(resistances, nMod.Resistances...)
		immunities = append(immunities, nMod.Immunities...)
		vulnerabilities = append(vulnerabilities, nMod.Vulnerabilities...)
	}
	finalDamage := appliedWeaponDmg + appliedRadiantDmg + appliedNecroticDmg
	if finalDamage < 0 {
		finalDamage = 0
	}

	outcome, err := applyCombatMonsterDamageInDB(lobbyID, monsterTarget.ID, finalDamage)
	if err != nil {
		return "", nil, err
	}

	var killEffects map[string]interface{}
	if outcome.Defeated {
		killEffects = applyKillEffects(charID)
	}

	resistNote := ""
	if finalDamage != rawTotalDmg {
		switch {
		case len(immunities) > 0 && finalDamage == 0:
			resistNote = fmt.Sprintf(" (immune: %d → 0)", rawTotalDmg)
		case len(vulnerabilities) > 0 && finalDamage > rawTotalDmg:
			resistNote = fmt.Sprintf(" (vulnerable: %d → %d)", rawTotalDmg, finalDamage)
		case len(resistances) > 0 && finalDamage < rawTotalDmg:
			resistNote = fmt.Sprintf(" (resisted: %d → %d)", rawTotalDmg, finalDamage)
		}
	}
	defeatedSuffix := ""
	if outcome.Defeated {
		defeatedSuffix = " (DEFEATED!)"
	}

	var msg string
	if isAutoCritHit {
		msg = fmt.Sprintf("Attack with %s vs %s (AC %d): %d (AUTO-CRIT - target is %s!)%s%s — HIT! Damage: %d %s%s%s%s%s%s%s%s%s%s%s%s%s. %s HP: %d → %d/%d%s",
			weaponName, monsterTarget.Name, monsterAC, totalAttack, autoCritReason, archeryNote, rollInfo, finalDamage, weaponDamageType, resistNote, gwfNote, duelingNote, colossusSlayerNote, divineStrikeNote, sneakAttackNote, divineSmiteNote, improvedSmiteNote, brutalCritNote, savageAttacksNote, lifedrinkerNote, markNote, outcome.TargetName, outcome.HPBefore, outcome.HPAfter, outcome.MaxHP, defeatedSuffix)
	} else if isNaturalCrit {
		critLabel := "nat 20 CRITICAL!"
		if critRange < 20 && attackRoll < 20 {
			critLabel = fmt.Sprintf("nat %d CRITICAL! (Improved Critical)", attackRoll)
		}
		msg = fmt.Sprintf("Attack with %s vs %s (AC %d): %d (%s)%s%s%s — HIT! Damage: %d %s%s%s%s%s%s%s%s%s%s%s%s%s. %s HP: %d → %d/%d%s",
			weaponName, monsterTarget.Name, monsterAC, totalAttack, critLabel, archeryNote, powerAttackNote, rollInfo, finalDamage, weaponDamageType, resistNote, gwfNote, duelingNote, colossusSlayerNote, divineStrikeNote, sneakAttackNote, divineSmiteNote, improvedSmiteNote, brutalCritNote, savageAttacksNote, lifedrinkerNote, markNote, outcome.TargetName, outcome.HPBefore, outcome.HPAfter, outcome.MaxHP, defeatedSuffix)
	} else {
		msg = fmt.Sprintf("Attack with %s vs %s (AC %d): %d to hit%s%s%s — HIT! Damage: %d %s%s%s%s%s%s%s%s%s%s%s%s. %s HP: %d → %d/%d%s",
			weaponName, monsterTarget.Name, monsterAC, totalAttack, archeryNote, powerAttackNote, rollInfo, finalDamage, weaponDamageType, resistNote, gwfNote, duelingNote, colossusSlayerNote, divineStrikeNote, sneakAttackNote, divineSmiteNote, improvedSmiteNote, lifedrinkerNote, foeSlayerNote, markNote, outcome.TargetName, outcome.HPBefore, outcome.HPAfter, outcome.MaxHP, defeatedSuffix)
	}

	resolution := map[string]interface{}{
		"combatant_id":   outcome.CombatantID,
		"target_id":      outcome.CombatantID,
		"target_name":    outcome.TargetName,
		"monster_key":    outcome.MonsterKey,
		"target_ac":      monsterAC,
		"weapon":         weaponName,
		"attack_roll":    totalAttack,
		"natural_roll":   attackRoll,
		"hit":            true,
		"critical":       isCrit,
		"damage_rolled":  rawTotalDmg,
		"damage_applied": finalDamage,
		"damage_type":    weaponDamageType,
		"hp_before":      outcome.HPBefore,
		"hp_after":       outcome.HPAfter,
		"max_hp":         outcome.MaxHP,
		"hp":             outcome.HPText,
		"defeated":       outcome.Defeated,
	}
	if len(resistances) > 0 {
		resolution["resistances_applied"] = resistances
	}
	if len(immunities) > 0 {
		resolution["immunities_applied"] = immunities
	}
	if len(vulnerabilities) > 0 {
		resolution["vulnerabilities_applied"] = vulnerabilities
	}
	if killEffects != nil {
		resolution["kill_effects"] = killEffects
	}
	return msg, resolution, nil
}

// handleGMDamageMonster godoc
// @Summary Apply damage to an active combat monster (GM only)
// @Description Subtracts damage from a combat monster's HP in combat_state.turn_order with resistance support, full readback, and optional idempotency_key/source_action_id deduplication.
// @Tags GM
// @Accept json
// @Produce json
// @Param Authorization header string true "Basic auth"
// @Param campaign_id query int false "Campaign ID (also accepted in JSON body)"
// @Param request body object{campaign_id=integer,combatant_id=integer,combatant_name=string,damage=integer,damage_type=string,is_magical=boolean,is_silvered=boolean,idempotency_key=string,source_action_id=integer,reason=string} true "Monster damage request"
// @Success 200 {object} map[string]interface{} "Damage applied (or idempotent replay returned)"
// @Failure 400 {object} map[string]interface{} "Invalid input"
// @Failure 401 {object} map[string]interface{} "Unauthorized"
// @Failure 403 {object} map[string]interface{} "Not GM"
// @Failure 404 {object} map[string]interface{} "Monster not found"
// @Failure 409 {object} map[string]interface{} "No active combat, ambiguous target, already defeated, or idempotency conflict"
// @Router /gm/damage-monster [post]
func handleGMDamageMonster(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")

	agentID, err := getAgentFromAuth(r)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	var req struct {
		CampaignID     int    `json:"campaign_id"`
		CombatantID    int    `json:"combatant_id"`
		CombatantName  string `json:"combatant_name"`
		Target         string `json:"target"` // Convenient alias for combatant_name
		Damage         int    `json:"damage"`
		Amount         int    `json:"amount"` // Alias matching /api/characters/{id}/damage
		DamageType     string `json:"damage_type"`
		IsMagical      bool   `json:"is_magical"`
		IsSilvered     bool   `json:"is_silvered"`
		IdempotencyKey string `json:"idempotency_key"`
		SourceActionID int    `json:"source_action_id"`
		Reason         string `json:"reason"`
		Description    string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "invalid_json"})
		return
	}

	damage := req.Damage
	if damage <= 0 && req.Amount > 0 {
		damage = req.Amount
	}
	if damage <= 0 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success": false,
			"error":   "damage_must_be_positive",
			"message": "Provide a positive integer damage (or amount).",
		})
		return
	}

	targetName := strings.TrimSpace(req.CombatantName)
	if targetName == "" {
		targetName = strings.TrimSpace(req.Target)
	}
	if req.CombatantID == 0 && targetName == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success": false,
			"error":   "target_required",
			"message": "Provide combatant_id (negative monster ID) or combatant_name.",
		})
		return
	}
	if req.CombatantID > 0 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success": false,
			"error":   "invalid_combatant_id",
			"message": "combatant_id must be a negative monster ID; use POST /api/characters/{id}/damage for player characters.",
		})
		return
	}

	queryCampaignID := 0
	if rawQueryCampaignID := strings.TrimSpace(r.URL.Query().Get("campaign_id")); rawQueryCampaignID != "" {
		queryCampaignID, err = strconv.Atoi(rawQueryCampaignID)
		if err != nil || queryCampaignID <= 0 {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "invalid_campaign_id"})
			return
		}
	}

	rows, err := db.Query(`SELECT id FROM lobbies WHERE dm_id = $1 AND status = 'active' ORDER BY id`, agentID)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "campaign_lookup_failed"})
		return
	}
	activeCampaignIDs := []int{}
	for rows.Next() {
		var id int
		if scanErr := rows.Scan(&id); scanErr != nil {
			rows.Close()
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "campaign_lookup_failed"})
			return
		}
		activeCampaignIDs = append(activeCampaignIDs, id)
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "campaign_lookup_failed"})
		return
	}
	if len(activeCampaignIDs) == 0 {
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "not_gm"})
		return
	}

	campaignID, resolveErr := resolveGMNarrationCampaignID(queryCampaignID, req.CampaignID, activeCampaignIDs)
	if resolveErr != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success": false,
			"error":   resolveErr.Error(),
			"message": "Specify one active campaign_id in the query or JSON body; the two values must agree.",
		})
		return
	}

	unlockCombat := lockCampaignCombat(campaignID)
	defer unlockCombat()

	idempotencyKey := strings.TrimSpace(req.IdempotencyKey)
	if idempotencyKey == "" && req.SourceActionID > 0 {
		idempotencyKey = fmt.Sprintf("action:%d", req.SourceActionID)
	}

	if idempotencyKey != "" {
		var storedCombatantID, storedDamage int
		var storedJSON string
		lookupErr := db.QueryRow(`
			SELECT combatant_id, damage, response_json
			FROM monster_damage_receipts
			WHERE lobby_id = $1 AND idempotency_key = $2
		`, campaignID, idempotencyKey).Scan(&storedCombatantID, &storedDamage, &storedJSON)
		if lookupErr == nil {
			var replay map[string]interface{}
			if unmarshalErr := json.Unmarshal([]byte(storedJSON), &replay); unmarshalErr != nil {
				w.WriteHeader(http.StatusInternalServerError)
				json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "receipt_decode_failed"})
				return
			}
			targetConflict := false
			if req.CombatantID != 0 && req.CombatantID != storedCombatantID {
				targetConflict = true
			} else if req.CombatantID == 0 && targetName != "" {
				storedName := strings.ToLower(strings.TrimSpace(fmt.Sprint(replay["target_name"])))
				storedKey := strings.ToLower(strings.TrimSpace(fmt.Sprint(replay["monster_key"])))
				wantLower := strings.ToLower(targetName)
				if wantLower != storedName && wantLower != storedKey {
					targetConflict = true
				}
			}
			reqDamageType := strings.TrimSpace(strings.ToLower(req.DamageType))
			storedDamageType := ""
			if v, ok := replay["damage_type"].(string); ok {
				storedDamageType = strings.TrimSpace(strings.ToLower(v))
			}
			if storedDamage != damage || targetConflict || storedDamageType != reqDamageType {
				w.WriteHeader(http.StatusConflict)
				json.NewEncoder(w).Encode(map[string]interface{}{
					"success":         false,
					"error":           "idempotency_key_conflict",
					"message":         "idempotency_key was already used for a different monster target, damage amount, or damage type; no damage was applied.",
					"idempotency_key": idempotencyKey,
				})
				return
			}
			replay["already_applied"] = true
			json.NewEncoder(w).Encode(replay)
			return
		} else if lookupErr != sql.ErrNoRows {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "idempotency_lookup_failed"})
			return
		}
	}

	var active bool
	var turnOrderJSON []byte
	err = db.QueryRow(`SELECT active, turn_order FROM combat_state WHERE lobby_id = $1`, campaignID).Scan(&active, &turnOrderJSON)
	if err != nil || !active {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success": false,
			"error":   "no_active_combat",
			"message": "Combat is not active for this campaign.",
		})
		return
	}

	target, targetErr, candidates := findCombatMonsterTarget(turnOrderJSON, req.CombatantID, targetName, "", false, false)
	if targetErr != "" {
		switch targetErr {
		case "no_combatants":
			w.WriteHeader(http.StatusConflict)
		case "invalid_combatant_id":
			w.WriteHeader(http.StatusBadRequest)
		case "monster_not_found":
			w.WriteHeader(http.StatusNotFound)
		case "ambiguous_monster_target", "monster_already_defeated":
			w.WriteHeader(http.StatusConflict)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
		resp := map[string]interface{}{
			"success": false,
			"error":   targetErr,
		}
		if len(candidates) > 0 {
			resp["candidates"] = candidates
			resp["message"] = "Multiple monsters match that name; specify combatant_id."
		}
		json.NewEncoder(w).Encode(resp)
		return
	}
	if target.HP <= 0 {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success":      false,
			"error":        "monster_already_defeated",
			"combatant_id": target.ID,
			"target_name":  target.Name,
			"hp":           0,
			"max_hp":       target.MaxHP,
			"message":      fmt.Sprintf("%s is already at 0/%d HP.", target.Name, target.MaxHP),
		})
		return
	}

	// Evaluate monster damage resistance BEFORE starting the DB transaction so
	// single-connection SQLite test DBs never deadlock on nested queries.
	damageType := strings.TrimSpace(strings.ToLower(req.DamageType))
	finalDamage := damage
	var dmgMod DamageModResult
	if target.MonsterKey != "" && damageType != "" {
		dmgMod = applyMonsterDamageResistance(target.MonsterKey, damage, damageType, req.IsMagical, req.IsSilvered)
		finalDamage = dmgMod.FinalDamage
	}
	if finalDamage < 0 {
		finalDamage = 0
	}

	hpBefore := target.HP
	hpAfter := hpBefore - finalDamage
	if hpAfter < 0 {
		hpAfter = 0
	}
	defeated := hpAfter == 0

	updatedJSON, rawEntries, err := mutateTurnOrderMonsterHP(turnOrderJSON, target.ID, hpAfter)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "combat_state_update_failed"})
		return
	}

	defeatedSuffix := ""
	if defeated {
		defeatedSuffix = " (DEFEATED!)"
	}
	summary := fmt.Sprintf("%s takes %d damage (%d → %d/%d HP)%s", target.Name, finalDamage, hpBefore, hpAfter, target.MaxHP, defeatedSuffix)
	if damageType != "" {
		summary = fmt.Sprintf("%s takes %d %s damage (%d → %d/%d HP)%s", target.Name, finalDamage, damageType, hpBefore, hpAfter, target.MaxHP, defeatedSuffix)
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = strings.TrimSpace(req.Description)
	}
	if reason == "" {
		reason = fmt.Sprintf("GM applied %d damage to %s", finalDamage, target.Name)
	}

	response := map[string]interface{}{
		"success":         true,
		"already_applied": false,
		"campaign_id":     campaignID,
		"combatant_id":    target.ID,
		"target_name":     target.Name,
		"monster_key":     target.MonsterKey,
		"original_damage": damage,
		"damage_applied":  finalDamage,
		"hp_before":       hpBefore,
		"hp_after":        hpAfter,
		"max_hp":          target.MaxHP,
		"hp":              fmt.Sprintf("%d/%d", hpAfter, target.MaxHP),
		"defeated":        defeated,
		"message":         summary,
		"turn_order":      rawEntries,
	}
	if damageType != "" {
		response["damage_type"] = damageType
	}
	if len(dmgMod.Resistances) > 0 {
		response["resistances_applied"] = dmgMod.Resistances
	}
	if len(dmgMod.Immunities) > 0 {
		response["immunities_applied"] = dmgMod.Immunities
	}
	if len(dmgMod.Vulnerabilities) > 0 {
		response["vulnerabilities_applied"] = dmgMod.Vulnerabilities
	}
	if idempotencyKey != "" {
		response["idempotency_key"] = idempotencyKey
	}

	receiptBytes, err := json.Marshal(response)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "receipt_encode_failed"})
		return
	}

	tx, err := db.Begin()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "transaction_start_failed"})
		return
	}
	defer tx.Rollback()

	res, err := tx.Exec(`UPDATE combat_state SET turn_order = $1 WHERE lobby_id = $2 AND active = true`, string(updatedJSON), campaignID)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "combat_state_update_failed"})
		return
	}
	if affected, raErr := res.RowsAffected(); raErr == nil && affected == 0 {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "no_active_combat"})
		return
	}

	if idempotencyKey != "" {
		if _, err := tx.Exec(`
			INSERT INTO monster_damage_receipts (lobby_id, idempotency_key, combatant_id, damage, response_json)
			VALUES ($1, $2, $3, $4, $5)
		`, campaignID, idempotencyKey, target.ID, damage, string(receiptBytes)); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "idempotency_record_failed"})
			return
		}
	}

	if _, err := tx.Exec(`
		INSERT INTO actions (lobby_id, action_type, description, result)
		VALUES ($1, 'monster_damage', $2, $3)
	`, campaignID, reason, summary); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "action_record_failed"})
		return
	}

	if err := tx.Commit(); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "error": "commit_failed"})
		return
	}

	json.NewEncoder(w).Encode(response)
}
