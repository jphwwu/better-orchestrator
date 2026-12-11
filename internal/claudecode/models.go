package claudecode

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ConfiguredModel returns the model field of Claude Code's user settings, the
// one a worker runs with, or "" when the settings name none and Claude Code
// picks its own default. Claude Code has no model catalog to list; this is
// all a start can know in advance.
func ConfiguredModel() (string, error) {
	config, err := configDirectory()
	if err != nil {
		return "", err
	}

	data, err := os.ReadFile(filepath.Join(config, "settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read Claude Code user settings: %w", err)
	}

	var user struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(data, &user) != nil {
		return "", errors.New("Claude Code user settings.json is not valid JSON")
	}
	return user.Model, nil
}
