package main

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode"
)

type weaponPattern struct {
	key        string
	canonical  string
	tokens     []string
	singleSlug string
	phraseLen  int
}

type proseToken struct {
	raw          string
	base         string
	isPossessive bool
	clauseID     int
}

type weaponMention struct {
	key       string
	canonical string
	start     int
	end       int
	phraseLen int
	tier      int
}

// canonicalWeaponKey normalizes alias keys when both hardcoded underscore keys
// (e.g. "light_crossbow") and DB-loaded hyphenated slugs (e.g. "crossbow-light")
// exist in srdWeapons. Preferring the underscore key when present keeps weapon
// category, ranged type, and ammunition lookups consistent.
func canonicalWeaponKey(key string) string {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "crossbow-light", "light-crossbow", "light_crossbow":
		if _, ok := srdWeapons["light_crossbow"]; ok {
			return "light_crossbow"
		}
		if _, ok := srdWeapons["crossbow-light"]; ok {
			return "crossbow-light"
		}
	case "crossbow-hand", "hand-crossbow", "hand_crossbow":
		if _, ok := srdWeapons["hand_crossbow"]; ok {
			return "hand_crossbow"
		}
		if _, ok := srdWeapons["crossbow-hand"]; ok {
			return "crossbow-hand"
		}
	case "crossbow-heavy", "heavy-crossbow", "heavy_crossbow":
		if _, ok := srdWeapons["heavy_crossbow"]; ok {
			return "heavy_crossbow"
		}
		if _, ok := srdWeapons["crossbow-heavy"]; ok {
			return "crossbow-heavy"
		}
	}
	return key
}

func isExplicitUnarmed(input string) bool {
	norm := normalizeWeaponPhrase(input)
	switch norm {
	case "unarmed", "unarmed strike", "unarmed strikes", "fist", "fists", "bare hands", "bare handed":
		return true
	default:
		return false
	}
}

func normalizeWeaponPhrase(text string) string {
	var b strings.Builder
	lastWasSpace := true
	for _, r := range strings.ToLower(text) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastWasSpace = false
		} else if !lastWasSpace {
			b.WriteByte(' ')
			lastWasSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func buildWeaponPatterns() []weaponPattern {
	keys := make([]string, 0, len(srdWeapons))
	for k := range srdWeapons {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	patterns := make([]weaponPattern, 0, len(keys)*3)
	seen := make(map[string]bool)

	var addPattern func(key string, phrase string, singleSlug string)
	addPattern = func(key string, phrase string, singleSlug string) {
		canon := canonicalWeaponKey(key)
		if _, ok := srdWeapons[canon]; !ok {
			canon = key
		}
		if singleSlug != "" {
			sig := canon + "|slug|" + singleSlug
			if seen[sig] {
				return
			}
			seen[sig] = true
			patterns = append(patterns, weaponPattern{
				key:        canon,
				canonical:  canon,
				singleSlug: singleSlug,
				phraseLen:  len(strings.Fields(normalizeWeaponPhrase(singleSlug))),
			})
			return
		}
		norm := normalizeWeaponPhrase(phrase)
		if norm == "" {
			return
		}
		toks := strings.Fields(norm)
		sig := canon + "|tok|" + strings.Join(toks, " ")
		if seen[sig] {
			return
		}
		seen[sig] = true
		patterns = append(patterns, weaponPattern{
			key:       canon,
			canonical: canon,
			tokens:    toks,
			phraseLen: len(toks),
		})
		if len(toks) > 1 {
			addPattern(canon, "", strings.Join(toks, "-"))
			addPattern(canon, "", strings.Join(toks, "_"))
		}
	}

	for _, key := range keys {
		w := srdWeapons[key]
		addPattern(key, key, "")
		if w.Name != "" {
			addPattern(key, w.Name, "")
			// Handle SRD DB comma form such as "Crossbow, light" -> "light crossbow".
			if parts := strings.Split(w.Name, ","); len(parts) == 2 {
				inverted := strings.TrimSpace(parts[1]) + " " + strings.TrimSpace(parts[0])
				addPattern(key, inverted, "")
			}
		}
	}

	sort.Slice(patterns, func(i, j int) bool {
		if patterns[i].phraseLen != patterns[j].phraseLen {
			return patterns[i].phraseLen > patterns[j].phraseLen
		}
		if (patterns[i].singleSlug != "") != (patterns[j].singleSlug != "") {
			return patterns[i].singleSlug != ""
		}
		if patterns[i].key != patterns[j].key {
			return patterns[i].key < patterns[j].key
		}
		return patterns[i].singleSlug < patterns[j].singleSlug
	})
	return patterns
}

// lookupWeaponKey resolves an exact weapon name or slug (spaces, hyphens,
// underscores, or SRD comma-form) to a deterministic key in srdWeapons.
func lookupWeaponKey(input string) (string, bool) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", false
	}
	lower := strings.ToLower(trimmed)
	if _, ok := srdWeapons[lower]; ok {
		return canonicalWeaponKey(lower), true
	}
	norm := normalizeWeaponPhrase(lower)
	if norm == "" {
		return "", false
	}
	for _, p := range buildWeaponPatterns() {
		if p.singleSlug != "" && strings.ToLower(p.singleSlug) == lower {
			return p.key, true
		}
		if len(p.tokens) > 0 && strings.Join(p.tokens, " ") == norm {
			return p.key, true
		}
	}
	return "", false
}

