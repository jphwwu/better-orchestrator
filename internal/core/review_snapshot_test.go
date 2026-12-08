package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestIndependentReviewCoversLargePatchAndListsBinaryFiles(t *testing.T) {
	fixture := newSnapshotTest(t, ReviewerOptions{Runtime: RuntimeOpenCode})
	line := strings.Repeat("Documentation content ", 3) + "\n"
	for i := range 20 {
		fixture.write(fmt.Sprintf("guide-%02d.md", i), []byte(strings.Repeat(line, 90)+"End of guide\n"))
	}

	pngData := func(width int) []byte {
		t.Helper()
		var data bytes.Buffer
		if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, width, 1))); err != nil {
			t.Fatal(err)
		}
		return data.Bytes()
	}
	original, updated := pngData(1), pngData(2)
	fixture.write("committed.png", original)
	fixture.git("add", ".")
	fixture.commit()
	fixture.write("staged.png", original)
	fixture.git("add", "staged.png")
	fixture.write("staged.png", updated)
	fixture.write("untracked.png", original)
	fixture.write("notes.txt", []byte("Untracked review notes\n"))
	fixture.writer.reply <- "Updated the documentation"

	parent := fixture.wait(fixture.original.RequestID)
	read := fixture.turn(fixture.reviewer)
	readFile := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(read.Checkout, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	var snapshot reviewSnapshot
	if err := json.Unmarshal(readFile("changes.json"), &snapshot); err != nil {
		t.Fatal(err)
	}
	patch := readFile("committed.patch")
	if snapshot.Incomplete != "" || snapshot.Changes.Committed.Truncated ||
		len(patch) <= maxPatchBytes || !bytes.Contains(patch, []byte("guide-19.md")) ||
		bytes.Count(patch, []byte("+End of guide\n")) != 20 {
		t.Fatalf("snapshot did not cover the full %d-byte patch: incomplete %q, truncated %t",
			len(patch), snapshot.Incomplete, snapshot.Changes.Committed.Truncated)
	}

	size := int64(len(original))
	binaries := []ReviewBinaryFile{
		{Path: "committed.png", SizeBytes: size, Type: "image/png"},
		{Path: "staged.png", SizeBytes: int64(len(updated)), Type: "image/png"},
		{Path: "untracked.png", SizeBytes: size, Type: "image/png"},
	}
	if !slices.Equal(snapshot.BinaryFiles, binaries) || len(snapshot.Untracked) != 1 ||
		snapshot.Untracked[0].Path != "notes.txt" || string(readFile(snapshot.Untracked[0].SnapshotFile)) != "Untracked review notes\n" {
		t.Fatalf("binary metadata or untracked material = %+v, %+v", snapshot.BinaryFiles, snapshot.Untracked)
	}

	fixture.reviewer.reply <- `{"verdict":"clean"}`
	child, err := fixture.WaitForDelivery(t.Context(), parent.Review.ReviewerRequestID)
	if err != nil || child.Review.Status != "clean" || !slices.Equal(child.Review.BinaryFilesNotRead, binaries) ||
		!strings.Contains(child.Reply, `Binary file not read · "committed.png"`) {
		t.Fatalf("reviewer result = %+v, %v", child.Review, err)
	}
	status, err := fixture.Status(parent.RequestID)
	if err != nil || status.Review.Status != "clean" || !slices.Equal(status.Review.BinaryFilesNotRead, binaries) {
		t.Fatalf("writer status = %+v, %v", status.Review, err)
	}

	preview := inspectChanges(t, fixture.Service, parent.RequestID, true).Worktree.Committed
	if !preview.Truncated || len(preview.Patch) != maxPatchBytes {
		t.Fatalf("patch preview = %d bytes, truncated %t", len(preview.Patch), preview.Truncated)
	}
}

