package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func runGuide(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) != 1 {
		return commandUsageError("guide")
	}
	file, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer file.Close()
	var plan core.GuidePlan
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF || plan.Repository == "" {
		return errors.New("provide one JSON plan with a repository")
	}
	plan.Repository, err = filepath.Abs(plan.Repository)
	if err != nil {
		return err
	}
	client, err := sharedClient(ctx)
	if err != nil {
		return err
	}
	report, err := client.Guide(ctx, core.GuideInput{Plan: plan})
	if err != nil {
		return err
	}
	scanner := bufio.NewScanner(in)
	g := guideSession{client: client, plan: plan, out: out}
	if len(report.Preview) > 0 {
		if len(report.Preview) != len(plan.Tasks) || report.Confirm == "" {
			return errors.New("incomplete preview, update the service")
		}
		if err := g.preview(report); err != nil {
			return err
		}
		line, err := guideLine(ctx, scanner)
		if err != nil || line == "quit" {
			return err
		}
		if line != "start" {
			return errors.New("plan was not started, type start or quit")
		}
		report, err = client.Guide(ctx, core.GuideInput{Plan: plan, Confirm: report.Confirm})
		if err != nil {
			return err
		}
	}
	if len(report.Current) != len(plan.Tasks) {
		return errors.New("incomplete start report, reopen the plan")
	}
	if err := g.wait(ctx); err != nil {
		return err
	}
	for {
		if _, err := fmt.Fprintln(out, "guide> answer NAME TEXT | follow NAME TEXT | wait | inspect | bundle | ack | status NAME | diff NAME | cause NAME | costs | quit"); err != nil {
			return err
		}
		line, err := guideLine(ctx, scanner)
		if err != nil || line == "quit" {
			return err
		}
		if err := g.act(ctx, line); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if _, err := fmt.Fprintf(out, "Refused or outcome unknown: %q. Inspect before retrying.\n", err); err != nil {
				return err
			}
		}
	}
}

// Interrupt must also exit while the terminal is waiting for input. Only
// read another line after the previous decision has reached the prompt.
func guideLine(ctx context.Context, scanner *bufio.Scanner) (string, error) {
	scanned := make(chan bool, 1)
	go func() { scanned <- scanner.Scan() }()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case ok := <-scanned:
		if !ok {
			return "quit", scanner.Err()
		}
		return strings.TrimSpace(scanner.Text()), ctx.Err()
	}
}

type guideSession struct {
	client  *local.Client
	plan    core.GuidePlan
	out     io.Writer
	bundle  core.RunBundle
	current []core.CoordinatorRequest
	costs   *core.RunCostReport
}

func (g *guideSession) wait(ctx context.Context) error {
	for {
		bundle, err := g.client.WaitRun(ctx, core.RunWaitInput{RunLabel: g.plan.Run, UntilQuiescent: true, TimeoutSeconds: 2})
		if err != nil {
			return err
		}
		if bundle.WokeFor == core.WokeForTimeout && bundle.BundleID == "" && !guideNeedsInput(bundle.Busy) {
			continue
		}
		if err := g.delivery(bundle); err != nil {
			return err
		}
		g.bundle = bundle
		break
	}
	return g.inspect(ctx)
}

func guideNeedsInput(busy []core.RunBusy) bool {
	for _, w := range busy {
		for _, reason := range w.Reasons {
			switch reason {
			case "approval", "question", "stalled", "progress_check", "rate_limited":
				return true
			}
		}
	}
	return false
}

