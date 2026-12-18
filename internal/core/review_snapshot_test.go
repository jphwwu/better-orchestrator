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
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestIndependentReviewCoversLargePatchAndListsBinaryFilesMarkedAsText(t *testing.T) {
	t.Parallel()
	fixture := newSnapshotTest(t, ReviewerOptions{Runtime: RuntimeOpenCode})
	fixture.write(".gitattributes", []byte("*.png diff\n"))
	line := strings.Repeat("Documentation content ", 3) + "\n"
	for i := range 20 {
		fixture.write(fmt.Sprintf("guide-%02d.md", i), []byte(strings.Repeat(line, 90)+"End of guide\n"))
	}

	original, updated := reviewTestPNG(t, 1), reviewTestPNG(t, 2)
	const committedImage = "committed[1].png"
	fixture.write(committedImage, original)
	fixture.git("add", ".")
	fixture.commit()

	imagePath := filepath.Join(fixture.checkout, committedImage)
	if err := os.Remove(imagePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(imagePath, 0700); err != nil {
		t.Fatal(err)
	}
	const replacement = "Text under the former image path\n"
	fixture.write(committedImage+"/notes.txt", []byte(replacement))
	fixture.write("staged.png", original)
	fixture.git("add", "-A")
	fixture.write("staged.png", updated)
	fixture.write("untracked.png", original)
	const notes = "BMI report\nUntracked review notes\n"
	fixture.write("notes.txt", []byte(notes))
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
	for _, name := range []string{"committed.patch", "staged.patch", "unstaged.patch"} {
		data := readFile(name)
		if bytes.Contains(data, []byte(".png b/")) || bytes.ContainsRune(data, 0) {
			t.Errorf("%s contains a diff for a binary file", name)
		}
	}
	if !bytes.Contains(readFile("staged.patch"), []byte("+"+replacement)) {
		t.Error("staged patch omitted source text under the former image path")
	}

	size := int64(len(original))
	binaries := []ReviewBinaryFile{
		{Path: committedImage, SizeBytes: size, Type: "image/png"},
		{Path: "staged.png", SizeBytes: int64(len(updated)), Type: "image/png"},
		{Path: "untracked.png", SizeBytes: size, Type: "image/png"},
	}
	if !slices.Equal(snapshot.BinaryFiles, binaries) || len(snapshot.Untracked) != 1 ||
		snapshot.Untracked[0].Path != "notes.txt" || string(readFile(snapshot.Untracked[0].SnapshotFile)) != notes {
		t.Fatalf("binary metadata or untracked material = %+v, %+v", snapshot.BinaryFiles, snapshot.Untracked)
	}

	fixture.reviewer.reply <- `{"verdict":"clean"}`
	child, err := fixture.WaitForDelivery(t.Context(), parent.Review.ReviewerRequestID)
	if err != nil || child.Review.Status != "clean" || !slices.Equal(child.Review.BinaryFilesNotRead, binaries) ||
		!strings.Contains(child.Reply, `Binary file not read · "committed[1].png"`) {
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

func TestIndependentReviewFlagsUnsupportedUnicodeText(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, contents, encoding string
		tracked                  bool
	}{
		{"untracked UTF-16LE with BOM", "\xff\xfeN\x00o\x00t\x00e\x00s\x00\n\x00", "UTF-16", false},
		{"tracked UTF-16LE with BOM", "\xff\xfeN\x00o\x00t\x00e\x00s\x00\n\x00", "UTF-16", true},
		{"untracked UTF-16LE without BOM", "N\x00o\x00t\x00e\x00s\x00\n\x00", "UTF-16", false},
		{"tracked UTF-16BE without BOM", "\x00N\x00o\x00t\x00e\x00s\x00\n", "UTF-16", true},
		{"untracked UTF-16LE with a zero-width space", "H\x00i\x00\x0b\x20\n\x00", "UTF-16", false},
		{"tracked UTF-16BE with a zero-width space", "\x00H\x00i\x20\x0b\x00\n", "UTF-16", true},
		{"untracked UTF-16LE with a private-use character", "N\x00o\x00t\x00\x00\xe0e\x00s\x00", "UTF-16", false},
		{"untracked UTF-16LE without ASCII", "\x00\x01\x00\x02\xa3\x03", "UTF-16", false},
		{"untracked UTF-32BE without BOM", "\x00\x00\x00N\x00\x00\x00o\x00\x00\x00t\x00\x00\x00e", "UTF-32", false},
		{"tracked UTF-32LE without BOM", "N\x00\x00\x00o\x00\x00\x00t\x00\x00\x00e\x00\x00\x00", "UTF-32", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newSnapshotTest(t, ReviewerOptions{Runtime: RuntimeOpenCode})
			fixture.write("notes.txt", []byte(test.contents))
			if test.tracked {
				fixture.git("add", "notes.txt")
				fixture.commit()
			}
			fixture.writer.reply <- "Added notes"

			parent := fixture.wait(fixture.original.RequestID)
			fixture.turn(fixture.reviewer)
			fixture.reviewer.reply <- `{"verdict":"clean"}`
			result := fixture.wait(parent.Review.ReviewerRequestID)
			if result.Review.Status != "incomplete" || len(result.Review.BinaryFilesNotRead) != 0 ||
				!strings.Contains(result.Review.CaptureError, test.encoding) {
				t.Fatalf("review = %+v", result.Review)
			}
		})
	}
}

func TestIndependentReviewListsPDFWithBinaryHeaderComment(t *testing.T) {
	t.Parallel()
	fixture := newSnapshotTest(t, ReviewerOptions{Runtime: RuntimeOpenCode})
	pdf := []byte("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n1 0 obj\n<< /Type /Catalog >>\nendobj\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n")
	fixture.write("manual.pdf", pdf)
	fixture.writer.reply <- "Added the manual"

	parent := fixture.wait(fixture.original.RequestID)
	fixture.turn(fixture.reviewer)
	fixture.reviewer.reply <- `{"verdict":"clean"}`
	result := fixture.wait(parent.Review.ReviewerRequestID)
	binaries := []ReviewBinaryFile{{Path: "manual.pdf", SizeBytes: int64(len(pdf)), Type: "application/pdf"}}
	if result.Review.Status != "clean" || !slices.Equal(result.Review.BinaryFilesNotRead, binaries) {
		t.Fatalf("review = %+v", result.Review)
	}
}

func TestReviewBinaryTypeChecksSignaturesBeforeTheNULFreeShortcut(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, prefix, kind string
	}{
		{"PDF with a binary comment", "%PDF-1.7\r\n%\xe2\xe3\xcf\xd3\r\n1 0 obj", "application/pdf"},
		{"PNG without NUL", "\x89PNG\r\n\x1a\nabc", "image/png"},
		{"JPEG without NUL", "\xff\xd8\xff\xe1Exif", "image/jpeg"},
		{"ZIP without NUL", "PK\x03\x04\x14\x03", "application/zip"},
		{"GIF with a wide screen", "GIF89a\x90\x01\x2c\x01\xf7", "image/gif"},
		{"text starting with GIF89a and a line break", "GIF89a\nsecond line\n", ""},
		{"text starting with GIF89a and a tab", "GIF89a\t\t\t\tx", ""},
		{"text starting with GIF89a and UTF-8", "GIF89a \xc3\xa4\xc3\xb6 text", ""},
		{"GIF with a control byte", "GIF87a\x01\x02\x03\x04", "image/gif"},
		{"PDF with a UTF-8 comment", "%PDF-1.4\n%\xc3\xa4\xc3\xb6\xc3\xbc\xc3\x9f\n1 0 obj", ""},
		{"PDF header alone", "%PDF-1.7\n1 0 obj\n", ""},
		{"PDF header with Latin-1 text", "%PDF-1.7\nr\xe9sum\xe9\n", ""},
		{"PDF comment of two high bytes", "%PDF-1.7\n%\xe2\xe3\n", ""},
		{"text starting with GIF89a", "GIF89a is a format\n", ""},
		{"text starting with PK", "PK is a prefix\n", ""},
		{"text starting with a UTF-8 BOM", "\xef\xbb\xbf%PDF-1.7\n%\xe2\xe3\xcf\xd3\n", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			kind, err := reviewBinaryType([]byte(test.prefix))
			if kind != test.kind || err != nil {
				t.Fatalf("reviewBinaryType = %q, %v; want %q", kind, err, test.kind)
			}
		})
	}
}

