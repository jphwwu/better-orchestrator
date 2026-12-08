package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// readPathsHome makes a fake home directory with the directories the
// refusal rules name, so the tests never touch the user's own. It lies in
// /tmp, not in the temporary directory, so that a parent of the temporary
// directory is not also a parent of the home directory.
func readPathsHome(t *testing.T) string {
	t.Helper()
	created, err := os.MkdirTemp("/tmp", "read-paths-home-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(created) })
	home, err := filepath.EvalSymlinks(created)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{".ssh", ".config/gh", "Library/Keychains", "projects/spec"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	return home
}

func TestReadPathsResolveToAbsoluteSymlinkFreeDirectories(t *testing.T) {
	home := readPathsHome(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	spec := filepath.Join(home, "projects", "spec")
	link := filepath.Join(home, "projects", "spec-link")
	if err := os.Symlink(spec, link); err != nil {
		t.Fatal(err)
	}

	resolved, err := service.resolveReadPaths([]string{link, spec, spec + "/"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(resolved, []string{spec}) {
		t.Fatalf("resolved = %q, want the one symlink-free directory %q", resolved, spec)
	}
}

func TestReadPathsRefuseEachProtectedClassNamingTheRule(t *testing.T) {
	home := readPathsHome(t)
	stateDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service := newStartupTestService(t, stateDir, startupTestBackend{})
	if err := os.MkdirAll(filepath.Join(stateDir, "worktrees"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "projects", "notes.txt")
	if err := os.WriteFile(file, []byte("notes"), 0600); err != nil {
		t.Fatal(err)
	}
	escape := filepath.Join(home, "projects", "keys")
	if err := os.Symlink(filepath.Join(home, ".ssh"), escape); err != nil {
		t.Fatal(err)
	}
	runtimeDir, err := os.MkdirTemp(os.TempDir(), "better-orchestrator-claude-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(runtimeDir) })
	temporary, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct{ path, rule string }{
		"relative":               {"projects/spec", "must be an absolute path"},
		"missing":                {filepath.Join(home, "nowhere"), "does not resolve"},
		"file":                   {file, "is not a directory"},
		"root":                   {"/", "home directory, a parent of it"},
		"home":                   {home, "home directory, a parent of it"},
		"home ancestor":          {filepath.Dir(home), "home directory, a parent of it"},
		"home ancestor in case":  {strings.ToUpper(filepath.Dir(home)), "home directory, a parent of it"},
		"dot directory":          {filepath.Join(home, ".ssh"), "dot directory ~/.ssh"},
		"inside dot directory":   {filepath.Join(home, ".config", "gh"), "dot directory ~/.config"},
		"link into dot":          {escape, "dot directory ~/.ssh"},
		"keychains":              {filepath.Join(home, "Library", "Keychains"), "~/Library/Keychains"},
		"keychains in case":      {filepath.Join(home, "library", "KEYCHAINS"), "~/Library/Keychains"},
		"contains keychains":     {filepath.Join(home, "Library"), "~/Library/Keychains"},
		"state directory":        {stateDir, "service's state directory"},
		"worktrees":              {filepath.Join(stateDir, "worktrees"), "writing workers' worktrees"},
		"contains state":         {filepath.Dir(stateDir), "service's state directory"},
		"worker runtime":         {runtimeDir, "runtime directory"},
		"contains temporary dir": {filepath.Dir(temporary), "temporary directory"},
	} {
		_, err := service.resolveReadPaths([]string{tc.path}, "")
		if err == nil || !strings.Contains(err.Error(), tc.rule) {
			t.Errorf("%s: error = %v, want the rule %q", name, err, tc.rule)
			continue
		}
		if !strings.Contains(err.Error(), "read path") {
			t.Errorf("%s: error %q does not name the read path", name, err)
		}
	}
}

// OpenCode checks a path by its name, so a link inside a read path would
// let it read wherever the link leads.
func TestReadPathsRefuseALinkThatLeadsOutOfThem(t *testing.T) {
	home := readPathsHome(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	spec := filepath.Join(home, "projects", "spec")
	if err := os.MkdirAll(filepath.Join(spec, "notes", "deep"), 0700); err != nil {
		t.Fatal(err)
	}
	// A link that stays inside the read path is fine.
	if err := os.Symlink("../..", filepath.Join(spec, "notes", "deep", "up")); err != nil {
		t.Fatal(err)
	}
	if _, err := service.resolveReadPaths([]string{spec}, ""); err != nil {
		t.Fatalf("a link inside the read path was refused: %v", err)
	}

	for name, target := range map[string]string{
		"out":    filepath.Join(home, ".ssh"),
		"broken": filepath.Join(home, "nowhere"),
	} {
		link := filepath.Join(spec, "notes", "deep", name)
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		_, err := service.resolveReadPaths([]string{spec}, "")
		if err == nil || !strings.Contains(err.Error(), link) || !strings.Contains(err.Error(), "link") {
			t.Errorf("%s: error = %v, want the link named", name, err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPreviewAndStartShowTheResolvedReadPaths(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	link := filepath.Join(home, "spec-link")
	if err := os.Symlink(spec, link); err != nil {
		t.Fatal(err)
	}
	backend := &descriptorBackend{opened: make(chan worker.Descriptor, 1), release: make(chan struct{})}
	defer close(backend.release)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.backends.Register(worker.OpenCode, backend)
	repo := initStartupTestRepository(t)

	preview, err := service.PreviewWorkerStart(WorkerStartOptions{Runtime: RuntimeOpenCode, Role: writing, ReadPaths: []string{link}})
	if err != nil || !slices.Equal(preview.ReadPaths, []string{spec}) {
		t.Fatalf("preview read paths = %q, %v; want %q", preview.ReadPaths, err, spec)
	}

	receipt, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, ReadPaths: []string{link}, Task: "Read the spec"})
	if err != nil {
		t.Fatal(err)
	}
	descriptor := <-backend.opened
	if !slices.Equal(descriptor.ReadDirectories, []string{spec}) {
		t.Fatalf("descriptor read directories = %q, want %q", descriptor.ReadDirectories, spec)
	}
	status, err := service.Status(receipt.RequestID)
	if err != nil || !slices.Equal(status.ReadPaths, []string{spec}) {
		t.Fatalf("status read paths = %q, %v", status.ReadPaths, err)
	}
}

func TestStartWithARefusedReadPathCreatesNothing(t *testing.T) {
	home := readPathsHome(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})

	_, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode,
		ReadPaths: []string{filepath.Join(home, ".ssh")}, Task: "Read"})
	if err == nil || !strings.Contains(err.Error(), "dot directory ~/.ssh") {
		t.Fatalf("error = %v, want the dot directory rule", err)
	}
	if workers := service.List().Workers; len(workers) != 0 {
		t.Fatalf("workers = %+v, want none", workers)
	}
}

func TestRetriedStartReplaysWithTheSameReadPaths(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{err: errors.New("no runtime")})
	input := StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, ReadPaths: []string{spec},
		SubmissionID: "read-paths", Task: "Read"}

	first, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := service.Start(input); err != nil || again.RequestID != first.RequestID {
		t.Fatalf("replay = %+v, %v", again, err)
	}
	input.ReadPaths = nil
	if _, err := service.Start(input); err == nil {
		t.Fatal("a retry without the read paths replayed the original submission")
	}
}

// firmlinkSpelling is path by its second name on the data volume, which
// filepath.EvalSymlinks keeps. The test skips where it does not exist.
func firmlinkSpelling(t *testing.T, path string) string {
	t.Helper()
	spelled := filepath.Join(firmlinkVolumes, "Data", path)
	if _, err := os.Stat(spelled); err != nil {
		t.Skipf("no firmlink spelling of %s: %v", path, err)
	}
	if resolved, err := filepath.EvalSymlinks(spelled); err != nil || resolved != spelled {
		t.Skipf("%s resolves to %s, %v", spelled, resolved, err)
	}
	return spelled
}

func TestReadPathsRefuseTheFirmlinkSpellingsOfProtectedDirectories(t *testing.T) {
	home := readPathsHome(t)
	stateDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service := newStartupTestService(t, stateDir, startupTestBackend{})
	rules, err := service.readPathRules("")
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct{ path, rule string }{
		"dot directory":  {filepath.Join(home, ".ssh"), "dot directory ~/.ssh"},
		"keychains":      {filepath.Join(home, "Library", "Keychains"), "~/Library/Keychains"},
		"home":           {home, "home directory, a parent of it"},
		"state":          {stateDir, "service's state directory"},
		"contains state": {filepath.Dir(stateDir), "service's state directory"},
	} {
		spelled := firmlinkSpelling(t, tc.path)

		// The volume rule refuses the second name outright.
		_, err := service.resolveReadPaths([]string{spelled}, "")
		if err == nil || !strings.Contains(err.Error(), firmlinkVolumes) {
			t.Errorf("%s: error = %v, want the %s rule", name, err, firmlinkVolumes)
		}
		// Without it, the file identities still name the protected directory.
		if rule := rules.protectedOverlap(spelled); !strings.Contains(rule, tc.rule) {
			t.Errorf("%s: identity rule for %s = %q, want %q", name, spelled, rule, tc.rule)
		}
	}
	if rule := rules.protectedOverlap(firmlinkSpelling(t, filepath.Join(home, "projects", "spec"))); rule != "" {
		t.Errorf("the second name of an allowed directory is refused by %q", rule)
	}
}

func TestReadPathsRefuseADirectoryThatContainsTheRepository(t *testing.T) {
	home := readPathsHome(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	projects := filepath.Join(home, "projects")
	repository := filepath.Join(projects, "repo")
	if err := os.Mkdir(repository, 0700); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{projects, repository} {
		_, err := service.resolveReadPaths([]string{path}, repository)
		if err == nil || !strings.Contains(err.Error(), "contains the worker's repository") {
			t.Errorf("read path %s: error = %v, want the repository rule", path, err)
		}
	}
	if _, err := service.resolveReadPaths([]string{filepath.Join(projects, "spec")}, repository); err != nil {
		t.Errorf("a directory beside the repository was refused: %v", err)
	}
}

func TestReadPathsNameASubdirectoryWhenTheLinkCheckCannotFinish(t *testing.T) {
	home := readPathsHome(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	spec := filepath.Join(home, "projects", "spec")
	locked := filepath.Join(spec, "locked")
	if err := os.Mkdir(locked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0700) })

	_, err := service.resolveReadPaths([]string{spec}, "")
	if err == nil || !strings.Contains(err.Error(), locked) || !strings.Contains(err.Error(), "name a subdirectory") {
		t.Fatalf("error = %v, want the unreadable directory and the workaround", err)
	}
}

func TestOpeningAWorkerDropsAReadPathThatGainedALinkOutOfIt(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})

	// A git pull in the read path brought in a committed link.
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(spec, "keys")); err != nil {
		t.Fatal(err)
	}
	if got := service.readDirectories(Worker{ReadPaths: []string{spec}}); len(got) != 0 {
		t.Fatalf("read directories = %q, want the read path left out", got)
	}
}

func TestOpeningAWorkerDropsAReadPathThatNoLongerResolvesToItself(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})

	if got := service.readDirectories(Worker{ReadPaths: []string{spec}}); !slices.Equal(got, []string{spec}) {
		t.Fatalf("read directories = %q, want %q", got, spec)
	}

	// The directory was swapped for a link into a refused directory after
	// the worker started.
	if err := os.Remove(spec); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".ssh"), spec); err != nil {
		t.Fatal(err)
	}
	snapshot := Worker{ReadPaths: []string{spec}, DiffBase: &DiffBase{Snapshot: "/state/.review-worker_1"}}
	if got := service.readDirectories(snapshot); !slices.Equal(got, []string{"/state/.review-worker_1"}) {
		t.Fatalf("read directories = %q, want only the diff snapshot", got)
	}
}

