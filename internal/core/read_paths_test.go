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

// readPathsHome keeps the protected directories and the workers' temporary
// directories in separate trees, independent of the host's layout.
func readPathsHome(t *testing.T) string {
	t.Helper()
	created, err := os.MkdirTemp("", "read-paths-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(created) })
	root, err := filepath.EvalSymlinks(created)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	for _, dir := range []string{".ssh", ".aws", ".config/gh", "Library/Keychains", "projects/spec"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	temporary := filepath.Join(root, "workers", "tmp")
	if err := os.MkdirAll(temporary, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", temporary)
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

func TestReadPathsAcceptLinksToAllowedExternalFilesAndDirectories(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	tools := filepath.Join(filepath.Dir(home), "toolchain")
	if err := os.Mkdir(tools, 0700); err != nil {
		t.Fatal(err)
	}
	python := filepath.Join(tools, "python")
	if err := os.WriteFile(python, []byte("python"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"bin": tools, "python": python} {
		if err := os.Symlink(target, filepath.Join(spec, name)); err != nil {
			t.Fatal(err)
		}
	}
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	preview, err := service.PreviewWorkerStart(WorkerStartOptions{ReadPaths: []string{spec}})
	if err != nil || !slices.Equal(preview.ReadPaths, []string{spec}) {
		t.Fatalf("preview read paths = %q, %v; want only %q", preview.ReadPaths, err, spec)
	}
}

func TestReadPathsCheckLinksInsideLinkedDirectories(t *testing.T) {
	home := readPathsHome(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	spec := filepath.Join(home, "projects", "spec")
	docs := filepath.Join(home, "docs")
	if err := os.Mkdir(docs, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(docs, filepath.Join(spec, "docs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(spec, filepath.Join(docs, "spec")); err != nil {
		t.Fatal(err)
	}
	if _, err := service.resolveReadPaths([]string{spec}, ""); err == nil || !strings.Contains(err.Error(), filepath.Join(spec, "docs")) || !strings.Contains(err.Error(), "named read path") {
		t.Fatalf("ungranted home link: %v", err)
	}
	options := WorkerStartOptions{ReadPaths: []string{spec, docs}}
	if _, err := service.PreviewWorkerStart(options); err != nil {
		t.Fatalf("allowed directories that link to each other were refused: %v", err)
	}
	link := filepath.Join(docs, "keys")
	if err := os.Symlink(filepath.Join(home, ".ssh"), link); err != nil {
		t.Fatal(err)
	}
	_, err := service.PreviewWorkerStart(options)
	if err == nil || !strings.Contains(err.Error(), link) || !strings.Contains(err.Error(), "dot directory ~/.ssh") {
		t.Fatalf("error = %v, want the nested link and the .ssh rule", err)
	}
}

func TestReadPathsCheckTheIdentityOfADifferentlySpelledGrant(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	named := filepath.Join(home, "Docs")
	alias := filepath.Join(home, "docs")
	if err := os.Mkdir(named, 0700); err != nil {
		t.Fatal(err)
	}
	err := os.Mkdir(alias, 0700)
	sameDirectory := os.IsExist(err)
	if err != nil && !sameDirectory {
		t.Fatal(err)
	}
	if err := os.Symlink(alias, filepath.Join(spec, "linked")); err != nil {
		t.Fatal(err)
	}
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	_, err = service.resolveReadPaths([]string{spec, named}, "")
	if (err == nil) != sameDirectory {
		t.Fatalf("grant and target are the same directory: %t, error: %v", sameDirectory, err)
	}
}

func TestReadPathsRefuseLinksNamingTheLinkAndRule(t *testing.T) {
	home := readPathsHome(t)
	state := t.TempDir()
	service := newStartupTestService(t, state, startupTestBackend{})
	worktree := filepath.Join(state, "worktrees", "other-worker")
	runtimeHome := filepath.Join(os.TempDir(), "better-orchestrator-claude-worker", "home")
	repo := filepath.Join(home, "repo")
	for _, directory := range []string{worktree, runtimeHome, repo} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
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

	for name, tc := range map[string]struct{ target, rule string }{
		"ssh":        {filepath.Join(home, ".ssh"), "dot directory ~/.ssh"},
		"aws":        {filepath.Join(home, ".aws"), "dot directory ~/.aws"},
		"worktree":   {worktree, "writing workers' worktrees"},
		"state":      {state, "service's state directory"},
		"runtime":    {runtimeHome, "worker's runtime directory"},
		"repository": {repo, "contains the worker's repository"},
		"broken":     {filepath.Join(home, "nowhere"), "does not resolve"},
	} {
		link := filepath.Join(spec, "notes", "deep", name)
		if err := os.Symlink(tc.target, link); err != nil {
			t.Fatal(err)
		}
		_, err := service.resolveReadPaths([]string{spec}, repo)
		if err == nil || !strings.Contains(err.Error(), link) || !strings.Contains(err.Error(), tc.rule) {
			t.Errorf("%s: error = %v, want the link and rule %q", name, err, tc.rule)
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
	backend := &readPathsBackend{opened: make(chan worker.Descriptor, 1)}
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
	locked := filepath.Join(filepath.Dir(home), "locked")
	if err := os.Mkdir(locked, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(spec, "external-docs")
	if err := os.Symlink(locked, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0700) })

	_, err := service.resolveReadPaths([]string{spec}, "")
	if err == nil || !strings.Contains(err.Error(), link) || !strings.Contains(err.Error(), locked) || !strings.Contains(err.Error(), "name a subdirectory") {
		t.Fatalf("error = %v, want the link, the unreadable directory and the workaround", err)
	}
}

func TestReadPathIsDroppedAtRuntimeOpenAfterALinkChangesToAnUngrantedHomeDirectory(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})

	docs := filepath.Join(filepath.Dir(home), "docs")
	if err := os.Mkdir(docs, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(spec, "linked")
	if err := os.Symlink(docs, link); err != nil {
		t.Fatal(err)
	}
	backend := &readPathsBackend{opened: make(chan worker.Descriptor, 1)}
	service.backends.Register(worker.OpenCode, backend)
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, ReadPaths: []string{spec}, Task: "Read the spec"})
	if err != nil {
		t.Fatal(err)
	}
	checkOpen := func(requestID string, want []string) {
		t.Helper()
		if result, err := service.Wait(t.Context(), requestID); err != nil || result.Status != completed {
			t.Fatalf("request = %+v, %v", result, err)
		}
		select {
		case d := <-backend.opened:
			if !slices.Equal(d.ReadDirectories, want) {
				t.Fatalf("runtime opened with %q, want %q", d.ReadDirectories, want)
			}
		default:
			t.Fatal("request completed without opening the runtime")
		}
	}
	checkOpen(receipt.RequestID, []string{spec})
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "projects"), link); err != nil {
		t.Fatal(err)
	}
	followUp, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Read again"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	checkOpen(followUp.RequestID, nil)
}

func TestOpeningAWorkerDropsAReadPathThatNoLongerResolvesToItself(t *testing.T) {
	home := readPathsHome(t)
	spec := filepath.Join(home, "projects", "spec")
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})

	if got := service.readDirectories(Worker{StartAccess: worker.StartAccess{ReadPaths: []string{spec}}}); !slices.Equal(got, []string{spec}) {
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
	snapshot := Worker{StartAccess: worker.StartAccess{ReadPaths: []string{spec}}, DiffBase: &DiffBase{Snapshot: "/state/.review-worker_1"}}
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

// readPathsBackend records each runtime open and ends the session after
// each request, so a follow-up opens the runtime again.
type readPathsBackend struct {
	opened chan worker.Descriptor
}

func (*readPathsBackend) PreparesAtStart() bool { return true }

func (b *readPathsBackend) Open(ctx context.Context, _ context.Context, d worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	b.opened <- d
	return &modelSession{ctx: ctx}, worker.OpenInfo{}, nil
}

func (b *readPathsBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if session == nil {
		if _, _, err := worker.OpenDuringRequest(b, req); err != nil {
			return nil, "", err
		}
	}
	return nil, "done", nil
}
