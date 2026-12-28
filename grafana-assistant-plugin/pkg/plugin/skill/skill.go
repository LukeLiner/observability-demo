// Package skill models user-configured agent skills and materializes them as
// ZCode SKILL.md files so the agent runtime discovers them at startup.
//
// ZCode discovers skills by scanning directory roots:
//   - user scope:   $HOME/.zcode/skills/<name>/SKILL.md
//   - project scope: <cwd>/.zcode/skills/<name>/SKILL.md
//
// The plugin backend redirects HOME to a writable temp dir (/tmp/zcode-home)
// for the agent-server subprocess, so writing to $HOME/.zcode/skills is the
// reliable, workspace-independent place to inject configured skills.
package skill

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Skill is a user-configured agent capability. Each skill becomes a single
// SKILL.md (YAML frontmatter + markdown body) the agent can activate.
type Skill struct {
	// Name is the unique skill identifier (also used as the directory name).
	Name string `json:"name"`
	// Description is a one-line summary surfaced to the agent for activation.
	Description string `json:"description"`
	// Instructions is the SKILL.md body: the guidance given to the agent.
	Instructions string `json:"instructions"`
}

// nameRe constrains skill names to filesystem-safe identifiers, mirroring
// ZCode's own validation (skill_invalid_name diagnostic).
var nameRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// WriteAll materializes every valid skill as
// $homeDir/.zcode/skills/<name>/SKILL.md. Incomplete or invalid skills are
// skipped so one bad entry can't break the whole session.
func WriteAll(skills []Skill, homeDir string) error {
	if len(skills) == 0 {
		return nil
	}
	root := filepath.Join(homeDir, ".zcode", "skills")
	for _, s := range skills {
		name := strings.TrimSpace(s.Name)
		if name == "" || !nameRe.MatchString(name) {
			continue
		}
		if strings.TrimSpace(s.Instructions) == "" {
			continue
		}
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create skill dir %s: %w", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(renderSKILL(s)), 0o644); err != nil {
			return fmt.Errorf("write SKILL.md for %s: %w", name, err)
		}
	}
	return nil
}

// renderSKILL renders a skill as a ZCode-compatible SKILL.md. The frontmatter
// must contain at least name + description (ZCode emits skill_missing_name /
// skill_missing_description diagnostics otherwise).
func renderSKILL(s Skill) string {
	desc := strings.ReplaceAll(strings.TrimSpace(s.Description), "\n", " ")
	if desc == "" {
		desc = s.Name
	}
	desc = strings.ReplaceAll(desc, `\`, `\\`)
	desc = strings.ReplaceAll(desc, `"`, `\"`)

	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("name: " + strings.TrimSpace(s.Name) + "\n")
	b.WriteString("description: \"" + desc + "\"\n")
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimSpace(s.Instructions))
	if !strings.HasSuffix(s.Instructions, "\n") {
		b.WriteString("\n")
	}
	return b.String()
}
