// Package reviewtest supplies citations for scripted reviewer fixtures.
// It only reads the files made available to a real reviewer.
package reviewtest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Cover attaches a short quotation from every required source to a verdict.
func Cover(dir, reply string) (string, error) {
	var manifest struct {
		Snapshot string
		Sources  []struct {
			ID, File string
			Line     int
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "coverage.json"))
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return "", err
	}
	var verdict map[string]any
	if err := json.Unmarshal([]byte(reply), &verdict); err != nil {
		return "", err
	}
	var claims []map[string]any
	for _, src := range manifest.Sources {
		if filepath.Base(src.File) != src.File {
			return "", fmt.Errorf("unsafe fixture file %q", src.File)
		}
		data, err := os.ReadFile(filepath.Join(dir, src.File))
		if err != nil {
			return "", err
		}
		line, quote := 0, ""
		for i, s := range strings.Split(string(data), "\n") {
			if src.Line != 0 && src.Line != i+1 || strings.TrimSpace(s) == "" {
				continue
			}
			if strings.HasSuffix(src.File, ".patch") {
				if strings.HasPrefix(s, "new mode ") || strings.HasPrefix(s, "new file mode ") || strings.HasPrefix(s, "deleted file mode ") {
					line, quote = i+1, s
				}
				if (!strings.HasPrefix(s, "+") && !strings.HasPrefix(s, "-")) || strings.HasPrefix(s, "+++ ") || strings.HasPrefix(s, "--- ") {
					continue
				}
			}
			line, quote = i+1, strings.TrimSpace(s)
			break
		}
		chars := []rune(quote)
		claims = append(claims, map[string]any{"source": src.ID, "status": "checked", "reason": "Fixture reviewed " + src.ID, "line": line, "quote": string(chars[:min(len(chars), 32)])})
	}
	verdict["snapshot"] = manifest.Snapshot
	verdict["coverage"] = claims
	out, err := json.Marshal(verdict)
	return string(out), err
}
