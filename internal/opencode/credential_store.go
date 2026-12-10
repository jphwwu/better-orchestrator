package opencode

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type loginFiles struct {
	database string
	legacy   string
}

func findLoginFiles(policy WorkerPolicy) (loginFiles, error) {
	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return loginFiles{}, errors.New("could not locate OpenCode provider credentials")
		}

		dataHome = filepath.Join(home, ".local", "share")
	}
	data := filepath.Join(dataHome, "opencode")
	name := os.Getenv("OPENCODE_DB")
	var login loginFiles
	if name != ":memory:" {
		if name == "" {
			name = "opencode.db"
		}

		if !filepath.IsAbs(name) {
			name = filepath.Join(data, name)
		}

		database, err := resolveLoginFile(policy, name, "database")
		if err != nil {
			return loginFiles{}, err
		}

		login.database = database
	}

	if policy.writing() || (name != ":memory:" && login.database == "") {
		legacy, err := resolveLoginFile(policy, filepath.Join(data, "auth.json"), "profile")
		if err != nil {
			return loginFiles{}, err
		}

		login.legacy = legacy
	}

	return login, nil
}

func resolveLoginFile(policy WorkerPolicy, path, kind string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("could not resolve the OpenCode credential %s", kind)
	}

	if policy.protectsCheckoutContaining(resolved) {
		return "", fmt.Errorf("move the OpenCode credential %s outside the worker checkouts", kind)
	}

	if info, err := os.Stat(resolved); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("the OpenCode credential %s must be a regular file", kind)
	}

	return resolved, nil
}

func (p WorkerPolicy) protectsCheckoutContaining(path string) bool {
	if p.writing() {
		return isWithin(p.SourceCheckout, path) || isWithin(filepath.Dir(p.Checkout), path)
	}

	return isWithin(p.Checkout, path)
}

func protectLoginFiles(login loginFiles) string {
	var profile strings.Builder
	if login.database != "" {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			fmt.Fprintf(&profile, "(deny file-read* (literal %s))\n", strconv.Quote(login.database+suffix))
		}
	}

	if login.legacy != "" {
		fmt.Fprintf(&profile, "(deny file-read* (literal %s))\n", strconv.Quote(login.legacy))
	}

	return profile.String()
}

type selectedCredential struct {
	ID            string          `json:"id"`
	IntegrationID string          `json:"integrationID"`
	Label         string          `json:"label"`
	Active        bool            `json:"active"`
	Value         json.RawMessage `json:"value"`
}

func nativeCredential(ctx context.Context, database, integration string) (selectedCredential, error) {
	// A single SQLite read transaction checks selection and returns only the
	// selected value, including when the user's native profile is using WAL.
	query := `
WITH candidates AS (
	SELECT id, label, value, active
	FROM credential
	WHERE integration_id = CAST(X'` + hex.EncodeToString([]byte(integration)) + `' AS TEXT)
), counts AS (
	SELECT COUNT(*) AS total, COUNT(CASE WHEN active = 1 THEN 1 END) AS active
	FROM candidates
)
SELECT counts.total, candidates.id, candidates.label, candidates.value
FROM counts
LEFT JOIN candidates ON counts.total = 1 OR (counts.active = 1 AND candidates.active = 1);`
	var rows []struct {
		Total int
		ID    string
		Label string
		Value string
	}
	if err := nativeCredentialQuery(ctx, database, query, &rows); err != nil {
		return selectedCredential{}, err
	}

	if len(rows) != 1 || (rows[0].Total != 0 && rows[0].ID == "") {
		return selectedCredential{}, errors.New("multiple OpenCode accounts are stored for the selected provider; select one with opencode auth switch")
	}

	row := rows[0]
	if row.Total == 0 {
		return selectedCredential{}, nil
	}

	if !json.Valid([]byte(row.Value)) {
		return selectedCredential{}, errors.New("the selected OpenCode credential is invalid; sign in again with opencode auth login")
	}

	return selectedCredential{ID: row.ID, IntegrationID: integration, Label: row.Label, Active: true, Value: json.RawMessage(row.Value)}, nil
}

func nativeCredentialQuery(ctx context.Context, database, query string, result any) error {
	command := exec.CommandContext(ctx, "/usr/bin/sqlite3", "-batch", "-init", os.DevNull,
		"-readonly", "-json", database, ".timeout 3000", query)
	command.Env = []string{"PATH=/usr/bin:/bin"}
	output, err := command.Output()
	if err != nil {
		return errors.New("could not read OpenCode credential metadata from SQLite; verify the native profile with OpenCode 2.4 or 2.5")
	}

	if len(bytes.TrimSpace(output)) != 0 && json.Unmarshal(output, result) != nil {
		return errors.New("could not interpret the OpenCode credential database")
	}

	return nil
}

func legacyCredentials(path string) (map[string]json.RawMessage, error) {
	if path == "" {
		return nil, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("could not read the OpenCode credential profile")
	}

	var entries map[string]json.RawMessage
	if json.Unmarshal(data, &entries) != nil || entries == nil {
		return nil, errors.New("could not interpret the OpenCode credential profile")
	}

	return entries, nil
}

func selectedLegacyCredential(entries map[string]json.RawMessage, integration string) (json.RawMessage, error) {
	var selected json.RawMessage
	for id, credential := range entries {
		if strings.TrimRight(id, "/") != integration {
			continue
		}

		if selected != nil {
			return nil, errors.New("multiple legacy OpenCode accounts match the selected provider; migrate them with OpenCode and select one with opencode auth switch")
		}

		selected = credential
	}

	return selected, nil
}
