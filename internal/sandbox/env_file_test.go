//go:build darwin

package sandbox

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// envFileHome sets HOME to a fixture home directory and returns it resolved.
func envFileHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	return home
}

// writeEnvFile writes contents to path with mode 0600 and returns the path.
func writeEnvFile(t *testing.T, path, contents string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEnvFileLoadsKeyValueLinesAndComments(t *testing.T) {
	home := envFileHome(t)
	path := writeEnvFile(t, filepath.Join(home, "work", "db.env"),
		"# test database\n\nDB_URL=jdbc:postgresql://localhost:5432/test?ssl=false\nDB_USER=tester\nDB_PASSWORD= \"quoted stays\" $HOME\n")

	resolved, err := ResolveEnvFile(path, EnvFileRules{})
	if err != nil {
		t.Fatal(err)
	}
	contents, err := LoadEnvFile(resolved, EnvFileRules{})
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"DB_URL=jdbc:postgresql://localhost:5432/test?ssl=false", "DB_USER=tester", `DB_PASSWORD= "quoted stays" $HOME`}
	if strings.Join(contents.Variables, "\n") != strings.Join(want, "\n") {
		t.Fatalf("variables = %q, want %q", contents.Variables, want)
	}
}

func TestEnvFileRefusesKeysThatChangeHowProgramsRun(t *testing.T) {
	home := envFileHome(t)
	for _, key := range []string{
		"PATH", "DYLD_INSERT_LIBRARIES", "LD_PRELOAD", "GIT_DIR", "GIT_CONFIG_GLOBAL", "MAVEN_ARGS", "MAVEN_SKIP_RC",
		"JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS", "NODE_OPTIONS", "MAVEN_OPTS", "GRADLE_OPTS",
		"TMPDIR", "HOME", "GOCACHE", "XDG_CONFIG_HOME", "OPENSSL_CONF", "TMPPREFIX", "BASH_ENV", "ENV", "ZDOTDIR",
		"SHELL", "IFS", "PYTHONPATH", "PYTHONSTARTUP", "PERL5OPT", "RUBYOPT", "CLASSPATH", "JAVA_HOME", "LANG",
	} {
		path := writeEnvFile(t, filepath.Join(home, "work", "db.env"), "DB_USER=tester\n"+key+"=value-of-the-key\n")
		_, err := LoadEnvFile(path, EnvFileRules{})
		if err == nil || !strings.Contains(err.Error(), "the key "+key+" is refused") {
			t.Errorf("%s: err = %v", key, err)
		}
		if err != nil && strings.Contains(err.Error(), "value-of-the-key") {
			t.Errorf("%s: the refusal names the value: %v", key, err)
		}
	}
}

func TestEnvFileRefusesLinesOutsideTheFormat(t *testing.T) {
	home := envFileHome(t)
	for name, test := range map[string]struct{ contents, rule string }{
		"export":     {"export DB_USER=tester\n", "line 1 starts with export"},
		"bad key":    {"DB-USER=tester\n", "line 1 has no valid key"},
		"digit key":  {"1DB=tester\n", "line 1 has no valid key"},
		"multi-line": {"DB_PASSWORD=\"first\nsecond line\"\n", "line 2 is not KEY=VALUE"},
		"duplicate":  {"DB_USER=a\nDB_USER=b\n", "line 2 repeats the key DB_USER"},
		"nul":        {"DB_USER=a\x00b\n", "line 1 contains a NUL byte"},
	} {
		path := writeEnvFile(t, filepath.Join(home, "work", "db.env"), test.contents)
		_, err := LoadEnvFile(path, EnvFileRules{})
		if err == nil || !strings.Contains(err.Error(), test.rule) {
			t.Errorf("%s: err = %v, want %q", name, err, test.rule)
		}
		if err != nil && strings.Contains(err.Error(), "second line") {
			t.Errorf("%s: the refusal names the content: %v", name, err)
		}
	}
}