func TestReviewBinaryTypeNeverListsPossibleUnicodeText(t *testing.T) {
	t.Parallel()
	for name, prefix := range map[string]string{
		"UTF-16LE with a zero-width space":      "H\x00i\x00\x0b\x20\n\x00",
		"UTF-16BE with a zero-width joiner":     "\x00H\x00i\x20\x0d\x00\n",
		"UTF-16LE with an unassigned character": "H\x00i\x00\xff\xff\n\x00",
		"UTF-16LE with a trailing odd byte":     "H\x00i\x00\n\x00\x01",
		"UTF-32LE with a zero-width space":      "H\x00\x00\x00i\x00\x00\x00\x0b\x20\x00\x00\n\x00\x00\x00",
	} {
		t.Run(name, func(t *testing.T) {
			kind, err := reviewBinaryType([]byte(prefix))
			if kind != "" || err == nil {
				t.Fatalf("reviewBinaryType = %q, %v; want an error", kind, err)
			}
		})
	}
}

func TestIndependentReviewRetainsTextOnEitherSideOfABinaryChange(t *testing.T) {
	t.Parallel()
	fixture := newSnapshotTest(t, ReviewerOptions{Runtime: RuntimeOpenCode})
	image := reviewTestPNG(t, 1)
	fixture.write("old-image.png", image)
	fixture.write("new-image.png", []byte("Prior text without a final newline"))
	fixture.git("add", ".")
	fixture.commit()

	const pointer = "version https://git-lfs.github.com/spec/v1\n" +
		"oid sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\nsize 100\n"
	fixture.write("old-image.png", []byte(pointer))
	fixture.git("add", "old-image.png")
	fixture.write("new-image.png", image)
	fixture.writer.reply <- "Changed the assets"

	parent := fixture.wait(fixture.original.RequestID)
	read := fixture.turn(fixture.reviewer)
	for patch, want := range map[string]string{
		"staged.patch":   "+" + strings.ReplaceAll(strings.TrimSuffix(pointer, "\n"), "\n", "\n+") + "\n",
		"unstaged.patch": "-Prior text without a final newline\n\\ No newline at end of file\n",
	} {
		data, err := os.ReadFile(filepath.Join(read.Checkout, patch))
		if err != nil || !bytes.Contains(data, []byte(want)) || bytes.ContainsRune(data, 0) {
			t.Errorf("%s = %q, %v", patch, data, err)
		}
	}

	fixture.reviewer.reply <- `{"verdict":"clean"}`
	result := fixture.wait(parent.Review.ReviewerRequestID)
	binaries := []ReviewBinaryFile{
		{Path: "new-image.png", SizeBytes: int64(len(image)), Type: "image/png"},
		{Path: "old-image.png", SizeBytes: int64(len(image)), Type: "image/png"},
	}
	if result.Review.Status != "clean" || !slices.Equal(result.Review.BinaryFilesNotRead, binaries) {
		t.Fatalf("review = %+v", result.Review)
	}
}