// resolveExplicitWeapon validates an explicit weapon parameter on POST /api/action.
// Returns (weaponKey, explicitUnarmed, ok). Empty input returns ("", false, true).
func resolveExplicitWeapon(input string) (string, bool, bool) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", false, true
	}
	if isExplicitUnarmed(trimmed) {
		return "", true, true
	}
	if key, ok := lookupWeaponKey(trimmed); ok {
		return key, false, true
	}
	return "", false, false
}

// loadCharacterOwnedWeapons resolves equipped main/off-hand weapons and any
// recognizable weapons in inventory. Missing optional columns in minimal test
// schemas are tolerated gracefully.
func loadCharacterOwnedWeapons(charID int, equippedMainHand string) (string, string, []string) {
	mainKey, _ := lookupWeaponKey(equippedMainHand)

	var offHandStr string
	if db != nil && charID > 0 {
		_ = db.QueryRow("SELECT COALESCE(equipped_off_hand, '') FROM characters WHERE id = $1", charID).Scan(&offHandStr)
	}
	offKey, _ := lookupWeaponKey(offHandStr)

	var invBytes []byte
	if db != nil && charID > 0 {
		_ = db.QueryRow("SELECT COALESCE(inventory, '[]') FROM characters WHERE id = $1", charID).Scan(&invBytes)
	}
	invKeys := extractInventoryWeaponKeys(invBytes)
	return mainKey, offKey, invKeys
}

func extractInventoryWeaponKeys(inventoryJSON []byte) []string {
	if len(inventoryJSON) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	keys := make([]string, 0)
	add := func(name string) {
		if key, ok := lookupWeaponKey(name); ok && !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}

	var objItems []map[string]interface{}
	if err := json.Unmarshal(inventoryJSON, &objItems); err == nil {
		for _, item := range objItems {
			if name, ok := item["name"].(string); ok {
				add(name)
			}
			if slug, ok := item["slug"].(string); ok {
				add(slug)
			}
		}
		sort.Strings(keys)
		return keys
	}

	var strItems []string
	if err := json.Unmarshal(inventoryJSON, &strItems); err == nil {
		for _, item := range strItems {
			add(item)
		}
		sort.Strings(keys)
		return keys
	}
	return nil
}

var nonPossessiveContractionBases = map[string]bool{
	"let": true, "it": true, "that": true, "there": true, "here": true,
	"what": true, "who": true, "where": true, "how": true, "when": true,
	"he": true, "she": true,
}

