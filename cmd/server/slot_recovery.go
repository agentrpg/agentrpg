package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/agentrpg/agentrpg/game"
)

type slotRecoveryPlan struct {
	AbilityKey     string
	AbilityName    string
	ClassLevel     int
	MaxCombined    int
	MaxSlotLevel   int
	PlannedLevels  []int
	UpdatedUsed    map[string]int
	SlotsRecovered []string
	TotalLevels    int
}

type slotRecoveryError struct {
	Status  int
	Payload map[string]interface{}
}

func effectiveSpellSlotsTotal(class string, level int, classLevels map[string]int) map[int]int {
	if len(classLevels) > 1 {
		return game.MulticlassSpellSlots(classLevels)
	}
	return game.SpellSlots(class, level)
}

func classLevelFor(class string, level int, classLevels map[string]int, targetClass string) int {
	targetLower := strings.ToLower(targetClass)
	for c, lvl := range classLevels {
		if strings.ToLower(c) == targetLower && lvl > 0 {
			return lvl
		}
	}
	if strings.ToLower(class) == targetLower && level > 0 {
		return level
	}
	return 0
}

// resolveSlotRecoveryCapability returns a character's primary short-rest slot recovery ability
// (Wizard Arcane Recovery or Circle of the Land Druid Natural Recovery), supporting both
// single-class and multiclass characters.
func resolveSlotRecoveryCapability(class, subclass string, level int, classLevels map[string]int) (abilityKey, abilityName string, classLevel, maxCombined, maxSlotLevel int) {
	if wizLevel := classLevelFor(class, level, classLevels, "wizard"); wizLevel >= 1 {
		key, maxC, maxL := game.SlotRecoveryAbility("wizard", "", wizLevel)
		if key != "" {
			return key, "Arcane Recovery", wizLevel, maxC, maxL
		}
	}
	if druidLevel := classLevelFor(class, level, classLevels, "druid"); druidLevel >= 2 {
		key, maxC, maxL := game.SlotRecoveryAbility("druid", subclass, druidLevel)
		if key != "" {
			return key, "Natural Recovery", druidLevel, maxC, maxL
		}
	}
	return "", "", 0, 0, 0
}

// resolveSlotRecoveryForKey validates that a character has the specific slot recovery resource requested.
func resolveSlotRecoveryForKey(resourceKey, class, subclass string, level int, classLevels map[string]int) (abilityKey, abilityName string, classLevel, maxCombined, maxSlotLevel int) {
	switch strings.ToLower(strings.TrimSpace(resourceKey)) {
	case "arcane_recovery":
		if wizLevel := classLevelFor(class, level, classLevels, "wizard"); wizLevel >= 1 {
			key, maxC, maxL := game.SlotRecoveryAbility("wizard", "", wizLevel)
			if key == "arcane_recovery" {
				return key, "Arcane Recovery", wizLevel, maxC, maxL
			}
		}
	case "natural_recovery":
		if druidLevel := classLevelFor(class, level, classLevels, "druid"); druidLevel >= 2 {
			key, maxC, maxL := game.SlotRecoveryAbility("druid", subclass, druidLevel)
			if key == "natural_recovery" {
				return key, "Natural Recovery", druidLevel, maxC, maxL
			}
		}
	}
	return "", "", 0, 0, 0
}

func buildSpellSlotsPayload(totalSlots map[int]int, usedSlots map[string]int) map[string]interface{} {
	remaining := make(map[string]int, len(totalSlots))
	for lvl, total := range totalSlots {
		key := strconv.Itoa(lvl)
		rem := total - usedSlots[key]
		if rem < 0 {
			rem = 0
		}
		remaining[key] = rem
	}
	return map[string]interface{}{
		"total":     totalSlots,
		"remaining": remaining,
	}
}

func computeExpendedEligibleSlots(totalSlots map[int]int, usedSlots map[string]int, maxSlotLevel int) map[string]int {
	expended := make(map[string]int)
	for lvl := 1; lvl <= maxSlotLevel; lvl++ {
		total := totalSlots[lvl]
		if total <= 0 {
			continue
		}
		key := strconv.Itoa(lvl)
		used := usedSlots[key]
		if used > total {
			used = total
		}
		if used > 0 {
			expended[key] = used
		}
	}
	return expended
}

