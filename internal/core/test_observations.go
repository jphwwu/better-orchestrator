package core

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

type testGroupID struct{ turn, item string }
type observedTest struct {
	command string
	start   RequestRevision
}

// Runtime events arrive in order within a request. Capture only identified
// tests, outside the service mutex. An end without a matching start cannot
// establish which checkout was tested.
type testObservations map[testGroupID]observedTest

func (tests testObservations) observe(ctx context.Context, w Worker, u runtime.ToolUpdate) RequestRevision {
	if u.ItemID == "" || u.Status == "" {
		return RequestRevision{}
	}
	if u.FullCommand != "" {
		u.Call = u.FullCommand
	}
	id := testGroupID{u.TurnID, u.ItemID}
	test, started := tests[id]
	if u.Background || u.Directory != "" && !inTestWorktree(w.Worktree.Path, u.Directory) {
		delete(tests, id)
		return RequestRevision{}
	}

	if u.Status == toolRunning {
		cmd := shellCommand(u.Kind, u.Call)
		if started && (u.Call == "" || cmd == test.command) {
			return RequestRevision{}
		}
		if started {
			// A changing command no longer identifies one observed invocation.
			tests[id] = observedTest{}
			return RequestRevision{}
		}
		invocation := identifyTestCommand(cmd)
		if invocation.identified {
			test := observedTest{command: cmd}
			if invocation.canVerifyCheckout {
				test.start = worktreeRevision(ctx, w.Worktree, w.ID)
			}
			tests[id] = test
		}
		return RequestRevision{}
	}

	delete(tests, id)
	if !started || test.start.Head == "" || u.Status != completed && u.Status != failed {
		return RequestRevision{}
	}
	if u.Call != "" && shellCommand(u.Kind, u.Call) != test.command {
		return RequestRevision{}
	}
	if test.start.sameCapture(worktreeRevision(ctx, w.Worktree, w.ID)) {
		return test.start
	}
	return RequestRevision{}
}

func inTestWorktree(root, dir string) bool {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, resolved)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