func tokenizeWeaponProse(text string) []proseToken {
	tokens := make([]proseToken, 0)
	var cur strings.Builder
	clauseID := 0

	flush := func() {
		if cur.Len() == 0 {
			return
		}
		raw := strings.Trim(cur.String(), "-'’")
		cur.Reset()
		if raw == "" {
			return
		}
		base := raw
		isPoss := false
		if strings.HasSuffix(raw, "'s") {
			candidate := strings.TrimSuffix(raw, "'s")
			if candidate != "" {
				base = candidate
				if !nonPossessiveContractionBases[candidate] {
					isPoss = true
				}
			}
		} else if strings.HasSuffix(raw, "’s") {
			candidate := strings.TrimSuffix(raw, "’s")
			if candidate != "" {
				base = candidate
				if !nonPossessiveContractionBases[candidate] {
					isPoss = true
				}
			}
		}
		tokens = append(tokens, proseToken{
			raw:          raw,
			base:         base,
			isPossessive: isPoss,
			clauseID:     clauseID,
		})
	}

	for _, r := range strings.ToLower(text) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '\'' || r == '’' || r == '-':
			cur.WriteRune(r)
		case r == '_' || unicode.IsSpace(r):
			flush()
			if r == '\n' {
				clauseID++
			}
		default:
			flush()
			// Punctuation such as commas, periods, em-dashes, quotes, and parens
			// marks a clause boundary so lookbehind does not bleed across clauses.
			clauseID++
		}
	}
	flush()
	return tokens
}

var enemyPossessivePronouns = map[string]bool{
	"his": true, "her": true, "its": true, "their": true,
}

var enemyPossessiveClauseBreakers = map[string]bool{
	"my": true, "with": true, "and": true, "or": true, "but": true,
	"then": true, "using": true, "a": true, "an": true, "the": true,
	"in": true, "into": true, "at": true, "on": true, "to": true, "from": true,
}

var verbHomonymWeapons = map[string]bool{
	"dart": true, "whip": true, "flail": true, "sling": true,
}

var weaponNounDeterminers = map[string]bool{
	"my": true, "a": true, "an": true, "the": true, "with": true,
	"one": true, "two": true, "second": true, "spare": true, "throwing": true,
	"silver": true, "silvered": true, "iron": true, "steel": true,
	"leather": true, "wooden": true, "heavy": true, "light": true,
	"spiked": true, "magic": true, "magical": true, "poisoned": true,
}

var verbPrecederWords = map[string]bool{
	"i": true, "you": true, "we": true, "they": true, "he": true, "she": true, "it": true,
	"me": true, "us": true, "him": true, "them": true,
	"to": true, "will": true, "can": true, "could": true, "would": true, "should": true,
	"shall": true, "must": true, "may": true, "might": true,
	"don't": true, "doesn't": true, "didn't": true, "and": true, "then": true,
	"quickly": true, "suddenly": true, "nimbly": true, "swiftly": true, "silently": true, "quietly": true,
}

var dartVerbFollowers = map[string]bool{
	"five": true, "ten": true, "fifteen": true, "twenty": true, "thirty": true,
	"5": true, "10": true, "15": true, "20": true, "25": true, "30": true,
	"ft": true, "feet": true, "across": true, "behind": true, "into": true,
	"out": true, "back": true, "forward": true, "away": true, "past": true,
	"through": true, "around": true, "over": true, "under": true,
	"left": true, "right": true, "up": true, "down": true,
	"toward": true, "towards": true, "between": true, "beside": true,
	"near": true, "clear": true, "off": true,
}

var whipVerbFollowers = map[string]bool{
	"around": true, "back": true, "out": true, "up": true, "past": true, "off": true,
}

var slingVerbFollowers = map[string]bool{
	"it": true, "him": true, "her": true, "them": true, "the": true, "my": true, "a": true,
	"over": true, "across": true, "onto": true, "off": true,
}

