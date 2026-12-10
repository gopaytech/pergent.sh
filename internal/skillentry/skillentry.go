// Package skillentry is how a skill list entry names its skill: a plain name
// is a skill of the global library, "team:name" a skill of the repository's
// owner team. It imports nothing, so any package may use it.
package skillentry

import "strings"

// TeamPrefix starts an entry that names an owner team's skill.
const TeamPrefix = "team:"

// Split is the plain name an entry names, and whether it is a team: entry.
func Split(entry string) (name string, team bool) {
	return strings.CutPrefix(entry, TeamPrefix)
}
