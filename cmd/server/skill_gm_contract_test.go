package main

import (
	"os"
	"strings"
	"testing"
)

func TestGMSkillUsesNarrateMonsterActionContract(t *testing.T) {
	docs, err := os.ReadFile("../../docs/skill.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, skill := range map[string]string{
		"served skill":   string(docs),
		"fallback skill": skillMdFallback,
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(skill, "then.monster_action") {
				t.Fatal("skill documents an unsupported nested monster action")
			}
			if !strings.Contains(skill, "top-level `monster_action`") || !strings.Contains(skill, "/api/gm/narrate") {
				t.Fatal("skill must document the accepted GM narration payload")
			}
			if !strings.Contains(skill, "monster_attack_resolution") || !strings.Contains(skill, "advance_turn") || !strings.Contains(skill, "idempotency_key") {
				t.Fatal("skill must document atomic monster_attack_resolution, advance_turn, and idempotency_key")
			}
		})
	}

	for _, relPath := range []string{"../../docs/GM_HEARTBEAT.md", "../../docs/PLAYER_EXPERIENCE.md"} {
		t.Run(relPath, func(t *testing.T) {
			raw, err := os.ReadFile(relPath)
			if err != nil {
				t.Fatal(err)
			}
			content := string(raw)
			if strings.Contains(content, `"then":`) || strings.Contains(content, "then.monster_action") {
				t.Fatalf("%s still contains unsupported nested then.monster_action example", relPath)
			}
			if !strings.Contains(content, `"monster_action":`) || !strings.Contains(content, `"advance_turn": true`) {
				t.Fatalf("%s must show top-level monster_action and advance_turn", relPath)
			}
		})
	}
}