func (g *guideSession) inspect(ctx context.Context) error {
	report, err := g.client.Guide(ctx, core.GuideInput{Plan: g.plan})
	if err != nil {
		return err
	}
	if len(report.Current) != len(g.plan.Tasks) {
		return errors.New("run membership changed, reopen the plan")
	}
	g.current = report.Current
	g.costs = report.Costs
	for _, r := range report.Current {
		if err := g.summary(ctx, r); err != nil {
			return err
		}
	}
	if g.costs != nil && g.costs.Budget != nil {
		b := g.costs.Budget
		fmt.Fprintf(g.out, "Budget %q: limit %d nano-AIU, reserved %d, %d unknown starts.\n", g.costs.RunID, b.LimitNanoAIU, b.ReservedNanoAIU, b.UnknownStarts)
	}
	if g.costs != nil {
		fmt.Fprintf(g.out, "Costs: %q (costs for details)\n", g.costs.Full.Summary)
	} else {
		fmt.Fprintln(g.out, "Costs not reported")
	}
	if g.plan.Joint != nil {
		fmt.Fprintf(g.out, "Joint %s: individual results only. Use joint-status to verify combined evidence or joint to request a paid review. After a changed review or interruption, joint-new NAME requests another paid review. Reuse that name with joint-status NAME.\n", strings.Join(g.plan.Joint.Writers, " + "))
	}
	if g.bundle.BundleID != "" {
		fmt.Fprintln(g.out, "Read the full delivery with bundle. Type ack to confirm receipt only.")
	}
	return nil
}

func (g *guideSession) summary(ctx context.Context, r core.CoordinatorRequest) error {
	out := g.out
	fmt.Fprintf(out, "%s   %s   %s   review %s\n", r.Name, r.Status, r.Runtime, cmp.Or(r.ReviewOutcome, "pending or unverified"))
	if r.Worktree != nil {
		fmt.Fprintf(out, "  worktree %q\n", r.Worktree.Path)
	}
	if r.Error != "" {
		fmt.Fprintf(g.out, "  Blocked: %q. See cause %s\n", r.Error, r.Name)
	}
	for _, a := range r.Approvals {
		if a.State == "pending" {
			fmt.Fprintf(g.out, "  %s awaiting approval. TUI F5 opens the oldest approval. Verify worker %s and the operation before deciding.\n", r.Name, r.WorkerID)
		} else {
			fmt.Fprintf(g.out, "  approval %s\n", a.State)
		}
	}
	for _, q := range r.Questions {
		if q.State != "pending" {
			continue
		}
		if q.Secret || len(q.Prompts) != 1 {
			fmt.Fprintln(g.out, "  Answer in the TUI.")
		} else {
			fmt.Fprintf(g.out, "  answer %s TEXT\n", r.Name)
		}
		for _, prompt := range q.Prompts {
			fmt.Fprintf(out, "  %q\n", prompt.Question)
			if len(prompt.Options) > 0 {
				fmt.Fprintf(out, "  See status %s for options.\n", r.Name)
			}
		}
	}
	if r.Stalled != nil || r.ProgressCheck != nil {
		fmt.Fprintf(out, "  Check progress with cause %s and status %s.\n", r.Name, r.Name)
	}
	if !core.RequestFinished(r.Status) {
		return nil
	}
	if r.Reply != "" {
		fmt.Fprintf(out, "  Reply excerpt %q\n", core.OneLineActivity(r.Reply, 140))
	}
	changes, err := g.client.InspectRequestChanges(ctx, r.RequestID, false)
	if err != nil {
		fmt.Fprintf(g.out, "  Unverified: %q. Inspect again.\n", err)
		return nil
	}
	if changes.Acceptance.NextAction == "" || changes.WorkerID != r.WorkerID || changes.RequestID != r.RequestID {
		return errors.New("incomplete or mismatched inspection")
	}
	a := changes.Acceptance
	state := "Blocked"
	if a.Ready {
		state = "Ready for individual inspection"
	}
	fmt.Fprintf(out, "  %s. Check result %s, check %s, required cases %s.\n", state, guideCheckResult(changes), a.CheckMatch, a.RequiredCases)
	if a.ExecutionScope != "" {
		fmt.Fprintf(out, "  %s\n", strings.ReplaceAll(a.ExecutionScope, "\n", "\n  "))
	}
	for _, blocker := range a.Blockers {
		fmt.Fprintf(out, "  • %q\n", blocker)
	}
	fmt.Fprintf(out, "  %s See diff %s.\n", a.NextAction, r.Name)
	if a.ReviewRequired && !a.ReviewVerified && r.Review == nil && len(r.Reviewer.Reviewers) > 0 {
		fmt.Fprintf(out, "  To request the missing paid review: review %s\n", r.Name)
	}
	return nil
}