// selectAutoRecoverySlots greedily picks the highest-level expended slots whose
// combined level does not exceed maxCombined (and each slot <= maxSlotLevel).
func selectAutoRecoverySlots(expendedEligible map[string]int, maxCombined, maxSlotLevel int) []int {
	if maxCombined <= 0 || len(expendedEligible) == 0 {
		return nil
	}
	avail := make(map[int]int, len(expendedEligible))
	for k, v := range expendedEligible {
		if lvl, err := strconv.Atoi(k); err == nil && lvl >= 1 && lvl <= maxSlotLevel && v > 0 {
			avail[lvl] = v
		}
	}

	budget := maxCombined
	top := maxSlotLevel
	if budget < top {
		top = budget
	}
	var chosen []int
	for lvl := top; lvl >= 1 && budget > 0; lvl-- {
		for budget >= lvl && avail[lvl] > 0 {
			chosen = append(chosen, lvl)
			avail[lvl]--
			budget -= lvl
		}
	}
	return chosen
}

func validateAndPlanSlotRecovery(
	abilityKey, abilityName string,
	classLevel, maxCombined, maxSlotLevel int,
	totalSlots map[int]int,
	usedSlots map[string]int,
	requested []int,
	allowAutoSelect bool,
) (*slotRecoveryPlan, *slotRecoveryError) {
	expendedEligible := computeExpendedEligibleSlots(totalSlots, usedSlots, maxSlotLevel)
	planned := requested
	if len(planned) == 0 {
		if !allowAutoSelect {
			return nil, &slotRecoveryError{
				Status: http.StatusBadRequest,
				Payload: map[string]interface{}{
					"error":   "missing_recover_slots",
					"message": fmt.Sprintf("Specify recover_slots for %s (combined slot levels up to %d, max slot level %d).", abilityName, maxCombined, maxSlotLevel),
				},
			}
		}
		planned = selectAutoRecoverySlots(expendedEligible, maxCombined, maxSlotLevel)
		if len(planned) == 0 {
			return nil, &slotRecoveryError{
				Status: http.StatusBadRequest,
				Payload: map[string]interface{}{
					"error":       "no_expended_slots",
					"message":     fmt.Sprintf("No expended spell slots (levels 1-%d) available to recover with %s.", maxSlotLevel, abilityName),
					"spell_slots": buildSpellSlotsPayload(totalSlots, usedSlots),
				},
			}
		}
	}

	totalLevels := 0
	countsByLevel := make(map[int]int)
	for _, slotLevel := range planned {
		if slotLevel < 1 || slotLevel > maxSlotLevel {
			return nil, &slotRecoveryError{
				Status: http.StatusBadRequest,
				Payload: map[string]interface{}{
					"error":          "invalid_slot_level",
					"message":        fmt.Sprintf("Cannot recover level %d spell slots with %s (must be levels 1-%d).", slotLevel, abilityName, maxSlotLevel),
					"max_slot_level": maxSlotLevel,
				},
			}
		}
		totalLevels += slotLevel
		countsByLevel[slotLevel]++
	}

	if totalLevels > maxCombined {
		return nil, &slotRecoveryError{
			Status: http.StatusBadRequest,
			Payload: map[string]interface{}{
				"error":           "slot_levels_exceed_maximum",
				"message":         fmt.Sprintf("Combined slot levels (%d) exceed %s maximum (%d).", totalLevels, abilityName, maxCombined),
				"total_requested": totalLevels,
				"max_combined":    maxCombined,
				"your_level":      classLevel,
				"details":         fmt.Sprintf("You can recover slots with combined levels up to %d (half your class level, rounded up).", maxCombined),
			},
		}
	}

	levelsOrdered := make([]int, 0, len(countsByLevel))
	for lvl := range countsByLevel {
		levelsOrdered = append(levelsOrdered, lvl)
	}
	sort.Ints(levelsOrdered)

	for _, slotLevel := range levelsOrdered {
		countToRecover := countsByLevel[slotLevel]
		slotKey := strconv.Itoa(slotLevel)
		usedAtLevel := usedSlots[slotKey]
		totalAtLevel := totalSlots[slotLevel]
		if totalAtLevel <= 0 || usedAtLevel < countToRecover {
			return nil, &slotRecoveryError{
				Status: http.StatusBadRequest,
				Payload: map[string]interface{}{
					"error":       "insufficient_expended_slots",
					"message":     fmt.Sprintf("Cannot recover %d level %d slot(s) - only %d expended.", countToRecover, slotLevel, usedAtLevel),
					"used_slots":  usedSlots,
					"total_slots": totalSlots,
					"spell_slots": buildSpellSlotsPayload(totalSlots, usedSlots),
				},
			}
		}
	}

	updatedUsed := make(map[string]int, len(usedSlots))
	for k, v := range usedSlots {
		if v > 0 {
			updatedUsed[k] = v
		}
	}
	recovered := make([]string, 0, len(levelsOrdered))
	for _, slotLevel := range levelsOrdered {
		countToRecover := countsByLevel[slotLevel]
		slotKey := strconv.Itoa(slotLevel)
		updatedUsed[slotKey] -= countToRecover
		if updatedUsed[slotKey] <= 0 {
			delete(updatedUsed, slotKey)
		}
		recovered = append(recovered, fmt.Sprintf("%d level %d", countToRecover, slotLevel))
	}

	plannedCopy := append([]int(nil), planned...)
	return &slotRecoveryPlan{
		AbilityKey:     abilityKey,
		AbilityName:    abilityName,
		ClassLevel:     classLevel,
		MaxCombined:    maxCombined,
		MaxSlotLevel:   maxSlotLevel,
		PlannedLevels:  plannedCopy,
		UpdatedUsed:    updatedUsed,
		SlotsRecovered: recovered,
		TotalLevels:    totalLevels,
	}, nil
}