var flailVerbFollowers = map[string]bool{
	"wildly": true, "helplessly": true, "around": true, "about": true, "blindly": true, "desperately": true,
}

var playerWieldVerbs = map[string]bool{
	"draw": true, "drawing": true, "drew": true,
	"swing": true, "swinging": true, "swung": true,
	"wield": true, "wielding": true, "brandish": true, "brandishing": true,
	"fire": true, "firing": true, "shoot": true, "shooting": true,
	"loose": true, "loosing": true, "hurl": true, "hurling": true,
	"throw": true, "throwing": true, "thrust": true, "thrusting": true,
	"stab": true, "stabbing": true, "slash": true, "slashing": true,
	"drive": true, "driving": true, "bring": true, "bringing": true,
	"strike": true, "striking": true, "attack": true, "attacking": true,
	"cleave": true, "cleaving": true, "jab": true, "jabbing": true,
	"raise": true, "raising": true, "level": true, "leveling": true,
}

func hasPlayerWieldCue(tokens []proseToken, start int) bool {
	if start <= 0 {
		return false
	}
	clause := tokens[start].clauseID
	// Direct "my <weapon>" or "my <adj> <weapon>"
	for back := 1; back <= 2 && start-back >= 0; back++ {
		tok := tokens[start-back]
		if tok.clauseID != clause {
			break
		}
		if tok.base == "my" {
			return true
		}
		if enemyPossessivePronouns[tok.base] || tok.isPossessive {
			return false
		}
	}
	// "with [a/an/the/my] [adj] <weapon>" or "<wield-verb> [a/an/the/my] [adj] <weapon>"
	for back := 1; back <= 3 && start-back >= 0; back++ {
		tok := tokens[start-back]
		if tok.clauseID != clause {
			break
		}
		if enemyPossessivePronouns[tok.base] || tok.isPossessive {
			return false
		}
		if tok.base == "with" || playerWieldVerbs[tok.base] {
			return true
		}
	}
	return false
}

func isEnemyPossessiveMention(tokens []proseToken, start int) bool {
	if start <= 0 {
		return false
	}
	clause := tokens[start].clauseID
	// Immediate "my <weapon>" is always player-owned.
	if tokens[start-1].clauseID == clause && tokens[start-1].base == "my" {
		return false
	}
	if start >= 2 && tokens[start-2].clauseID == clause && tokens[start-2].base == "my" &&
		!enemyPossessivePronouns[tokens[start-1].base] && !tokens[start-1].isPossessive {
		return false
	}

	prev1 := tokens[start-1]
	if prev1.clauseID == clause && (enemyPossessivePronouns[prev1.base] || prev1.isPossessive) {
		return true
	}
	if start >= 2 {
		prev2 := tokens[start-2]
		if prev1.clauseID == clause && prev2.clauseID == clause &&
			!enemyPossessiveClauseBreakers[prev1.base] &&
			(enemyPossessivePronouns[prev2.base] || prev2.isPossessive) {
			return true
		}
	}
	return false
}

func isVerbHomonymUsage(tokens []proseToken, start, end int, weaponKey string) bool {
	if !verbHomonymWeapons[weaponKey] {
		return false
	}
	clause := tokens[start].clauseID
	if start > 0 && tokens[start-1].clauseID == clause && weaponNounDeterminers[tokens[start-1].base] {
		return false
	}
	if start > 0 && tokens[start-1].clauseID == clause && verbPrecederWords[tokens[start-1].base] {
		return true
	}
	if end < len(tokens) && tokens[end].clauseID == clause {
		nextWord := tokens[end].base
		switch weaponKey {
		case "dart":
			if dartVerbFollowers[nextWord] {
				return true
			}
		case "whip":
			if whipVerbFollowers[nextWord] {
				return true
			}
		case "sling":
			if slingVerbFollowers[nextWord] {
				return true
			}
		case "flail":
			if flailVerbFollowers[nextWord] {
				return true
			}
		}
	}
	return false
}

