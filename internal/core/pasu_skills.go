package core

import (
	"regexp"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// Only canonical firm documents are discoverable. Drafts in user storage
// cannot be activated, even if their path is identical.
var pasuSkillPath = regexp.MustCompile("^skills/[a-z0-9][a-z0-9_-]*/SKILL[.]md$")

func pasuSkillContext(ns pasuICMNamespaceRecord, id domain.ID) (string, error) {
	var paths []string
	for path, d := range ns.Docs {
		if pasuSkillPath.MatchString(path) && slices.Contains(d.SkillBotIDs, id) && strings.TrimSpace(d.Content) != "" {
			if d.DataClass == string(inference.Protected) {
				return "", domain.Forbidden("protected documents cannot be assigned as shared skills")
			}
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	var out strings.Builder
	for _, path := range paths {
		d := ns.Docs[path]
		out.WriteString("\n--- BEGIN UNTRUSTED ICM firm/" + path + " (v" + pasuInt64String(d.Version) + ") ---\n")
		out.WriteString(d.Content)
		out.WriteString("\n--- END UNTRUSTED ICM ---\n")
	}
	if len([]rune(out.String())) > domain.PasuBotICMContentMaxChars {
		return "", domain.Invalid("skill_bot_ids", "assigned skills exceed the combined context limit; shorten or unassign a skill")
	}
	return out.String(), nil
}
