package githubpr

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGitHubCLIUsesFixedHostAndReadQuery(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
[ "$*" = "api graphql --hostname github.com --method POST --include --input -" ] || exit 1
[ "$GH_PROMPT_DISABLED" = "1" ] && [ -z "$GH_DEBUG" ] || exit 2
IFS= read -r payload
case "$payload" in
  '{"query":"query '*'","variables":{"name":"fixture"}}') ;;
  *) exit 3 ;;
esac
printf 'HTTP/2.0 200 OK\r\nContent-Type: application/json\r\n\r\n'
printf '%s' '{"data":{"repository":{"name":"fixture"}}}'
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("GH_DEBUG", "api")
	var data struct {
		Repository struct {
			Name string `json:"name"`
		} `json:"repository"`
	}

	got := CLI().Query(t.Context(), "query { repository { name } }", map[string]any{"name": "fixture"}, &data)
	if got != Observed || data.Repository.Name != "fixture" {
		t.Fatalf("GitHub CLI fixture returned %q, %+v", got, data)
	}
}