func TestEnvFileRefusesAFileOverTheSizeLimit(t *testing.T) {
	home := envFileHome(t)
	line := "DB_USER=" + strings.Repeat("x", 1000) + "\n"
	path := writeEnvFile(t, filepath.Join(home, "work", "db.env"), strings.Repeat(line, MaxEnvFileBytes/len(line)+1))

	_, err := LoadEnvFile(path, EnvFileRules{})
	if err == nil || !strings.Contains(err.Error(), "larger than 64 KiB") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveEnvFileRefusesPathsWithTheRuleNamed(t *testing.T) {
	home := envFileHome(t)
	state := filepath.Join(home, "state")
	worktree := filepath.Join(state, "worktrees", "worker_1")
	ssh := writeEnvFile(t, filepath.Join(home, ".ssh", "id.env"), "DB_USER=tester\n")
	linkToSSH := filepath.Join(home, "work", "ssh.env")
	if err := os.MkdirAll(filepath.Dir(linkToSSH), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ssh, linkToSSH); err != nil {
		t.Fatal(err)
	}
	groupWritable := writeEnvFile(t, filepath.Join(home, "work", "group.env"), "DB_USER=tester\n")
	if err := os.Chmod(groupWritable, 0620); err != nil {
		t.Fatal(err)
	}
	rules := EnvFileRules{
		StateDirectories: []string{state},
		Refused:          []RefusedDirectory{{Path: worktree, Reason: "it is inside the worker's worktree, which the worker can write"}},
	}

	for name, test := range map[string]struct{ path, rule string }{
		"home":           {home, "it is the home directory"},
		".config":        {writeEnvFile(t, filepath.Join(home, ".config", "db.env"), "A=b\n"), "below the dot entry ~/.config"},
		".zshrc":         {writeEnvFile(t, filepath.Join(home, ".zshrc"), "A=b\n"), "below the dot entry ~/.zshrc"},
		".ssh":           {ssh, "below the dot entry ~/.ssh"},
		"link to .ssh":   {linkToSSH, "below the dot entry ~/.ssh"},
		"state":          {writeEnvFile(t, filepath.Join(state, "db.env"), "A=b\n"), "the service's state directory"},
		"worktree":       {writeEnvFile(t, filepath.Join(worktree, "db.env"), "A=b\n"), "inside the worker's worktree"},
		"other owner":    {"/private/etc/hosts", "not owned by you"},
		"group-writable": {groupWritable, "writable by group or other"},
		"relative":       {"db.env", "must be an absolute path"},
		"missing":        {filepath.Join(home, "work", "missing.env"), "does not exist"},
		"directory":      {filepath.Join(home, "work"), "not a regular file"},
	} {
		_, err := ResolveEnvFile(test.path, rules)
		if err == nil || !strings.Contains(err.Error(), test.rule) {
			t.Errorf("%s: err = %v, want %q", name, err, test.rule)
		}
		if err != nil && !strings.Contains(err.Error(), "env file") {
			t.Errorf("%s: the refusal does not say it is about the env file: %v", name, err)
		}
	}
}

func TestResolveEnvFileRefusesAFileLinkedIntoASecretStore(t *testing.T) {
	home := envFileHome(t)
	dotfiles := writeEnvFile(t, filepath.Join(home, "dotfiles", "ssh", "config.env"), "DB_USER=tester\n")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(dotfiles), filepath.Join(home, ".ssh", "linked")); err != nil {
		t.Fatal(err)
	}

	_, err := ResolveEnvFile(dotfiles, EnvFileRules{})
	if err == nil || !strings.Contains(err.Error(), "secret store") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadEnvFileRefusesAFileReplacedByALink(t *testing.T) {
	home := envFileHome(t)
	path := writeEnvFile(t, filepath.Join(home, "work", "db.env"), "DB_USER=tester\n")
	resolved, err := ResolveEnvFile(path, EnvFileRules{})
	if err != nil {
		t.Fatal(err)
	}
	other := writeEnvFile(t, filepath.Join(home, "elsewhere", "other.env"), "DB_USER=other\n")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}

	_, err = LoadEnvFile(resolved, EnvFileRules{})
	if err == nil || !strings.Contains(err.Error(), resolved) {
		t.Fatalf("err = %v", err)
	}
	var envErr *EnvFileError
	if !errors.As(err, &envErr) {
		t.Fatalf("err %T is no EnvFileError", err)
	}
}

func TestLoadEnvFileRefusesADirectoryOnThePathReplacedByALink(t *testing.T) {
	home := envFileHome(t)
	path := writeEnvFile(t, filepath.Join(home, "work", "db", "db.env"), "DB_USER=tester\n")
	resolved, err := ResolveEnvFile(path, EnvFileRules{})
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(home, "moved")
	if err := os.Rename(filepath.Join(home, "work", "db"), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, filepath.Join(home, "work", "db")); err != nil {
		t.Fatal(err)
	}

	if _, err := LoadEnvFile(resolved, EnvFileRules{}); err == nil {
		t.Fatal("a directory replaced by a link was followed")
	}
}

func TestLoadEnvFileReadsTheChangedFileAtEachCall(t *testing.T) {
	home := envFileHome(t)
	path := writeEnvFile(t, filepath.Join(home, "work", "db.env"), "DB_USER=first-user\n")
	if _, err := LoadEnvFile(path, EnvFileRules{}); err != nil {
		t.Fatal(err)
	}
	// An editor that saves through a new file and a rename.
	writeEnvFile(t, path+".new", "DB_USER=second-user\n")
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}

	contents, err := LoadEnvFile(path, EnvFileRules{})
	if err != nil || len(contents.Variables) != 1 || contents.Variables[0] != "DB_USER=second-user" {
		t.Fatalf("variables = %q, err %v", contents.Variables, err)
	}
}

func TestLoadEnvFileErrorNamesThePathNotTheContent(t *testing.T) {
	home := envFileHome(t)
	path := writeEnvFile(t, filepath.Join(home, "work", "db.env"), "DB_PASSWORD=secret-password-value\n")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	_, unreadable := LoadEnvFile(path, EnvFileRules{})
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, missing := LoadEnvFile(path, EnvFileRules{})

	for name, err := range map[string]error{"unreadable": unreadable, "missing": missing} {
		if err == nil || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "secret-password-value") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestMaskerMasksValuesOfAtLeastEightCharacters(t *testing.T) {
	masker := NewMasker([]string{"DB_PASSWORD=secret-password", "DB_USER=seven77", "DB_NAME=testdb12"})

	got := masker.Mask("user seven77 password secret-password db testdb12")

	if want := "user seven77 password [masked] db [masked]"; got != want {
		t.Fatalf("masked %q, want %q", got, want)
	}
}

func TestMaskingWriterMasksAValueSplitAcrossWrites(t *testing.T) {
	masker := NewMasker([]string{"DB_PASSWORD=secret-password", "DB_TOKEN=secret-password-token"})
	var out bytes.Buffer
	writer := masker.Writer(&out)

	for _, part := range []string{"start secret-pa", "ssword then secret-", "password-to", "ken and secret-p"} {
		if _, err := writer.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "secret-pa") {
			t.Fatalf("a part of a value reached the output: %q", out.String())
		}
	}
	writer.Flush()

	if want := "start [masked] then [masked] and secret-p"; out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
}