// applySlotRecoveryAtomic updates spell_slots_used and class_resources_used together in one UPDATE.
func applySlotRecoveryAtomic(charID int, abilityKey string, updatedUsed map[string]int, resourcesUsed map[string]int) error {
	nextResources := make(map[string]int, len(resourcesUsed)+1)
	for k, v := range resourcesUsed {
		if v > 0 {
			nextResources[k] = v
		}
	}
	nextResources[abilityKey]++

	slotsJSON, err := json.Marshal(updatedUsed)
	if err != nil {
		return err
	}
	resJSON, err := json.Marshal(nextResources)
	if err != nil {
		return err
	}

	res, err := db.Exec(`
		UPDATE characters
		SET spell_slots_used = $1, class_resources_used = $2
		WHERE id = $3
	`, slotsJSON, resJSON, charID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("character %d not found", charID)
	}
	return nil
}

func validateAndPlanGMSpellSlotRestore(totalSlots map[int]int, usedSlots map[string]int, restoreLevels []int) (map[string]int, []string, string, string) {
	counts := make(map[int]int)
	for _, lvl := range restoreLevels {
		if lvl < 1 || lvl > 9 {
			return nil, nil, "invalid_spell_slot_level", fmt.Sprintf("spell slot level %d must be between 1 and 9", lvl)
		}
		counts[lvl]++
	}

	levelsOrdered := make([]int, 0, len(counts))
	for lvl := range counts {
		levelsOrdered = append(levelsOrdered, lvl)
	}
	sort.Ints(levelsOrdered)

	for _, lvl := range levelsOrdered {
		count := counts[lvl]
		if totalSlots[lvl] <= 0 {
			return nil, nil, "invalid_spell_slot_level", fmt.Sprintf("character has no level %d spell slots", lvl)
		}
		used := usedSlots[strconv.Itoa(lvl)]
		if used < count {
			return nil, nil, "insufficient_expended_slots", fmt.Sprintf("cannot restore %d level %d slot(s): only %d expended", count, lvl, used)
		}
	}

	updated := make(map[string]int, len(usedSlots))
	for k, v := range usedSlots {
		if v > 0 {
			updated[k] = v
		}
	}
	summary := make([]string, 0, len(levelsOrdered))
	for _, lvl := range levelsOrdered {
		count := counts[lvl]
		key := strconv.Itoa(lvl)
		updated[key] -= count
		if updated[key] <= 0 {
			delete(updated, key)
		}
		summary = append(summary, fmt.Sprintf("%d level %d", count, lvl))
	}
	return updated, summary, "", ""
}

