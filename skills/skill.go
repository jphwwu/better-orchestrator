// Package skills embeds the public coordination skill in the build that ships it.
package skills

import _ "embed"

//go:embed use-better-orchestrator/SKILL.md
var Markdown []byte
