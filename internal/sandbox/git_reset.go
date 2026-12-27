package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// A versioned record lives at the old path so an older broker will reject
// it as an invalid object ID. A bare ID from an older broker is inspectable
// but does not prove which object the broker published.
const wipCommitFile = "better-orchestrator-wip-commit"

var ErrWIPCommitUnrecorded = errors.New("the WIP commit was made, but the Git broker could not record it, so a later request or a restarted worker " +
	"cannot dissolve it with git reset --soft HEAD~1; it stays the tip of the branch")

type wipRecord struct {
	Version   int
	Operation string
	// Request names whose partial work Commit holds. Records of older builds
	// have none, and they never stand for a particular request.
	Request   string `json:",omitempty"`
	Branch    string
	Before    string
	Commit    string
	Recovered bool `json:",omitempty"`
	Consumed  bool `json:",omitempty"`
}

func (r wipRecord) valid() bool {
	return r.Version == 1 && r.Operation != "" && r.Branch != "" && objectID.MatchString(r.Commit) &&
		(r.Before == "" || objectID.MatchString(r.Before) && len(r.Before) == len(r.Commit) && r.Before != r.Commit)
}

func (b *gitBroker) recordWIPCommit(wip wipRecord) error {
	return writeBrokerRecord(filepath.Join(b.metadata.GitDir, wipCommitFile), wip)
}

func readWIPRecord(gitDir string) (wipRecord, error) {
	data, err := readInspectionFile(filepath.Join(gitDir, wipCommitFile))
	if err != nil || len(data) == 0 {
		return wipRecord{}, err
	}
	if id := strings.TrimSpace(string(data)); objectID.MatchString(id) {
		return wipRecord{Commit: id}, nil
	}
	var wip wipRecord
	if json.Unmarshal(data, &wip) != nil || !wip.valid() {
		return wipRecord{}, errors.New("the Git broker WIP record is unreadable or has an unsupported version")
	}
	return wip, nil
}

// WIPEvidence is a read-only observation. Only a broker step holding the
// lease and comparing the ref can act on its current evidence.
type WIPEvidence struct {
	Commit string
	State  string
	// Request is the request the broker saved the commit for, if it says.
	Request string
	// Recovered marks a commit the broker recorded after an interrupted step.
	Recovered bool
	// RecoveryReset is the exact command that dissolves a verified commit.
	RecoveryReset string
}

func InspectWIPEvidence(gitDir, branch string) (WIPEvidence, error) {
	data, err := readInspectionFile(filepath.Join(gitDir, brokerStateDir, brokerJournal))
	if err != nil {
		return WIPEvidence{State: "unproven"}, err
	}
	var process brokerProcess
	if json.Unmarshal(data, &process) == nil && process.Kind == commitWIP && process.WIP != nil &&
		process.WIP.valid() && process.WIP.Branch == branch {
		return WIPEvidence{Commit: process.WIP.Commit, State: "pending", Request: process.WIP.Request}, nil
	}

	wip, err := readWIPRecord(gitDir)
	evidence := WIPEvidence{Commit: wip.Commit, Request: wip.Request, Recovered: wip.Recovered}
	switch {
	case err != nil:
		evidence.State = "unproven"
	case wip.Commit == "":
	case wip.Branch != branch || wip.Version == 0:
		evidence.State = "unproven"
	case wip.Consumed:
		evidence.State = "consumed"
	default:
		evidence.State = "verified"
		if wip.Before != "" {
			evidence.RecoveryReset = "git reset --soft " + wip.Commit + "~1"
		}
	}
	return evidence, err
}

// dissolveWIPCommit moves the assigned branch only with current proof and
// an atomic ref comparison. The index and files stay as they were. An
// explicit recovery names the candidate so a late repeat cannot act on a
// newer save.
func (b *gitBroker) dissolveWIPCommit(revision string) (int, error) {
	refuse := func(reason string) (int, error) {
		fmt.Fprintf(b.output, "The Git broker refused git reset --soft %s: %s.\n", revision, reason)
		return 1, nil
	}

	if err := refuseOperationInProgress(b.metadata); err != nil {
		return refuse(err.Error())
	}
	wip, err := readWIPRecord(b.metadata.GitDir)
	if err != nil {
		return refuse(err.Error() + "; inspect git log and git status and keep the branch history")
	}
	if !wip.valid() || wip.Branch != b.metadata.Branch {
		return refuse("there is no verified WIP record for this branch; inspect git log and git status and keep the branch history")
	}
	if wip.Consumed {
		return refuse("this WIP reset was already attempted; inspect git log and git status and keep the branch history")
	}
	if revision == "HEAD~1" && wip.Recovered {
		return refuse("use git reset --soft " + wip.Commit + "~1 after inspecting the recovered WIP commit")
	}
	head, err := b.commitID("HEAD")
	if err != nil {
		return 0, err
	}
	if head != wip.Commit || (revision != "HEAD~1" && revision != wip.Commit+"~1") {
		return refuse("HEAD does not match the requested WIP commit; inspect git log and git status and keep the branch history")
	}

	line, err := b.query([]string{"--no-replace-objects", "rev-list", "--parents", "-n", "1", head}, 0)
	if err != nil {
		return 0, err
	}
	commits := strings.Fields(line)
	if len(commits) != 2 || commits[1] != wip.Before {
		return refuse("the WIP commit has no verified single parent to return to")
	}

	// Consume permission before the ref write. If the broker loses the result,
	// a retry cannot reset the same object even if someone restored the ref.
	wip.Consumed = true
	if err := b.recordWIPCommit(wip); err != nil {
		return 0, fmt.Errorf("consume the WIP reset authorization: %w", err)
	}
	return b.run([]string{"update-ref", "--no-deref", "-m", "reset: moving to " + revision,
		"refs/heads/" + b.metadata.Branch, wip.Before, head}, nil, b.output, b.output)
}