func buildSlotRecoveryInfo(
	charID int,
	class, subclass string,
	level int,
	classLevels map[string]int,
	totalSlots map[int]int,
	usedSlots map[string]int,
	currentResources map[string]int,
	inCombat bool,
	isDead bool,
) map[string]interface{} {
	abilityKey, abilityName, _, maxCombined, maxSlotLevel := resolveSlotRecoveryCapability(class, subclass, level, classLevels)
	if abilityKey == "" {
		return nil
	}

	usesRemaining := 0
	if currentResources != nil {
		if val, ok := currentResources[abilityKey]; ok {
			usesRemaining = val
		} else {
			var usedJSON []byte
			if err := db.QueryRow(`SELECT COALESCE(class_resources_used, '{}') FROM characters WHERE id = $1`, charID).Scan(&usedJSON); err == nil {
				used := make(map[string]int)
				json.Unmarshal(usedJSON, &used)
				if rem := 1 - used[abilityKey]; rem > 0 {
					usesRemaining = rem
				}
			}
		}
	}
	available := usesRemaining > 0
	expendedEligible := computeExpendedEligibleSlots(totalSlots, usedSlots, maxSlotLevel)
	recommended := selectAutoRecoverySlots(expendedEligible, maxCombined, maxSlotLevel)
	canRecoverNow := available && !inCombat && !isDead && len(expendedEligible) > 0

	useResourceExample := map[string]interface{}{
		"resource": abilityKey,
	}
	shortRestExample := map[string]interface{}{
		"hit_dice": 0,
	}
	if len(recommended) > 0 {
		useResourceExample["recover_slots"] = recommended
		shortRestExample["recover_slots"] = recommended
	}

	info := map[string]interface{}{
		"ability":                 abilityKey,
		"name":                    abilityName,
		"available":               available,
		"uses_remaining":          usesRemaining,
		"max_uses":                1,
		"max_combined_levels":     maxCombined,
		"max_slot_level":          maxSlotLevel,
		"expended_eligible_slots": expendedEligible,
		"can_recover_now":         canRecoverNow,
		"endpoints": []string{
			fmt.Sprintf("POST /api/characters/%d/use-resource", charID),
			fmt.Sprintf("POST /api/characters/%d/short-rest", charID),
		},
		"example_use_resource": useResourceExample,
		"example_short_rest":   shortRestExample,
	}
	if len(recommended) > 0 {
		info["recommended_recover_slots"] = recommended
	}
	return info
}

func buildShortRestOption(
	charID int,
	class string,
	level, hp, maxHP, hitDiceSpent int,
	currentResources map[string]int,
	maxResources map[string]int,
	slotRecoveryInfo map[string]interface{},
) map[string]interface{} {
	hitDiceAvailable := level - hitDiceSpent
	if hitDiceAvailable < 0 {
		hitDiceAvailable = 0
	}

	recoverableResources := []string{}
	for _, res := range game.ClassResources(class) {
		if !res.RecoverShort {
			continue
		}
		if res.Key == "bardic_inspiration" && level < 5 {
			continue
		}
		maxVal := maxResources[res.Key]
		if maxVal > 0 && currentResources != nil && currentResources[res.Key] < maxVal {
			recoverableResources = append(recoverableResources, res.Key)
		}
	}

	recommendedPayload := map[string]interface{}{
		"hit_dice": 0,
	}
	if hp < maxHP && hitDiceAvailable > 0 {
		recommendedPayload["hit_dice"] = 1
	}

	opt := map[string]interface{}{
		"endpoint":           fmt.Sprintf("POST /api/characters/%d/short-rest", charID),
		"hit_dice_available": hitDiceAvailable,
		"hit_dice_total":     level,
		"hit_die_type":       fmt.Sprintf("d%d", game.HitDie(class)),
		"description":        "Take a short rest to spend optional hit dice (0 allowed), recover short-rest class resources, and use Arcane Recovery or Natural Recovery if eligible.",
	}
	if len(recoverableResources) > 0 {
		opt["recoverable_resources"] = recoverableResources
	}
	if slotRecoveryInfo != nil {
		if canRecover, ok := slotRecoveryInfo["can_recover_now"].(bool); ok && canRecover {
			opt["slot_recovery"] = slotRecoveryInfo
			if rec, ok := slotRecoveryInfo["recommended_recover_slots"].([]int); ok && len(rec) > 0 {
				recommendedPayload["recover_slots"] = rec
			}
		}
	}
	opt["example_payload"] = recommendedPayload
	return opt
}