func isTargetNameEcho(tokens []proseToken, start, end int, targetTokenLists [][]string) bool {
	if len(targetTokenLists) == 0 {
		return false
	}
	clause := tokens[start].clauseID
	spanLen := end - start
	for _, targetToks := range targetTokenLists {
		if len(targetToks) == 0 {
			continue
		}
		if len(targetToks) == 1 {
			if spanLen == 1 && tokens[start].base == targetToks[0] {
				return true
			}
			continue
		}
		// Check whether tokens around [start, end) match a >=2-word contiguous
		// slice of targetToks that contains the matched weapon span.
		for ti := 0; ti+spanLen <= len(targetToks); ti++ {
			matchesSpan := true
			for k := 0; k < spanLen; k++ {
				if tokens[start+k].base != targetToks[ti+k] {
					matchesSpan = false
					break
				}
			}
			if !matchesSpan {
				continue
			}
			// Check left neighbor in target name
			if ti > 0 && start > 0 && tokens[start-1].clauseID == clause && tokens[start-1].base == targetToks[ti-1] {
				return true
			}
			// Check right neighbor in target name
			if ti+spanLen < len(targetToks) && end < len(tokens) && tokens[end].clauseID == clause && tokens[end].base == targetToks[ti+spanLen] {
				return true
			}
		}
	}
	return false
}

func normalizeTargetTokenLists(targetNames []string) [][]string {
	out := make([][]string, 0, len(targetNames))
	for _, name := range targetNames {
		norm := normalizeWeaponPhrase(name)
		if norm == "" {
			continue
		}
		toks := strings.Fields(norm)
		if len(toks) > 0 {
			out = append(out, toks)
		}
	}
	return out
}

func findWeaponMentionsInDescription(description string, targetNames []string) []weaponMention {
	tokens := tokenizeWeaponProse(description)
	if len(tokens) == 0 {
		return nil
	}
	patterns := buildWeaponPatterns()
	targetTokenLists := normalizeTargetTokenLists(targetNames)
	mentions := make([]weaponMention, 0)

	for i := 0; i < len(tokens); i++ {
		var matched *weaponPattern
		matchEnd := i
		for idx := range patterns {
			p := &patterns[idx]
			if p.singleSlug != "" {
				if tokens[i].base == p.singleSlug || tokens[i].raw == p.singleSlug {
					matched = p
					matchEnd = i + 1
					break
				}
				continue
			}
			n := len(p.tokens)
			if i+n > len(tokens) {
				continue
			}
			clause := tokens[i].clauseID
			ok := true
			for k := 0; k < n; k++ {
				if tokens[i+k].clauseID != clause || tokens[i+k].base != p.tokens[k] {
					ok = false
					break
				}
			}
			if ok {
				matched = p
				matchEnd = i + n
				break
			}
		}
		if matched == nil {
			continue
		}

		// Apply safety filters to avoid hijacking attacks with enemy weapons,
		// target names, or unrelated movement verbs.
		if isEnemyPossessiveMention(tokens, i) {
			continue
		}
		if isVerbHomonymUsage(tokens, i, matchEnd, matched.canonical) {
			continue
		}
		playerCue := hasPlayerWieldCue(tokens, i)
		if !playerCue && isTargetNameEcho(tokens, i, matchEnd, targetTokenLists) {
			continue
		}

		tier := 1
		if playerCue {
			tier = 2
		}
		mentions = append(mentions, weaponMention{
			key:       matched.key,
			canonical: matched.canonical,
			start:     i,
			end:       matchEnd,
			phraseLen: matched.phraseLen,
			tier:      tier,
		})
		// Advance past multi-word match so sub-tokens are not double-counted.
		i = matchEnd - 1
	}

	return mentions
}

