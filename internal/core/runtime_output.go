package core

import (
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// runtimeOutput belongs only to a running request, under Service.mu. Neither
// the literals nor an unfinished raw line belongs in a checkpoint or snapshot.
type runtimeOutput struct {
	redact.Filter
	lines map[outputItem]outputLine
}

type outputItem struct {
	turn, item        string
	thinking, message bool
}

type outputLine struct {
	raw   string
	shown int
}

// append replaces just the last line's projection when a delta arrives.
// Reconsidering the raw line also catches an auth scheme in one delta and
// the token in another. A full update supersedes earlier deltas.
func (o *runtimeOutput) append(key outputItem, previous string, full *string, delta string, done bool) string {
	line := o.lines[key]
	if full != nil {
		previous = ""
		line = outputLine{raw: *full}
	}
	previous = previous[:max(0, len(previous)-line.shown)]
	raw := line.raw + delta
	if done {
		delete(o.lines, key)
		return previous + o.Text(raw)
	}
	text, pending, shown := o.Stream(raw)
	if o.lines == nil {
		o.lines = make(map[outputItem]outputLine)
	}
	o.lines[key] = outputLine{raw: pending, shown: shown}
	return previous + text
}

func (s *Service) finishRuntimeOutput(request *requestRun, reply string, err error) (string, error) {
	s.mu.Lock()
	filter := request.output.Filter
	s.mu.Unlock()
	// A stopped runtime can return its last cumulative update as a reply,
	// even without an error. Preserve the same withheld suffix as ObserveReply.
	if err != nil || request.isCanceled() {
		return filter.Partial(reply), filter.Error(err)
	}
	return filter.Text(reply), filter.Error(err)
}

// recordedOperation filters only a display copy. The pending user review,
// policy, command grants and execution all use the original operation.
func (o *runtimeOutput) recordedOperation(op runtime.Operation) runtime.Operation {
	op.Command, op.Cwd = o.Text(op.Command), o.Text(op.Cwd)
	op.Purpose, op.Rights = o.Text(op.Purpose), o.Text(op.Rights)
	op.Grant, op.NoGrant, op.GrantRights = o.Text(op.Grant), o.Text(op.NoGrant), o.Text(op.GrantRights)
	op.Denials = slices.Clone(op.Denials)
	for i, line := range op.Denials {
		op.Denials[i] = o.Text(line)
	}
	op.Changes = slices.Clone(op.Changes)
	for i := range op.Changes {
		change := &op.Changes[i]
		change.Path, change.Kind.MovePath, change.Diff = o.Text(change.Path), o.Text(change.Kind.MovePath), o.Text(change.Diff)
	}
	return op
}

// Only the user socket serves snapshots. A resolved approval immediately
// reverts to the recorded view.
func (s *Service) showPendingOperations(approvals []Approval) {
	for i := range approvals {
		if p, ok := s.pendingApprovals[approvals[i].ID]; ok {
			approvals[i].Operation = p.original
		}
	}
}

// Older records have no launch-time literals. Filter recognizable syntax
// on read without reopening an old worker's files or rewriting the archive.
func filterRestoredOutput(r *Request) {
	var output runtimeOutput
	r.Reply, r.Error = output.Text(r.Reply), output.Text(r.Error)
	for i := range r.ToolGroups {
		group := &r.ToolGroups[i]
		group.FullCommand, group.Call = output.Text(group.FullCommand), output.Text(group.Call)
		group.Output, group.Refusal = output.Text(group.Output), output.Text(group.Refusal)
	}
	for i := range r.thinking {
		r.thinking[i].Text = output.Text(r.thinking[i].Text)
	}
	for i := range r.Questions {
		question := &r.Questions[i]
		original := question.Prompts
		question.Prompts = output.recordedPrompts(original)
		question.Answers = question.recordedAnswers(output.Filter, original, question.Answers)
		question.AnswerConversationLabel = output.Text(question.AnswerConversationLabel)
		question.EndReason = output.Text(question.EndReason)
	}
	for i := range r.Approvals {
		approval := &r.Approvals[i]
		approval.Operation = output.recordedOperation(approval.Operation)
		approval.Reason = output.Text(approval.Reason)
	}
	if r.RuntimeRecord != nil {
		r.RuntimeRecord.Error = output.Text(r.RuntimeRecord.Error)
	}
	if r.Check != nil {
		r.Check.Error = output.Text(r.Check.Error)
		for i := range r.Check.Commands {
			command := &r.Check.Commands[i]
			command.Output = output.Text(command.Output)
			if command.Case != nil {
				command.Case.Actual = output.Text(command.Case.Actual)
			}
			for j, line := range command.Denials {
				command.Denials[j] = output.Text(line)
			}
		}
	}
}