func TestProfilesCarryReadPaths(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})

	if _, err := service.SaveWorkerProfile(WorkerProfileInput{Name: "relative", ReadPaths: &[]string{"spec"}}); err == nil {
		t.Fatal("a profile saved a relative read path")
	}
	profile, err := service.SaveWorkerProfile(WorkerProfileInput{Name: "spec-reader", ReadPaths: &[]string{spec}})
	if err != nil || !slices.Equal(profile.ReadPaths, []string{spec}) {
		t.Fatalf("profile = %+v, %v", profile, err)
	}

	preview, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: "spec-reader"})
	if err != nil || !slices.Equal(preview.ReadPaths, []string{spec}) {
		t.Fatalf("preview from profile = %+v, %v", preview, err)
	}
	other := filepath.Join(home, "projects")
	preview, err = service.PreviewWorkerStart(WorkerStartOptions{Profile: "spec-reader", ReadPaths: []string{other}})
	if err != nil || !slices.Equal(preview.ReadPaths, []string{other}) {
		t.Fatalf("explicit read paths did not replace the profile's: %+v, %v", preview, err)
	}
	preview, err = service.PreviewWorkerStart(WorkerStartOptions{Profile: "spec-reader", ReadPaths: []string{}})
	if err != nil || len(preview.ReadPaths) != 0 {
		t.Fatalf("an explicit empty list kept the profile's read paths: %+v, %v", preview, err)
	}

	edited, err := service.EditWorkerProfile(WorkerProfileInput{Name: "spec-reader", ReadPaths: &[]string{}})
	if err != nil || len(edited.ReadPaths) != 0 {
		t.Fatalf("edited profile = %+v, %v; want the read paths cleared", edited, err)
	}
}

// descriptorBackend records the descriptor a worker opens with and fails the
// start once released.
type descriptorBackend struct {
	opened  chan worker.Descriptor
	release chan struct{}
}

func (*descriptorBackend) PreparesAtStart() bool { return true }

func (b *descriptorBackend) Open(_ context.Context, _ context.Context, d worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	b.opened <- d
	<-b.release
	return nil, worker.OpenInfo{}, errors.New("descriptor recorded")
}

func (*descriptorBackend) Run(worker.Session, worker.Request) (worker.Session, string, error) {
	return nil, "", errors.New("the descriptor fixture must not run a request")
}