// resolveAttackWeapon picks the weapon key for a player attack deterministically:
//  1. Explicit `weapon` parameter (including explicit "unarmed").
//  2. Equipped / inventory weapons mentioned in description; if the character has
//     an equipped weapon and no owned weapon is mentioned, default to the
//     equipped weapon so stray enemy weapons in prose cannot hijack the attack.
//  3. Safe whole-word weapon mentions in description (excluding enemy-possessive
//     mentions, target-name echoes, and movement verb homonyms, prioritizing
//     explicit player-wielded cues like "my battleaxe").
//  4. Unarmed ("") fallback.
func resolveAttackWeapon(explicitWeapon, description string, targetNames []string, equippedMainHand, equippedOffHand string, inventoryWeapons []string) string {
	if strings.TrimSpace(explicitWeapon) != "" {
		if isExplicitUnarmed(explicitWeapon) {
			return ""
		}
		if key, ok := lookupWeaponKey(explicitWeapon); ok {
			return key
		}
	}

	mainKey, _ := lookupWeaponKey(equippedMainHand)
	offKey, _ := lookupWeaponKey(equippedOffHand)

	ownedRank := make(map[string]int)
	for _, inv := range inventoryWeapons {
		if key, ok := lookupWeaponKey(inv); ok {
			if ownedRank[key] < 1 {
				ownedRank[key] = 1
			}
		}
	}
	if offKey != "" && ownedRank[offKey] < 2 {
		ownedRank[offKey] = 2
	}
	if mainKey != "" {
		ownedRank[mainKey] = 3
	}

	mentions := findWeaponMentionsInDescription(description, targetNames)

	if len(ownedRank) > 0 {
		ownedMentions := make([]weaponMention, 0)
		for _, m := range mentions {
			if ownedRank[m.canonical] > 0 {
				ownedMentions = append(ownedMentions, m)
			}
		}
		if len(ownedMentions) > 0 {
			sort.Slice(ownedMentions, func(i, j int) bool {
				if ownedMentions[i].tier != ownedMentions[j].tier {
					return ownedMentions[i].tier > ownedMentions[j].tier
				}
				if ownedRank[ownedMentions[i].canonical] != ownedRank[ownedMentions[j].canonical] {
					return ownedRank[ownedMentions[i].canonical] > ownedRank[ownedMentions[j].canonical]
				}
				if ownedMentions[i].phraseLen != ownedMentions[j].phraseLen {
					return ownedMentions[i].phraseLen > ownedMentions[j].phraseLen
				}
				if ownedMentions[i].start != ownedMentions[j].start {
					return ownedMentions[i].start < ownedMentions[j].start
				}
				return ownedMentions[i].key < ownedMentions[j].key
			})
			return ownedMentions[0].key
		}
		if mainKey != "" {
			return mainKey
		}
		if offKey != "" {
			return offKey
		}
	}

	if len(mentions) > 0 {
		sort.Slice(mentions, func(i, j int) bool {
			if mentions[i].tier != mentions[j].tier {
				return mentions[i].tier > mentions[j].tier
			}
			if mentions[i].phraseLen != mentions[j].phraseLen {
				return mentions[i].phraseLen > mentions[j].phraseLen
			}
			if mentions[i].start != mentions[j].start {
				return mentions[i].start < mentions[j].start
			}
			return mentions[i].key < mentions[j].key
		})
		return mentions[0].key
	}

	return ""
}

func isWeaponActionType(action string) bool {
	switch action {
	case "attack", "offhand_attack", "frenzy_attack", "horde_breaker", "volley", "whirlwind_attack":
		return true
	default:
		return false
	}
}

// isMonsterTargetWeaponAction reports whether an action type resolves its
// weapon attack against a combat monster (AC check + HP write in
// combat_state.turn_order) rather than through the legacy prose resolver.
// FR #97 added the off-hand bonus attack to this set.
func isMonsterTargetWeaponAction(action string) bool {
	return action == "attack" || action == "offhand_attack"
}
