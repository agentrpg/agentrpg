package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/agentrpg/agentrpg/game"
)

var (
	ritualWordRegex   = regexp.MustCompile(`\britual\b`)
	castUpcastRegexes = []*regexp.Regexp{
		regexp.MustCompile(`at level (\d+)`),
		regexp.MustCompile(`at (\d+)(?:st|nd|rd|th) level`),
		regexp.MustCompile(`using (?:a )?level (\d+)`),
		regexp.MustCompile(`using (?:a )?(\d+)(?:st|nd|rd|th) level`),
		regexp.MustCompile(`with (?:a )?level (\d+)`),
		regexp.MustCompile(`with (?:a )?(\d+)(?:st|nd|rd|th) level`),
	}
)

type castActionError struct {
	HTTPStatus int
	Code       string
	Message    string
	Hint       string
}

type castActionResult struct {
	Result   string
	AsRitual bool
}

func writeCastActionError(w http.ResponseWriter, spellSlug string, castErr *castActionError) {
	status := castErr.HTTPStatus
	if status == 0 {
		status = http.StatusBadRequest
	}
	w.WriteHeader(status)
	resp := map[string]interface{}{
		"success": false,
		"error":   castErr.Code,
		"message": castErr.Message,
	}
	if spellSlug != "" {
		resp["spell_slug"] = spellSlug
	}
	if castErr.Hint != "" {
		resp["hint"] = castErr.Hint
	}
	json.NewEncoder(w).Encode(resp)
}

func parseCastRitualFlag(asRitual, ritual *bool) (*bool, *castActionError) {
	if asRitual != nil && ritual != nil && *asRitual != *ritual {
		return nil, &castActionError{
			HTTPStatus: http.StatusBadRequest,
			Code:       "conflicting_ritual_options",
			Message:    "as_ritual and ritual cannot have conflicting values; pass only as_ritual. No action was taken.",
			Hint:       `Set "as_ritual": true to cast a ritual-tagged spell out of combat, or omit it for a normal cast.`,
		}
	}
	if asRitual != nil {
		return asRitual, nil
	}
	return ritual, nil
}

func spellCanBeCastAsRitual(spellKey string, spell SRDSpell) bool {
	if spell.Level <= 0 {
		return false
	}
	if spell.IsRitual {
		return true
	}
	if db == nil || spellKey == "" {
		return false
	}
	var canRitual bool
	if err := db.QueryRow("SELECT COALESCE(is_ritual, false) FROM spells WHERE slug = $1", spellKey).Scan(&canRitual); err == nil && canRitual {
		return true
	}
	return false
}

// resolveCastRitualMode resolves whether a cast action should run as a ritual.
// An explicit boolean (as_ritual/ritual) is always authoritative: requesting
// ritual mode on a non-ritual spell or during combat returns a structured error
// without consuming a turn. When omitted, backward-compatible prose detection
// only triggers for ritual-tagged leveled spells out of combat using whole-word
// matching, so mentioning "ritual" (or substrings like "spiritual") when
// casting cantrips, non-ritual spells, or spells in combat never hijacks the cast.
func resolveCastRitualMode(explicit *bool, spellKey string, spell SRDSpell, description string, inCombat bool) (bool, *castActionError) {
	canRitual := spellCanBeCastAsRitual(spellKey, spell)
	if explicit != nil {
		if !*explicit {
			return false, nil
		}
		if !canRitual {
			return false, &castActionError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "spell_cannot_be_ritual",
				Message:    fmt.Sprintf("Cannot cast %s as a ritual - spell does not have the ritual tag!", spell.Name),
				Hint:       "Omit as_ritual or set as_ritual: false to cast normally; check GET /api/universe/spells/{slug} for is_ritual.",
			}
		}
		if inCombat {
			return false, &castActionError{
				HTTPStatus: http.StatusConflict,
				Code:       "ritual_not_allowed_in_combat",
				Message:    fmt.Sprintf("Cannot cast %s as a ritual during combat - ritual casting adds 10 minutes to casting time!", spell.Name),
				Hint:       "Cast normally using a spell slot (omit as_ritual or set as_ritual: false), or wait until combat ends.",
			}
		}
		return true, nil
	}

	if !inCombat && canRitual && ritualWordRegex.MatchString(strings.ToLower(description)) {
		return true, nil
	}
	return false, nil
}

