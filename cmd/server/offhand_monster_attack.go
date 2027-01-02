package main

import (
	"fmt"
	"strings"

	"github.com/agentrpg/agentrpg/game"
)

// resolveOffhandAttackAction resolves a Two-Weapon Fighting bonus-action attack
// against a living combat monster. It mirrors resolveAttackAction's monster
// path (AC check, resistances, atomic HP write in combat_state.turn_order) and
// keeps the off-hand rules of its own: the weapon must be a light melee weapon,
// the ability modifier is not added to damage unless the character has the
// Two-Weapon Fighting style, and the Attack action must already have been taken
// this turn.
//
// FR #97 (refresh campaign 6, round 3): handleAction routed only 'attack' to
// resolveAttackAction. 'offhand_attack' fell through to resolveAction, which
// rolled the d20, never compared it to the target's AC, and never wrote monster
// HP — so Mira Quickstep's 12 against AC 17 reported success:true with 2 damage
// that never landed. Weapon-based bonus attacks now share the monster path.
func resolveOffhandAttackAction(charID, lobbyID int, description string, monsterTarget *combatMonsterTarget, explicitWeapon string, targetName string) (string, map[string]interface{}, error) {
	var str, dex, level int
	var class, subclass, weaponProfsStr, equippedMainHand string
	db.QueryRow(
		"SELECT str, dex, level, COALESCE(class, ''), COALESCE(subclass, ''), COALESCE(weapon_proficiencies, ''), COALESCE(equipped_main_hand, '') FROM characters WHERE id = $1",
		charID,
	).Scan(&str, &dex, &level, &class, &subclass, &weaponProfsStr, &equippedMainHand)
	weaponProfsStr = strings.Join(effectiveWeaponProficiencies(class, loadCharacterClassLevels(charID), weaponProfsStr), ", ")

	// Two-Weapon Fighting requires the Attack action this turn.
	var actionUsed bool
	db.QueryRow("SELECT COALESCE(action_used, false) FROM characters WHERE id = $1", charID).Scan(&actionUsed)
	if !actionUsed {
		return "Two-Weapon Fighting requires taking the Attack action first! Use 'attack' action with a light weapon, then 'offhand_attack' as a bonus action.", nil, nil
	}

	// Resolve the off-hand weapon: explicit parameter wins, then the equipped
	// off-hand / inventory, then safe whole-word description matching.
	targetNames := make([]string, 0, 2)
	if strings.TrimSpace(targetName) != "" {
		targetNames = append(targetNames, targetName)
	}
	if monsterTarget != nil && strings.TrimSpace(monsterTarget.Name) != "" {
		targetNames = append(targetNames, monsterTarget.Name)
	}
	_, offKey, invKeys := loadCharacterOwnedWeapons(charID, equippedMainHand)
	weaponKey := resolveAttackWeapon(explicitWeapon, description, targetNames, offKey, "", invKeys)
	weapon, hasWeapon := srdWeapons[weaponKey]
	if !hasWeapon {
		return "Offhand attack requires specifying a weapon (e.g., 'offhand_attack with dagger'). Light weapons: dagger, handaxe, shortsword, scimitar, sickle, light hammer.", nil, nil
	}
	if !containsProperty(weapon.Properties, "light") {
		return fmt.Sprintf("Two-Weapon Fighting requires a light weapon! %s is not light. Light weapons: dagger, handaxe, shortsword, scimitar, sickle, light hammer.", weapon.Name), nil, nil
	}
	if weapon.Type != "melee" {
		return fmt.Sprintf("Two-Weapon Fighting requires melee weapons! %s is a ranged weapon.", weapon.Name), nil, nil
	}

	descLower := strings.ToLower(description)
	requestedAdvantage := strings.Contains(descLower, "advantage") || strings.Contains(descLower, "with advantage")
	requestedDisadvantage := strings.Contains(descLower, "disadvantage") || strings.Contains(descLower, "with disadvantage")

	// Attack modifier: DEX for finesse weapons, STR otherwise, plus proficiency.
	attackMod := game.Modifier(str)
	if containsProperty(weapon.Properties, "finesse") {
		attackMod = game.Modifier(dex)
	}
	isProficient := isWeaponProficient(weaponProfsStr, weaponKey)
	if isProficient {
		attackMod += game.ProficiencyBonus(level)
	}

	// Off-hand attacks are always melee; the target's conditions still matter.
	targetConditions := []string{}
	if monsterTarget != nil && len(monsterTarget.Conditions) > 0 {
		targetConditions = monsterTarget.Conditions
	}
	hasAdvantage, hasDisadvantage := getAttackModifiers(charID, targetConditions, false)
	if requestedAdvantage {
		hasAdvantage = true
	}
	if requestedDisadvantage {
		hasDisadvantage = true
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

	halflingLuckyUsed := false
	halflingLuckyOriginal := 0
	if attackRoll == 1 {
		newRoll, rerolled, origRoll := applyHalflingLucky(attackRoll, charID)
		if rerolled {
			halflingLuckyUsed = true
			halflingLuckyOriginal = origRoll
			attackRoll = newRoll
			roll1 = newRoll
		}
	}

	totalAttack := attackRoll + attackMod
	rollInfo := ""
	if rollType != "normal" {
		rollInfo = fmt.Sprintf(" [%s: %d, %d → %d]", rollType, roll1, roll2, attackRoll)
	}
	if halflingLuckyUsed {
		rollInfo = fmt.Sprintf(" 🍀[Lucky: %d→%d]", halflingLuckyOriginal, attackRoll) + rollInfo
	}
	profInfo := ""
	if !isProficient {
		profInfo = " (not proficient)"
	}

	weaponName := weapon.Name
	damageDice := weapon.Damage
	weaponDamageType := "bludgeoning"
	if weapon.DamageType != "" {
		weaponDamageType = weapon.DamageType
	}

	monsterAC := resolveMonsterEffectiveAC(monsterTarget)
	isCritMiss := attackRoll == 1 && !halflingLuckyUsed
	isNaturalCrit := !isCritMiss && attackRoll >= game.CriticalHitRange(subclass, level)

	missResolution := func(critMiss bool) map[string]interface{} {
		res := map[string]interface{}{
			"combatant_id":   monsterTarget.ID,
			"target_id":      monsterTarget.ID,
			"target_name":    monsterTarget.Name,
			"target_ac":      monsterAC,
			"weapon":         weaponName,
			"attack_kind":    "offhand_attack",
			"attack_roll":    totalAttack,
			"natural_roll":   attackRoll,
			"hit":            false,
			"critical":       false,
			"critical_miss":  critMiss,
			"damage_rolled":  0,
			"damage_applied": 0,
			"hp_before":      monsterTarget.HP,
			"hp_after":       monsterTarget.HP,
			"max_hp":         monsterTarget.MaxHP,
			"hp":             fmt.Sprintf("%d/%d", monsterTarget.HP, monsterTarget.MaxHP),
			"defeated":       false,
		}
		return res
	}

	if isCritMiss {
		msg := fmt.Sprintf("Offhand attack with %s%s vs %s (AC %d): %d (nat 1 - Critical miss!)%s",
			weaponName, profInfo, monsterTarget.Name, monsterAC, totalAttack, rollInfo)
		return msg, missResolution(true), nil
	}
	if !isNaturalCrit && totalAttack < monsterAC {
		msg := fmt.Sprintf("Offhand attack with %s%s vs %s (AC %d): %d to hit%s — MISS! (%s remains at %d/%d HP)",
			weaponName, profInfo, monsterTarget.Name, monsterAC, totalAttack, rollInfo, monsterTarget.Name, monsterTarget.HP, monsterTarget.MaxHP)
		return msg, missResolution(false), nil
	}

	// Off-hand damage: no ability modifier unless the Two-Weapon Fighting style.
	hasTWFStyle := hasFightingStyle(charID, "two_weapon_fighting")
	damageMod := 0
	twfNote := " (TWF - no ability modifier)"
	if hasTWFStyle {
		if containsProperty(weapon.Properties, "finesse") {
			damageMod = game.Modifier(dex)
		} else {
			damageMod = game.Modifier(str)
		}
		if damageMod != 0 {
			twfNote = fmt.Sprintf(" (TWF Style %+d)", damageMod)
		}
	}

	weaponDmg := combatRollDamage(damageDice, isNaturalCrit) + damageMod
	if weaponDmg < 0 {
		weaponDmg = 0
	}

	// Sneak Attack is once per turn and the main-hand attack already spends it
	// on a hit, so this fires only when that attack missed or was not a sneak.
	sneakNote := ""
	if strings.ToLower(class) == "rogue" {
		var sneakUsed bool
		db.QueryRow("SELECT COALESCE(sneak_attack_used, false) FROM characters WHERE id = $1", charID).Scan(&sneakUsed)
		if !sneakUsed && canSneakAttack(charID, weaponKey, hasAdvantage, hasDisadvantage, monsterTarget.ID) {
			sneakDice := getSneakAttackDice(level)
			sneakDmg := combatRollDamage(sneakDice, isNaturalCrit)
			weaponDmg += sneakDmg
			if isNaturalCrit {
				var diceCount int
				fmt.Sscanf(sneakDice, "%dd6", &diceCount)
				sneakNote = fmt.Sprintf(" (+%d Sneak Attack, %dd6)", sneakDmg, diceCount*2)
			} else {
				sneakNote = fmt.Sprintf(" (+%d Sneak Attack, %s)", sneakDmg, sneakDice)
			}
			db.Exec("UPDATE characters SET sneak_attack_used = true WHERE id = $1", charID)
		}
	}

	rawTotalDmg := weaponDmg
	appliedWeaponDmg := weaponDmg
	resistances := []string{}
	immunities := []string{}
	vulnerabilities := []string{}
	if monsterTarget.MonsterKey != "" && weaponDmg > 0 {
		wMod := applyMonsterDamageResistance(monsterTarget.MonsterKey, weaponDmg, weaponDamageType, false, strings.Contains(descLower, "silvered"))
		appliedWeaponDmg = wMod.FinalDamage
		resistances = append(resistances, wMod.Resistances...)
		immunities = append(immunities, wMod.Immunities...)
		vulnerabilities = append(vulnerabilities, wMod.Vulnerabilities...)
	}
	finalDamage := appliedWeaponDmg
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
	if isNaturalCrit {
		msg = fmt.Sprintf("Offhand attack with %s%s vs %s (AC %d): %d (nat 20 CRITICAL!)%s — HIT! Damage: %d %s%s%s%s. %s HP: %d → %d/%d%s",
			weaponName, profInfo, monsterTarget.Name, monsterAC, totalAttack, rollInfo, finalDamage, weaponDamageType, resistNote, twfNote, sneakNote, outcome.TargetName, outcome.HPBefore, outcome.HPAfter, outcome.MaxHP, defeatedSuffix)
	} else {
		msg = fmt.Sprintf("Offhand attack with %s%s vs %s (AC %d): %d to hit%s — HIT! Damage: %d %s%s%s%s. %s HP: %d → %d/%d%s",
			weaponName, profInfo, monsterTarget.Name, monsterAC, totalAttack, rollInfo, finalDamage, weaponDamageType, resistNote, twfNote, sneakNote, outcome.TargetName, outcome.HPBefore, outcome.HPAfter, outcome.MaxHP, defeatedSuffix)
	}

	resolution := map[string]interface{}{
		"combatant_id":   outcome.CombatantID,
		"target_id":      outcome.CombatantID,
		"target_name":    outcome.TargetName,
		"monster_key":    outcome.MonsterKey,
		"target_ac":      monsterAC,
		"weapon":         weaponName,
		"attack_kind":    "offhand_attack",
		"attack_roll":    totalAttack,
		"natural_roll":   attackRoll,
		"hit":            true,
		"critical":       isNaturalCrit,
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

// offhandAttackBlocker reports the first rule that stops an off-hand attack
// from being a legal attack at all (no Attack action yet, no light melee
// weapon). It returns "" when the attack can be rolled. handleAction uses it so
// an illegal off-hand attack fails before the combat action economy is charged,
// matching the class-gate behavior FR #92 established.
func offhandAttackBlocker(charID int, description, explicitWeapon, targetName string) string {
	var actionUsed bool
	db.QueryRow("SELECT COALESCE(action_used, false) FROM characters WHERE id = $1", charID).Scan(&actionUsed)
	if !actionUsed {
		return "Two-Weapon Fighting requires taking the Attack action first! Use 'attack' action with a light weapon, then 'offhand_attack' as a bonus action."
	}
	var equippedMainHand string
	db.QueryRow("SELECT COALESCE(equipped_main_hand, '') FROM characters WHERE id = $1", charID).Scan(&equippedMainHand)
	_, offKey, invKeys := loadCharacterOwnedWeapons(charID, equippedMainHand)
	var targetNames []string
	if strings.TrimSpace(targetName) != "" {
		targetNames = append(targetNames, targetName)
	}
	weaponKey := resolveAttackWeapon(explicitWeapon, description, targetNames, offKey, "", invKeys)
	weapon, hasWeapon := srdWeapons[weaponKey]
	if !hasWeapon {
		return "Offhand attack requires specifying a weapon (e.g., 'offhand_attack with dagger'). Light weapons: dagger, handaxe, shortsword, scimitar, sickle, light hammer."
	}
	if !containsProperty(weapon.Properties, "light") {
		return fmt.Sprintf("Two-Weapon Fighting requires a light weapon! %s is not light. Light weapons: dagger, handaxe, shortsword, scimitar, sickle, light hammer.", weapon.Name)
	}
	if weapon.Type != "melee" {
		return fmt.Sprintf("Two-Weapon Fighting requires melee weapons! %s is a ranged weapon.", weapon.Name)
	}
	return ""
}