func TestIndependentReviewCapturesTextAlongsideManyLongBinaryPaths(t *testing.T) {
	t.Parallel()
	fixture := newSnapshotTest(t, ReviewerOptions{Runtime: RuntimeOpenCode})
	dir := strings.Repeat("a", 125) + "/" + strings.Repeat("b", 125)
	if err := os.MkdirAll(filepath.Join(fixture.checkout, dir), 0700); err != nil {
		t.Fatal(err)
	}

	const binaryCount, textCount = 1100, 150
	image := reviewTestPNG(t, 1)
	for i := range binaryCount {
		fixture.write(fmt.Sprintf("%s/image-%04d.png", dir, i), image)
	}
	for i := range textCount {
		fixture.write(fmt.Sprintf("%s/guide-%04d.md", dir, i), []byte("Review this guide.\n"))
	}
	fixture.git("add", ".")
	fixture.commit()
	fixture.writer.reply <- "Added the documentation"

	parent := fixture.wait(fixture.original.RequestID)
	read := fixture.turn(fixture.reviewer)
	patch, err := os.ReadFile(filepath.Join(read.Checkout, "committed.patch"))
	if err != nil || bytes.Count(patch, []byte("+Review this guide.\n")) != textCount || bytes.Contains(patch, []byte(".png")) {
		t.Fatalf("text capture was incomplete or contained images: patch %d bytes, error %v", len(patch), err)
	}

	fixture.reviewer.reply <- `{"verdict":"clean"}`
	result := fixture.wait(parent.Review.ReviewerRequestID)
	if result.Review.Status != "clean" || len(result.Review.BinaryFilesNotRead) != binaryCount {
		t.Fatalf("review status = %s, capture error = %q, binary files = %d",
			result.Review.Status, result.Review.CaptureError, len(result.Review.BinaryFilesNotRead))
	}
}

func TestOversizedReviewSkipsReviewersAndStopsCorrections(t *testing.T) {
	t.Parallel()
	options := ReviewerOptions{
		Reviewers:      []ReviewerSpec{{Runtime: RuntimeOpenCode}, {Runtime: RuntimeOpenCode}},
		VerifyFindings: profilePointer(true), CorrectionRounds: 2,
	}
	fixture := newSnapshotTest(t, options)
	line := strings.Repeat("x", 1023) + "\n"
	fixture.write("staged.txt", reviewTestPNG(t, 1))
	fixture.git("add", "staged.txt")
	fixture.commit()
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
	if err != nil || !reflect.DeepEqual(receipt, result.Receipt) {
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
	t.Parallel()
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

func reviewTestPNG(t *testing.T, width int) []byte {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, width, 1))); err != nil {
		t.Fatal(err)
	}

	return data.Bytes()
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