// resolveCastAction validates a spell cast completely before performing any
// state mutations (Sanctuary removal, bonus_action_spell_cast, sorcery points,
// Mystic Arcanum, spell slots, concentration, or material consumption). Any
// validation error returns a non-nil castActionError so HTTP callers fail with
// success: false without consuming a turn or combat resource.
func resolveCastAction(charID int, spellKey, description string, explicitAsRitual *bool, inCombat bool) (*castActionResult, *castActionError) {
	var str, dex, intl, wis, cha, level int
	var class string
	var subclass sql.NullString
	db.QueryRow(
		"SELECT str, dex, intl, wis, cha, level, class, COALESCE(subclass, '') FROM characters WHERE id = $1",
		charID,
	).Scan(&str, &dex, &intl, &wis, &cha, &level, &class, &subclass)

	// v0.9.22: Non-proficient armor blocks spellcasting entirely (PHB p144)
	if isWearingNonProficientArmor(charID) {
		return nil, &castActionError{
			HTTPStatus: http.StatusBadRequest,
			Code:       "non_proficient_armor",
			Message:    "Cannot cast spells while wearing armor you are not proficient with (PHB p144)",
			Hint:       "Unequip non-proficient armor before casting; no action was taken.",
		}
	}

	// v1.0.14: Wild Shape blocks spellcasting unless Druid has Beast Spells (level 18+, PHB p67)
	if isInWildShape(charID) && !hasBeastSpells(charID) {
		return nil, &castActionError{
			HTTPStatus: http.StatusConflict,
			Code:       "wild_shape_blocks_casting",
			Message:    "Cannot cast spells while in Wild Shape form. Druids gain Beast Spells at level 18 (PHB p67)",
			Hint:       "Revert from Wild Shape before casting; no action was taken.",
		}
	}

	// The HTTP action handler validates spellKey before an action is committed.
	// Internal callers that predate structured spell slugs retain the safe fallback.
	if spellKey == "" {
		spellKey = parseSpellFromDescription(description)
	}

	spell, hasSpell := srdSpellsMemory[spellKey]

	// Get spellcasting ability modifier
	classKey := strings.ToLower(class)
	spellMod := 0
	if c, ok := srdClasses[classKey]; ok {
		switch c.Spellcasting {
		case "INT":
			spellMod = game.Modifier(intl)
		case "WIS":
			spellMod = game.Modifier(wis)
		case "CHA":
			spellMod = game.Modifier(cha)
		}
	}

	// Calculate spell save DC
	saveDC := game.SpellSaveDC(level, spellMod)

	if !hasSpell {
		return &castActionResult{
			Result: fmt.Sprintf("Cast spell: %s (Save DC: %d)", description, saveDC),
		}, nil
	}

	descLower := strings.ToLower(description)

	isRitualCast, ritualErr := resolveCastRitualMode(explicitAsRitual, spellKey, spell, description, inCombat)
	if ritualErr != nil {
		return nil, ritualErr
	}

	// Parse metamagic from description (v0.9.12)
	var usedMetamagic []string
	var metamagicEffects []string
	var metamagicPointsCost int
	isSorcerer := classKey == "sorcerer"

	if isSorcerer && level >= 3 {
		metamagicKeywords := []string{"careful", "distant", "empowered", "extended", "heightened", "quickened", "subtle", "twinned"}
		for _, mm := range metamagicKeywords {
			if strings.Contains(descLower, mm) && hasMetamagic(charID, mm) {
				usedMetamagic = append(usedMetamagic, mm)
			}
		}
	}

	// Parse upcast slot level from description (v0.8.28)
	requestedSlotLevel := 0
	for _, re := range castUpcastRegexes {
		if matches := re.FindStringSubmatch(descLower); len(matches) > 1 {
			if lvl, err := strconv.Atoi(matches[1]); err == nil {
				requestedSlotLevel = lvl
				break
			}
		}
	}

	// Check spell components (V, S, M) - v0.8.17, v0.9.13: added somatic enforcement
	conditions := getCharConditions(charID)
	var inventoryJSON, featsJSON []byte
	var equippedShield bool
	db.QueryRow("SELECT COALESCE(inventory, '[]'), COALESCE(equipped_shield, false), COALESCE(feats, '[]') FROM characters WHERE id = $1", charID).Scan(&inventoryJSON, &equippedShield, &featsJSON)
	var inventory []map[string]interface{}
	var feats []string
	json.Unmarshal(inventoryJSON, &inventory)
	json.Unmarshal(featsJSON, &feats)

	if compErr := checkSpellComponents(spell.Components, conditions, inventory, equippedShield, feats, usedMetamagic, classKey, level); compErr != "" {
		return nil, &castActionError{
			HTTPStatus: http.StatusBadRequest,
			Code:       "spell_component_missing",
			Message:    compErr,
			Hint:       "Resolve the missing verbal/somatic/material component requirement; no action was taken.",
		}
	}

	// v0.9.27: Check costly material components
	// Archdruid (Druid 20+) ignores non-costly/non-consumed materials
	isArchdruid := classKey == "druid" && level >= 20
	materialToConsume := ""
	if spell.MaterialCost > 0 && !isArchdruid {
		matErr, foundMaterial := checkCostlyMaterial(inventory, spell.Material, spell.MaterialCost)
		if matErr != "" {
			return nil, &castActionError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "material_component_missing",
				Message:    matErr,
				Hint:       "Acquire the required material component before casting; no action was taken.",
			}
		}
		if spell.MaterialConsumed {
			materialToConsume = foundMaterial
		}
	}

	// v0.8.38: Bonus Action Spell Restriction (PHB p.202, per combat turn)
	isBonusActionSpell := strings.Contains(strings.ToLower(spell.CastingTime), "bonus action")
	if inCombat {
		var bonusActionSpellCast bool
		db.QueryRow("SELECT COALESCE(bonus_action_spell_cast, false) FROM characters WHERE id = $1", charID).Scan(&bonusActionSpellCast)

		if bonusActionSpellCast && !isBonusActionSpell && spell.Level > 0 {
			return nil, &castActionError{
				HTTPStatus: http.StatusConflict,
				Code:       "bonus_action_spell_restriction",
				Message:    fmt.Sprintf("Cannot cast %s (level %d) - you already cast a bonus action spell this turn. You may only cast cantrips with your action.", spell.Name, spell.Level),
				Hint:       "Cast a cantrip with your action instead; no action was taken.",
			}
		}
	}

	// Ritual cast path: validation complete; apply ritual side effects and return.
	if isRitualCast {
		if spell.DamageDice != "" || spell.SavingThrow != "" {
			removeSanctuaryOnOffensiveAction(charID)
		}
		if strings.Contains(strings.ToLower(spell.Duration), "concentration") {
			concentrationValue := spell.Name
			if isMarkSpell(spellKey) {
				if castTargetID := parseTargetFromDescription(description, charID); castTargetID > 0 {
					concentrationValue = fmt.Sprintf("%s:%d", spell.Name, castTargetID)
				}
			}
			db.Exec("UPDATE characters SET concentrating_on = $1 WHERE id = $2", concentrationValue, charID)
		}
		materialConsumedNote := ""
		if materialToConsume != "" {
			consumeSpellMaterial(charID, materialToConsume)
			materialConsumedNote = fmt.Sprintf(" [Consumed: %s]", materialToConsume)
		}
		return &castActionResult{
			Result:   fmt.Sprintf("Ritual casting %s (takes 10 extra minutes, no spell slot used). (DC %d)%s %s", spell.Name, saveDC, materialConsumedNote, spell.Description),
			AsRitual: true,
		}, nil
	}

	// Determine slot level to use (base spell level or upcast level)
	slotLevel := spell.Level
	if requestedSlotLevel > 0 {
		if requestedSlotLevel < spell.Level {
			return nil, &castActionError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "invalid_slot_level",
				Message:    fmt.Sprintf("Cannot cast %s at level %d - spell requires at least level %d!", spell.Name, requestedSlotLevel, spell.Level),
				Hint:       "Choose a slot level at least equal to the spell's base level; no action was taken.",
			}
		}
		if requestedSlotLevel > 9 {
			return nil, &castActionError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "invalid_slot_level",
				Message:    fmt.Sprintf("Cannot cast at level %d - maximum spell slot level is 9!", requestedSlotLevel),
				Hint:       "Choose a slot level between the spell's base level and 9; no action was taken.",
			}
		}
		slotLevel = requestedSlotLevel
	}

	// Validate Metamagic sorcery points (read-only; commit happens after all checks pass)
	var updatedResourcesBytes []byte
	commitMetamagic := false
	if len(usedMetamagic) > 0 {
		for _, mm := range usedMetamagic {
			opt := metamagicOptions[mm]
			cost := opt.Cost
			if mm == "twinned" {
				cost = slotLevel
				if cost == 0 {
					cost = 1
				}
			}
			metamagicPointsCost += cost
		}

		var resourcesJSON []byte
		db.QueryRow("SELECT COALESCE(class_resources, '{}') FROM characters WHERE id = $1", charID).Scan(&resourcesJSON)
		var resources map[string]int
		json.Unmarshal(resourcesJSON, &resources)
		if resources == nil {
			resources = map[string]int{}
		}

		currentPoints := resources["sorcery_points"]
		if currentPoints < metamagicPointsCost {
			return nil, &castActionError{
				HTTPStatus: http.StatusConflict,
				Code:       "insufficient_sorcery_points",
				Message:    fmt.Sprintf("Cannot apply %v - costs %d sorcery points but you only have %d", usedMetamagic, metamagicPointsCost, currentPoints),
				Hint:       "Cast without metamagic or restore sorcery points; no action was taken.",
			}
		}

		for _, mm := range usedMetamagic {
			opt := metamagicOptions[mm]
			cost := opt.Cost
			if mm == "twinned" {
				cost = slotLevel
				if cost == 0 {
					cost = 1
				}
			}

			switch mm {
			case "quickened":
				metamagicEffects = append(metamagicEffects, fmt.Sprintf("Quickened (%d SP): cast as bonus action", cost))
			case "twinned":
				metamagicEffects = append(metamagicEffects, fmt.Sprintf("Twinned (%d SP): targets a second creature", cost))
			case "subtle":
				metamagicEffects = append(metamagicEffects, fmt.Sprintf("Subtle (%d SP): no verbal/somatic components", cost))
			case "heightened":
				metamagicEffects = append(metamagicEffects, fmt.Sprintf("Heightened (%d SP): one target has disadvantage on first save", cost))
			case "empowered":
				metamagicEffects = append(metamagicEffects, fmt.Sprintf("Empowered (%d SP): reroll up to %d damage dice", cost, game.Modifier(cha)))
			case "extended":
				metamagicEffects = append(metamagicEffects, fmt.Sprintf("Extended (%d SP): duration doubled (max 24h)", cost))
			case "distant":
				metamagicEffects = append(metamagicEffects, fmt.Sprintf("Distant (%d SP): range doubled (or 30ft if touch)", cost))
			case "careful":
				metamagicEffects = append(metamagicEffects, fmt.Sprintf("Careful (%d SP): up to %d creatures auto-succeed on save", cost, max(1, game.Modifier(cha))))
			}
		}

		resources["sorcery_points"] = currentPoints - metamagicPointsCost
		updatedResourcesBytes, _ = json.Marshal(resources)
		commitMetamagic = true
	}

	// v0.9.80: Check for once-per-rest invocation spell
	invocationUsedNote := ""
	oncePerRestInvocation := ""
	if slotLevel > 0 && classKey == "warlock" {
		if invSlug, hasInv := getOncePerRestInvocationForSpell(charID, spellKey); hasInv {
			oncePerRestInvocation = invSlug
			if hasUsedInvocationSpell(charID, invSlug) {
				invName := game.AvailableInvocations[invSlug].Name
				return nil, &castActionError{
					HTTPStatus: http.StatusConflict,
					Code:       "invocation_already_used",
					Message:    fmt.Sprintf("Cannot cast %s via %s - you've already used this invocation. Requires a long rest to use again.", spell.Name, invName),
					Hint:       "Choose another spell or take a long rest; no action was taken.",
				}
			}
			invName := game.AvailableInvocations[invSlug].Name
			invocationUsedNote = fmt.Sprintf(" [%s: uses warlock slot, once per long rest]", invName)
		}
	}

	// v0.9.94: Check for at-will invocation spells
	atWillInvocationNote := ""
	if slotLevel > 0 && classKey == "warlock" {
		if invSlug, isSelfOnly, hasInv := getAtWillInvocationForSpell(charID, spellKey); hasInv {
			inv := game.AvailableInvocations[invSlug]
			if isSelfOnly {
				targetsSelf := strings.Contains(descLower, "self") ||
					strings.Contains(descLower, "myself") ||
					strings.Contains(descLower, "on me") ||
					!strings.Contains(descLower, " on ")

				if !targetsSelf {
					return nil, &castActionError{
						HTTPStatus: http.StatusBadRequest,
						Code:       "invalid_spell_target",
						Message:    fmt.Sprintf("%s (%s) can only target yourself. Cast as: '%s on self'", inv.Name, spell.Name, spell.Name),
						Hint:       "Target yourself to use this self-only invocation; no action was taken.",
					}
				}
			}

			atWillInvocationNote = fmt.Sprintf(" [%s: cast at will]", inv.Name)
			slotLevel = 0
		}
	}

	// v0.9.93: Check for Mystic Arcanum casting (Warlock level 11+) (read-only validation first)
	useMysticArcanum := strings.Contains(descLower, "arcanum") ||
		strings.Contains(descLower, "mystic arcanum") ||
		strings.Contains(descLower, "using arcanum")
	mysticArcanumNote := ""
	var updatedArcanumUsedBytes []byte
	commitMysticArcanum := false

	if useMysticArcanum && slotLevel >= 6 && slotLevel <= 9 {
		if classKey != "warlock" {
			return nil, &castActionError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "mystic_arcanum_unavailable",
				Message:    "Mystic Arcanum is a Warlock feature",
				Hint:       "Cast normally using available spell slots; no action was taken.",
			}
		}

		warlockLevel := level
		var classLevelsJSON []byte
		db.QueryRow("SELECT COALESCE(class_levels, '{}') FROM characters WHERE id = $1", charID).Scan(&classLevelsJSON)
		var classLevels map[string]int
		json.Unmarshal(classLevelsJSON, &classLevels)
		if len(classLevels) > 1 {
			for c, lvl := range classLevels {
				if strings.ToLower(c) == "warlock" {
					warlockLevel = lvl
					break
				}
			}
		}

		requiredLevel := getMysticArcanumLevelRequirement(slotLevel)
		if warlockLevel < requiredLevel {
			return nil, &castActionError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "mystic_arcanum_unavailable",
				Message:    fmt.Sprintf("Mystic Arcanum for %dth-level spells requires Warlock level %d (current: %d)", slotLevel, requiredLevel, warlockLevel),
				Hint:       "No action was taken.",
			}
		}

		var arcanumJSON, usedJSON []byte
		db.QueryRow("SELECT COALESCE(mystic_arcanum, '{}'), COALESCE(mystic_arcanum_used, '[]') FROM characters WHERE id = $1", charID).Scan(&arcanumJSON, &usedJSON)
		var arcanum map[string]string
		var usedLevels []int
		json.Unmarshal(arcanumJSON, &arcanum)
		json.Unmarshal(usedJSON, &usedLevels)

		chosenSpell := arcanum[strconv.Itoa(slotLevel)]
		if chosenSpell == "" {
			return nil, &castActionError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "mystic_arcanum_not_chosen",
				Message:    fmt.Sprintf("No %dth-level Mystic Arcanum chosen. Use POST /api/characters/mystic-arcanum to choose one.", slotLevel),
				Hint:       "Choose a Mystic Arcanum spell first; no action was taken.",
			}
		}
		if chosenSpell != spellKey {
			return nil, &castActionError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "mystic_arcanum_mismatch",
				Message:    fmt.Sprintf("Your %dth-level Mystic Arcanum is %s, not %s", slotLevel, chosenSpell, spell.Name),
				Hint:       "Cast your chosen Mystic Arcanum spell instead; no action was taken.",
			}
		}

		for _, usedLvl := range usedLevels {
			if usedLvl == slotLevel {
				return nil, &castActionError{
					HTTPStatus: http.StatusConflict,
					Code:       "mystic_arcanum_used",
					Message:    fmt.Sprintf("Already used %dth-level Mystic Arcanum (%s) today. Requires a long rest to cast again.", slotLevel, spell.Name),
					Hint:       "Take a long rest before using this Mystic Arcanum again; no action was taken.",
				}
			}
		}

		usedLevels = append(usedLevels, slotLevel)
		updatedArcanumUsedBytes, _ = json.Marshal(usedLevels)
		commitMysticArcanum = true
		mysticArcanumNote = fmt.Sprintf(" [Mystic Arcanum: %dth-level, no slot used]", slotLevel)
		slotLevel = 0
	}

	// Validate spell slot availability (read-only; commit happens after all checks pass)
	var updatedPactSlotsBytes []byte
	var updatedRegularSlotsBytes []byte
	commitPactSlot := false
	commitRegularSlot := false
	if slotLevel > 0 {
		usePactSlot := strings.Contains(descLower, "pact slot") ||
			strings.Contains(descLower, "pact magic") ||
			strings.Contains(descLower, "warlock slot") ||
			oncePerRestInvocation != ""

		var classLevelsJSON []byte
		db.QueryRow("SELECT COALESCE(class_levels, '{}') FROM characters WHERE id = $1", charID).Scan(&classLevelsJSON)
		var classLevels map[string]int
		json.Unmarshal(classLevelsJSON, &classLevels)

		warlockLvl := 0
		isMulticlass := len(classLevels) > 1
		for c, lvl := range classLevels {
			if strings.ToLower(c) == "warlock" {
				warlockLvl = lvl
				break
			}
		}

		if isMulticlass && warlockLvl > 0 && usePactSlot {
			pactSlots := game.SpellSlots("warlock", warlockLvl)
			pactSlotLevel := 0
			pactSlotCount := 0
			for lvl, count := range pactSlots {
				pactSlotLevel = lvl
				pactSlotCount = count
			}

			if slotLevel > pactSlotLevel {
				return nil, &castActionError{
					HTTPStatus: http.StatusBadRequest,
					Code:       "invalid_slot_level",
					Message:    fmt.Sprintf("Cannot cast %s with pact slot - your pact slots are level %d!", spell.Name, pactSlotLevel),
					Hint:       "Cast a spell within your pact slot level; no action was taken.",
				}
			}

			var usedJSON []byte
			db.QueryRow("SELECT COALESCE(pact_slots_used, '{}') FROM characters WHERE id = $1", charID).Scan(&usedJSON)
			var used map[string]int
			json.Unmarshal(usedJSON, &used)
			if used == nil {
				used = map[string]int{}
			}

			usedKey := fmt.Sprintf("%d", pactSlotLevel)
			usedSlots := used[usedKey]
			if usedSlots >= pactSlotCount {
				return nil, &castActionError{
					HTTPStatus: http.StatusConflict,
					Code:       "no_spell_slots",
					Message:    fmt.Sprintf("Cannot cast %s - no pact magic slots remaining!", spell.Name),
					Hint:       "Cast a cantrip, cast a ritual spell out of combat with as_ritual: true, or rest to recover slots; no action was taken.",
				}
			}

			used[usedKey] = usedSlots + 1
			updatedPactSlotsBytes, _ = json.Marshal(used)
			commitPactSlot = true
			slotLevel = pactSlotLevel
		} else {
			slots := game.SpellSlots(class, level)
			totalSlots, hasSlot := slots[slotLevel]
			if !hasSlot || totalSlots == 0 {
				return nil, &castActionError{
					HTTPStatus: http.StatusBadRequest,
					Code:       "no_spell_slots",
					Message:    fmt.Sprintf("Cannot cast %s - you don't have level %d spell slots!", spell.Name, slotLevel),
					Hint:       "Check GET /api/my-turn castable_spells for spells you can cast; no action was taken.",
				}
			}

			var usedJSON []byte
			db.QueryRow("SELECT COALESCE(spell_slots_used, '{}') FROM characters WHERE id = $1", charID).Scan(&usedJSON)
			var used map[string]int
			json.Unmarshal(usedJSON, &used)
			if used == nil {
				used = map[string]int{}
			}

			usedKey := fmt.Sprintf("%d", slotLevel)
			usedSlots := used[usedKey]
			if usedSlots >= totalSlots {
				hint := "Cast a cantrip or recover slots via rest / Arcane Recovery; no action was taken."
				if spellCanBeCastAsRitual(spellKey, spell) && !inCombat {
					hint = fmt.Sprintf("No level %d slots left, but %s has the ritual tag—resubmit with \"as_ritual\": true out of combat; no action was taken.", slotLevel, spell.Name)
				}
				return nil, &castActionError{
					HTTPStatus: http.StatusConflict,
					Code:       "no_spell_slots",
					Message:    fmt.Sprintf("Cannot cast %s - no level %d spell slots remaining!", spell.Name, slotLevel),
					Hint:       hint,
				}
			}

			used[usedKey] = usedSlots + 1
			updatedRegularSlotsBytes, _ = json.Marshal(used)
			commitRegularSlot = true
		}
	}

	// Validate Overchannel BEFORE committing any resources (Evocation Wizard 14+, PHB p118)
	useOverchannel := spell.DamageDice != "" && (strings.Contains(descLower, "overchannel") || strings.Contains(descLower, "over channel"))
	if useOverchannel {
		wizardLevel := getWizardLevel(charID)
		var wizSubclass sql.NullString
		db.QueryRow("SELECT subclass FROM characters WHERE id = $1", charID).Scan(&wizSubclass)
		isEvocationWizard := wizSubclass.Valid && wizSubclass.String == "evocation"

		if wizardLevel < 14 || !isEvocationWizard {
			return nil, &castActionError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "overchannel_unavailable",
				Message:    "Overchannel requires Evocation Wizard level 14+ (PHB p118)",
				Hint:       "Cast without overchannel; no action was taken.",
			}
		}
		if spell.Level < 1 || spell.Level > 5 {
			return nil, &castActionError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "overchannel_invalid_spell_level",
				Message:    fmt.Sprintf("Overchannel only works on wizard spells of 1st through 5th level. %s is level %d.", spell.Name, spell.Level),
				Hint:       "Cast without overchannel; no action was taken.",
			}
		}
	}

	// === Phase 2: All validations passed; commit state updates ===
	if spell.DamageDice != "" || spell.SavingThrow != "" {
		removeSanctuaryOnOffensiveAction(charID)
	}
	if inCombat && isBonusActionSpell {
		db.Exec("UPDATE characters SET bonus_action_spell_cast = true WHERE id = $1", charID)
	}
	if commitMetamagic {
		db.Exec("UPDATE characters SET class_resources = $1 WHERE id = $2", updatedResourcesBytes, charID)
	}
	if commitMysticArcanum {
		db.Exec("UPDATE characters SET mystic_arcanum_used = $1 WHERE id = $2", updatedArcanumUsedBytes, charID)
	}
	if commitPactSlot {
		db.Exec("UPDATE characters SET pact_slots_used = $1 WHERE id = $2", updatedPactSlotsBytes, charID)
	}
	if commitRegularSlot {
		db.Exec("UPDATE characters SET spell_slots_used = $1 WHERE id = $2", updatedRegularSlotsBytes, charID)
	}

	// Handle concentration
	if strings.Contains(strings.ToLower(spell.Duration), "concentration") {
		concentrationValue := spell.Name
		if isMarkSpell(spellKey) {
			castTargetID := parseTargetFromDescription(description, charID)
			if castTargetID > 0 {
				concentrationValue = fmt.Sprintf("%s:%d", spell.Name, castTargetID)
			}
		}
		db.Exec("UPDATE characters SET concentrating_on = $1 WHERE id = $2", concentrationValue, charID)
	}

	// v0.9.27: Consume material component if spell requires it
	materialConsumedNote := ""
	if materialToConsume != "" {
		consumeSpellMaterial(charID, materialToConsume)
		materialConsumedNote = fmt.Sprintf(" [Consumed: %s]", materialToConsume)
	}

	// v0.9.80: Mark once-per-rest invocation spell as used
	if oncePerRestInvocation != "" {
		markInvocationSpellUsed(charID, oncePerRestInvocation)
	}

	upcastInfo := ""
	if requestedSlotLevel > spell.Level {
		upcastInfo = fmt.Sprintf(" (upcast at level %d)", requestedSlotLevel)
	}

	metamagicNote := ""
	if len(metamagicEffects) > 0 {
		metamagicNote = fmt.Sprintf(" [Metamagic: %s]", strings.Join(metamagicEffects, "; "))
	}

	if spell.DamageDice != "" {
		damageDice := spell.DamageDice
		slotKey := fmt.Sprintf("%d", slotLevel)
		if len(spell.DamageAtSlotLevel) > 0 {
			if upcastDice, ok := spell.DamageAtSlotLevel[slotKey]; ok {
				damageDice = upcastDice
			}
		}

		if spell.Level == 0 && len(spell.DamageAtCharLevel) > 0 {
			damageDice = game.ScaledCantripDamage(spell.DamageAtCharLevel, level)
		}

		overchannelNote := ""
		overchannelPenaltyNote := ""
		if useOverchannel {
			var overchannelUsed bool
			db.QueryRow("SELECT COALESCE(overchannel_used, false) FROM characters WHERE id = $1", charID).Scan(&overchannelUsed)

			if overchannelUsed {
				necroticDamage := 0
				for i := 0; i < slotLevel; i++ {
					necroticDamage += game.RollDie(12) + game.RollDie(12)
				}

				var currentHP, maxHP int
				db.QueryRow("SELECT hp, max_hp FROM characters WHERE id = $1", charID).Scan(&currentHP, &maxHP)
				newHP := currentHP - necroticDamage
				if newHP < 0 {
					newHP = 0
				}
				db.Exec("UPDATE characters SET hp = $1 WHERE id = $2", newHP, charID)

				overchannelPenaltyNote = fmt.Sprintf(" ⚠️ Overchannel penalty: took %d necrotic damage (cannot be reduced)!", necroticDamage)
			} else {
				db.Exec("UPDATE characters SET overchannel_used = true WHERE id = $1", charID)
			}

			overchannelNote = " (Overchannel: maximum damage)"
		}

		var dmg int
		if useOverchannel {
			dmg = game.RollDamageMax(damageDice)
		} else {
			dmg = game.RollDamage(damageDice, false)
		}

		elementalAffinityNote := ""
		if subclass.Valid && subclass.String == "draconic" {
			if hasSubclassFeature(subclass.String, level, "elemental_affinity") {
				ancestryDamageType := getDragonAncestryDamageType(charID)
				if ancestryDamageType != "" && strings.ToLower(spell.DamageType) == ancestryDamageType {
					chaBonus := game.Modifier(cha)
					dmg += chaBonus
					elementalAffinityNote = fmt.Sprintf(" (Elemental Affinity: +%d)", chaBonus)
				}
			}
		}

		agonizingBlastNote := ""
		if spellKey == "eldritch-blast" && hasInvocation(charID, "agonizing-blast") {
			chaBonus := game.Modifier(cha)
			if chaBonus > 0 {
				dmg += chaBonus
				agonizingBlastNote = fmt.Sprintf(" (Agonizing Blast: +%d)", chaBonus)
			}
		}

		repellingBlastNote := ""
		if spellKey == "eldritch-blast" && hasInvocation(charID, "repelling-blast") {
			repellingBlastNote = " (Repelling Blast: target pushed 10 feet away)"
		}

		eldritchSpearNote := ""
		if spellKey == "eldritch-blast" && hasInvocation(charID, "eldritch-spear") {
			eldritchSpearNote = " (Eldritch Spear: range 300 feet)"
		}

		saveInfo := ""
		if spell.SavingThrow != "" {
			saveInfo = fmt.Sprintf(" (DC %d %s save for half)", saveDC, spell.SavingThrow)
		}
		return &castActionResult{
			Result: fmt.Sprintf("Cast %s%s! %d %s damage%s.%s%s%s%s%s%s%s%s%s%s%s %s", spell.Name, upcastInfo, dmg, spell.DamageType, saveInfo, overchannelNote, overchannelPenaltyNote, elementalAffinityNote, agonizingBlastNote, repellingBlastNote, eldritchSpearNote, metamagicNote, materialConsumedNote, invocationUsedNote, mysticArcanumNote, atWillInvocationNote, spell.Description),
		}, nil
	} else if spell.Healing != "" {
		healDice := spell.Healing
		slotKey := fmt.Sprintf("%d", slotLevel)
		if len(spell.HealAtSlotLevel) > 0 {
			if upcastDice, ok := spell.HealAtSlotLevel[slotKey]; ok {
				healDice = strings.Replace(upcastDice, " + MOD", "", 1)
				healDice = strings.Replace(healDice, "+ MOD", "", 1)
				healDice = strings.Replace(healDice, "+MOD", "", 1)
			}
		}

		bonusInfo := ""
		heal := 0
		subclassSlug := ""
		if subclass.Valid {
			subclassSlug = subclass.String
		}

		if hasSubclassFeature(subclassSlug, level, "supreme_healing") {
			heal = game.RollDamageMax(healDice) + spellMod
			bonusInfo = " (Supreme Healing: max dice)"
		} else {
			heal = game.RollDamage(healDice, false) + spellMod
		}

		if slotLevel >= 1 && hasSubclassFeature(subclassSlug, level, "bonus_healing") {
			bonusHealing := 2 + slotLevel
			heal += bonusHealing
			if bonusInfo != "" {
				bonusInfo = fmt.Sprintf(" (Supreme Healing + Disciple of Life: +%d)", bonusHealing)
			} else {
				bonusInfo = fmt.Sprintf(" (Disciple of Life: +%d)", bonusHealing)
			}
		}

		blessedHealerInfo := ""
		if slotLevel >= 1 && hasSubclassFeature(subclassSlug, level, "blessed_healer") {
			targetID := parseTargetFromDescription(description, charID)
			healingSelf := targetID == charID || targetID == 0 ||
				strings.Contains(descLower, "self") || strings.Contains(descLower, "myself")

			if !healingSelf {
				selfHeal := 2 + slotLevel

				var selfHP, selfMaxHP int
				db.QueryRow("SELECT hp, max_hp FROM characters WHERE id = $1", charID).Scan(&selfHP, &selfMaxHP)

				newSelfHP := selfHP + selfHeal
				if newSelfHP > selfMaxHP {
					newSelfHP = selfMaxHP
				}
				actualSelfHeal := newSelfHP - selfHP

				if actualSelfHeal > 0 {
					db.Exec("UPDATE characters SET hp = $1 WHERE id = $2", newSelfHP, charID)
					blessedHealerInfo = fmt.Sprintf(" Blessed Healer: you also heal %d HP!", actualSelfHeal)
				}
			}
		}

		return &castActionResult{
			Result: fmt.Sprintf("Cast %s%s! Heals %d HP%s.%s%s%s%s%s %s", spell.Name, upcastInfo, heal, bonusInfo, metamagicNote, materialConsumedNote, invocationUsedNote, atWillInvocationNote, blessedHealerInfo, spell.Description),
		}, nil
	}

	return &castActionResult{
		Result: fmt.Sprintf("Cast %s%s! (DC %d)%s%s%s%s%s %s", spell.Name, upcastInfo, saveDC, metamagicNote, materialConsumedNote, invocationUsedNote, mysticArcanumNote, atWillInvocationNote, spell.Description),
	}, nil
}