func (g *guideSession) act(ctx context.Context, line string) error {
	enc := json.NewEncoder(g.out)
	action, args, _ := strings.Cut(line, " ")
	if line == "joint" || action == "joint-status" || action == "joint-new" {
		if action == "joint-new" && args == "" {
			return errors.New("joint-new NAME requests another paid review. Choose a name and reuse it after a lost response")
		}
		report, err := g.client.GuideJointCheck(ctx, g.plan, g.current, action != "joint-status", args)
		if err != nil {
			if report.Blocker != "" && report.NextAction != "" {
				return fmt.Errorf("%w\n%s", err, report.NextAction)
			}
			return err
		}
		state := "pending"
		next := "Use wait and " + strings.TrimSpace("joint-status "+args) + "."
		if report.ReadyForDecision {
			state, next = "ready for a manual decision", report.NextAction
		}
		_, err = fmt.Fprintf(g.out, "Joint %s: %s. Combined tree %s. %s\n", strings.Join(g.plan.Joint.Writers, " + "), state, report.Tree, next)
		return err
	}
	switch line {
	case "inspect":
		return g.inspect(ctx)
	case "wait":
		return g.wait(ctx)
	case "bundle":
		if g.bundle.BundleID == "" {
			return errors.New("no displayed bundle")
		}
		return enc.Encode(g.bundle)
	case "costs":
		return enc.Encode(g.costs)
	case "ack":
		id := g.bundle.BundleID
		if id == "" {
			return errors.New("no displayed bundle to confirm")
		}
		ack, err := g.client.AckDelivery(ctx, core.DeliveryAck{AckID: id})
		if err != nil {
			return err
		}
		if ack.AckID != id {
			return errors.New("missing confirmation")
		}
		g.bundle = core.RunBundle{}
		_, err = fmt.Fprintln(g.out, "Receipt confirmed. Use wait to receive the next bundle.")
		return err
	}
	name, text, _ := strings.Cut(args, " ")
	for _, r := range g.current {
		if r.Name != name {
			continue
		}
		switch {
		case action == "answer" && text != "":
			var id string
			for _, q := range r.Questions {
				if q.State == "pending" {
					if id != "" || q.Secret || len(q.Prompts) != 1 {
						return errors.New("use the TUI for multiple or secret prompts")
					}
					id = q.ID
				}
			}
			if id == "" {
				return errors.New("no pending question shown")
			}
			if err := g.client.AnswerCoordinatorQuestion(ctx, core.AnswerQuestionInput{RequestID: r.RequestID, QuestionID: id, Text: &text}); err != nil {
				return err
			}
			_, err := fmt.Fprintln(g.out, "Answer sent. Use wait for the next result.")
			return err
		case action == "follow" && text != "":
			_, err := g.client.Guide(ctx, core.GuideInput{Plan: g.plan, Follow: &core.GuideFollow{RequestID: r.RequestID, Task: text}})
			if err != nil {
				return err
			}
			return g.wait(ctx)
		case action == "review" && args == name:
			if _, err := g.client.Guide(ctx, core.GuideInput{Plan: g.plan, ReviewID: r.RequestID}); err != nil {
				return err
			}
			return g.wait(ctx)
		case action == "status" && args == name:
			status, err := g.client.Status(ctx, r.RequestID, true)
			if err != nil {
				return err
			}
			return enc.Encode(status)
		case action == "diff" && args == name:
			changes, err := g.client.InspectRequestChanges(ctx, r.RequestID, true)
			if err != nil {
				return err
			}
			return enc.Encode(changes)
		case action == "cause" && args == name:
			diagnosis, err := g.client.Diagnose(ctx, r.RequestID)
			if err != nil {
				return err
			}
			return enc.Encode(diagnosis)
		}
	}
	return errors.New("choose a listed command and an exact task name")
}

func guideCheckResult(changes core.RequestChanges) string {
	if changes.Check == nil {
		return "missing"
	}
	return changes.Check.Status
}

