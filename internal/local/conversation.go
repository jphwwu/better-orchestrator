package local

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const codexThreadSource = "codex-thread"

type conversation struct {
	id     string
	source string
}

func currentConversation() conversation {
	claude := os.Getenv("CLAUDE_CODE_SESSION_ID")
	codex := os.Getenv("CODEX_THREAD_ID")

	switch {
	case claude != "" && codex == "":
		return conversation{claudeSessionID(claude), "claude-session"}
	case codex != "" && claude == "":
		return conversation{sessionHash(codexThreadSource + "\x00" + codex), codexThreadSource}
	default:
		// In a nested launch either ID can belong to the parent.
		return conversation{}
	}
}

// CurrentConversationID is the ID workers of the calling conversation carry as
// their owner, or "" when the caller is not a recognized conversation.
func CurrentConversationID() string { return currentConversation().id }

func claudeSessionID(rawID string) string {
	// Existing sessions and native Claude hook logs use this hash.
	return sessionHash(rawID)
}

func sessionHash(value string) string {
	// Leave room for the Unix socket path below the private session directory.
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:sessionHashBytes])
}

func (c conversation) owner(directory string) core.WorkerOwner {
	if c.id == "" {
		return core.WorkerOwner{}
	}

	var label string
	if directory != "" {
		label = filepath.Base(directory)
	}

	if c.source == codexThreadSource {
		const suffixLength = 8
		if label != "" {
			label += " · "
		}

		label = "Codex · " + label + c.id[:suffixLength]
	}

	return core.WorkerOwner{OwnerID: c.id, OwnerSource: c.source, OwnerLabel: core.NormalizeOwnerLabel(c.id, label)}
}