func TestOversizedReviewSkipsReviewersAndStopsCorrections(t *testing.T) {
	options := ReviewerOptions{
		Reviewers:      []ReviewerSpec{{Runtime: RuntimeOpenCode}, {Runtime: RuntimeOpenCode}},
		VerifyFindings: true, CorrectionRounds: 2,
	}
	fixture := newSnapshotTest(t, options)
	line := strings.Repeat("x", 1023) + "\n"
	fixture.write("staged.txt", []byte(strings.Repeat(line, 4*1024)))
	fixture.git("add", "staged.txt")
	fixture.write("untracked.txt", []byte(strings.Repeat(line, 5*1024)))
	fixture.writer.reply <- "Added staged and untracked text"

	check := func(request Request) {
		t.Helper()
		review := request.Review
		if review == nil || review.Status != "incomplete" || review.ReviewerRequestID != "" ||
			len(review.Reviewers) != 0 || review.Verification != nil ||
			!strings.Contains(review.CaptureError, "change too large to review: 9.0 MiB of 8 MiB") {
			t.Fatalf("oversized review = %+v", review)
		}
		if loop := request.Correction; loop == nil || loop.Round != 0 || len(loop.Rounds) != 1 || loop.StopReason != "incomplete review" {
			t.Fatalf("oversized correction loop = %+v", loop)
		}
	}

	writerID := fixture.original.RequestID
	result, err := fixture.WaitForDelivery(t.Context(), writerID)
	if err != nil {
		t.Fatal(err)
	}
	check(result)
	status, err := fixture.Status(writerID)
	if err != nil {
		t.Fatal(err)
	}
	check(status.Request)

	input := ReviewRequestInput{RequestID: writerID, Reviewer: ReviewerOptions{Runtime: RuntimeOpenCode}}
	receipt, err := fixture.StartIndependentReview(t.Context(), input)
	if err != nil || receipt != result.Receipt {
		t.Fatalf("standalone oversized review receipt = %+v, %v", receipt, err)
	}
	check(fixture.wait(receipt.RequestID))

	fixture.mu.Lock()
	requests := len(fixture.requests)
	fixture.mu.Unlock()
	snapshots, err := filepath.Glob(filepath.Join(fixture.stateDir, ".review-*"))
	if err != nil || requests != 1 || len(snapshots) != 0 {
		t.Fatalf("oversized review started work: %d requests, snapshots %v, error %v", requests, snapshots, err)
	}

	fixture.stop()
	fixture.WaitForShutdown()
	restored := newStartupTestService(t, fixture.stateDir, startupTestBackend{})
	status, err = restored.Status(writerID)
	if err != nil {
		t.Fatal(err)
	}
	check(status.Request)
}

func TestIndependentReviewRemainsIncompleteWhenGitOmitsTextOrSubmoduleContent(t *testing.T) {
	for _, name := range []string{"text marked binary", "submodule update"} {
		t.Run(name, func(t *testing.T) {
			fixture := newSnapshotTest(t, ReviewerOptions{Runtime: RuntimeOpenCode})
			reason := "Git omitted content that may be text"
			if name == "text marked binary" {
				fixture.write(".gitattributes", []byte("source.txt -diff\n"))
				fixture.write("source.txt", []byte("actual source\n"))
				fixture.git("add", ".")
			} else {
				head := fixture.git("rev-parse", "HEAD")
				fixture.git("update-index", "--add", "--cacheinfo", "160000,"+head+",module")
				if err := os.Mkdir(filepath.Join(fixture.checkout, "module"), 0700); err != nil {
					t.Fatal(err)
				}
				reason = "omits submodule content"
			}
			fixture.commit()
			fixture.writer.reply <- "Made the change"

			parent := fixture.wait(fixture.original.RequestID)
			fixture.turn(fixture.reviewer)
			fixture.reviewer.reply <- `{"verdict":"clean"}`
			result := fixture.wait(parent.Review.ReviewerRequestID)
			if result.Review.Status != "incomplete" || !strings.Contains(result.Review.CaptureError, reason) {
				t.Fatalf("review = %+v", result.Review)
			}
		})
	}
}

type snapshotTest struct {
	*correctionFixture
}

func newSnapshotTest(t *testing.T, options ReviewerOptions) snapshotTest {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	s, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); s.WaitForShutdown() })

	f := &correctionFixture{T: t, Service: s, stop: stop, writer: reviewRuntime(), reviewer: reviewRuntime()}
	s.backends.Register(worker.Codex, f.writer)
	s.backends.Register(worker.OpenCode, f.reviewer)
	receipt, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Update the documentation",
		WorkerOwner: WorkerOwner{OwnerID: "owner"}, Reviewer: options})
	if err != nil {
		t.Fatal(err)
	}
	f.original.Receipt = receipt
	f.checkout = f.turn(f.writer).Checkout

	return snapshotTest{f}
}

func (f snapshotTest) git(args ...string) string {
	f.Helper()
	ctx, cancel := context.WithTimeout(f.Context(), 10*time.Second)
	defer cancel()
	output, err := gitOutput(ctx, f.checkout, args...)
	if err != nil {
		f.Fatal(err)
	}
	return output
}

func (f snapshotTest) wait(id string) Request {
	f.Helper()
	ctx, cancel := context.WithTimeout(f.Context(), 45*time.Second)
	defer cancel()
	request, err := f.Wait(ctx, id)
	if err != nil {
		f.Fatal(err)
	}
	return request
}

func (f snapshotTest) write(name string, data []byte) {
	f.Helper()
	if err := os.WriteFile(filepath.Join(f.checkout, name), data, 0600); err != nil {
		f.Fatal(err)
	}
}

func (f snapshotTest) commit() {
	f.Helper()
	f.git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false",
		"commit", "-qm", "Documentation update")
}