func (g *guideSession) delivery(b core.RunBundle) error {
	var lines strings.Builder
	if b.Repeat {
		lines.WriteString("Repeated delivery. Skip entries already handled.\n")
	}
	if b.BundleID != "" {
		fmt.Fprintf(&lines, "Delivery for %q (%d entries).\n", b.RunLabel, len(b.Entries))
		for _, entry := range b.Entries {
			fmt.Fprintf(&lines, "  %q  %s  %q\n", entry.WorkerName, entry.Status, core.OneLineActivity(cmp.Or(entry.Error, entry.Reply, entry.Kind), 100))
		}
		if b.More {
			lines.WriteString("More entries are waiting. After ack, use wait.\n")
		}
	}
	for _, w := range b.Busy {
		fmt.Fprintf(&lines, "  %q  %s. See status or the TUI for details.\n", w.WorkerName, strings.Join(w.Reasons, ", "))
	}
	_, err := io.WriteString(g.out, lines.String())
	return err
}

func (g *guideSession) preview(report core.GuideReport) error {
	plan := g.plan
	var out strings.Builder
	fmt.Fprintf(&out, "Run %q in %q from %s. One new worktree per writer.\n", plan.Run, plan.Repository, report.Preview[0].BaseCommit)
	out.WriteString("Empty model or effort uses the runtime default. Starts and reviews can incur costs.\n")
	if b := plan.Budget; b == nil {
		out.WriteString("No run budget.\n")
	} else {
		fmt.Fprintf(&out, "Run budget %q: limit %d nano-AIU, reserve %d per start. Unknown costs and insufficient funds require TUI decisions. Running calls can exceed the limit.\n", b.RunID, b.LimitNanoAIU, b.ReserveNanoAIU)
	}
	shown := make(map[core.WorkerAccessReport]string)
	for i, p := range report.Preview {
		task := plan.Tasks[i]
		fmt.Fprintf(&out, "\nWorktree %d · %s · %s model %q effort %q · commit %s\n  %q\n", i+1, task.Name, p.Runtime, p.Model, p.Effort, p.Commit, task.Task)
		if p.MaxCredits != nil {
			fmt.Fprintf(&out, "  Session soft cap %d AI credits.\n", *p.MaxCredits)
		}
		if p.AccessReport == nil {
			return errors.New("missing access report, update the service")
		}
		a := *p.AccessReport
		if prior, ok := shown[a]; ok {
			fmt.Fprintf(&out, "  Same access as %s.\n", prior)
		} else {
			shown[a] = task.Name
			fmt.Fprintf(&out, "  Read: %s (%s)\n  Write: %s\n  Git: %s\n  Command network: %s\n  Tools: %s\n  MCP: %s\n  User approvals: %s\n", a.Read.Scope, a.Read.Verification, a.Write.Scope, a.Git.Scope, a.Network.Scope, a.Tools.Scope, a.MCP.Scope, a.Approvals.Scope)
			if a.Review.Scope != "" {
				fmt.Fprintf(&out, "  Review access: %s\n", a.Review.Scope)
			}
		}
		if len(p.CheckCommands)+len(p.RequiredCases) == 0 {
			out.WriteString("  No check configured. Individual acceptance will be blocked.\n")
		}
		for _, check := range p.CheckCommands {
			fmt.Fprintf(&out, "  Host check %q\n", check)
		}
		for _, c := range p.RequiredCases {
			fmt.Fprintf(&out, "  Required host check %q: %q with %q, expect %q\n", c.Version, c.Command, c.Input, c.Expected)
		}
		if r := task.Reviewer; r != nil {
			fmt.Fprintf(&out, "  Reviewer %s model %q effort %q focus %q\n", r.Runtime, r.Model, r.Effort, r.Focus)
		} else {
			out.WriteString("  No independent review requested.\n")
		}
	}
	if j := plan.Joint; j != nil {
		if report.JointAccess == nil {
			return errors.New("missing joint reviewer access report")
		}
		a := report.JointAccess
		fmt.Fprintf(&out, "Joint reviewer: %s. %s. %s.\n", a.Read.Scope, a.MCP.Scope, a.Network.Scope)
		r := j.Reviewer
		fmt.Fprintf(&out, "Additional paid joint review on explicit request for %s: %s model %q effort %q\n", strings.Join(j.Writers, " + "), r.Runtime, r.Model, r.Effort)
	}
	fmt.Fprintf(&out, "\n%d already admitted. Type start to start the remaining writers, or quit.\n", len(report.Current))
	_, err := io.WriteString(g.out, out.String())
	return err
}
