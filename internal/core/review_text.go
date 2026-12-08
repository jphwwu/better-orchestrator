package core

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"unicode"
	"unicode/utf16"
)

func looksLikeBOMlessUnicode(prefix []byte) bool {
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		if looksLikeUTF32(prefix, order) || looksLikeUTF16(prefix, order) {
			return true
		}
	}

	return false
}

func looksLikeUTF32(prefix []byte, order binary.ByteOrder) bool {
	if len(prefix)%4 != 0 {
		return false
	}

	units := len(prefix) / 4
	for i := range units {
		if !readableReviewRune(rune(order.Uint32(prefix[i*4:]))) {
			return false
		}
	}

	return units > 0
}

func looksLikeUTF16(prefix []byte, order binary.ByteOrder) bool {
	if len(prefix)%2 != 0 {
		return false
	}

	units := make([]uint16, len(prefix)/2)
	for i := range units {
		units[i] = order.Uint16(prefix[i*2:])
	}

	// A NUL-containing sample can be ambiguous. A readable decoding makes
	// the capture incomplete, including for text with no ASCII characters.
	for _, r := range utf16.Decode(units) {
		if !readableReviewRune(r) {
			return false
		}
	}

	return len(units) > 0
}

func readableReviewRune(r rune) bool {
	return unicode.IsPrint(r) || unicode.IsSpace(r)
}

type reviewTextSide struct {
	name   string
	mode   string
	object string
	before bool
}

// Show the complete textual side as a deletion or addition when the other
// side was omitted. The manifest retains the path and its binary metadata.
func (side reviewTextSide) writePatch(ctx context.Context, path string, env []string, patch *limitedPatch) error {
	body := &reviewPatchBody{
		patch:  limitedPatch{limit: patch.limit - int64(patch.text.Len())},
		marker: '+',
	}
	if side.before {
		body.marker = '-'
	}
	if err := side.read(ctx, path, env, body); err != nil {
		return err
	}

	before, after := "a/"+side.name, "b/"+side.name
	fmt.Fprintf(patch, "diff --git %q %q\n", before, after)
	if side.before {
		fmt.Fprintf(patch, "deleted file mode %s\n", side.mode)
		if body.lines != 0 {
			fmt.Fprintf(patch, "--- %q\n+++ /dev/null\n@@ -1,%d +0,0 @@\n", before, body.lines)
		}
	} else {
		fmt.Fprintf(patch, "new file mode %s\n", side.mode)
		if body.lines != 0 {
			fmt.Fprintf(patch, "--- /dev/null\n+++ %q\n@@ -0,0 +1,%d @@\n", after, body.lines)
		}
	}

	if body.continued {
		fmt.Fprint(&body.patch, "\n\\ No newline at end of file\n")
	}

	patch.Write([]byte(body.patch.text.String()))
	patch.size += body.patch.size - int64(body.patch.text.Len())
	return nil
}

func (side reviewTextSide) read(ctx context.Context, path string, env []string, dest io.Writer) error {
	if !zeroObjectID(side.object) {
		command := reviewGitCommand(ctx, path, env, "cat-file", "blob", side.object)
		command.Stdout = dest
		return command.Run()
	}

	file, _, _, err := openReviewWorktreeContent(path, side.name)
	if err != nil {
		return err
	}
	defer file.Close()

	_, err = io.Copy(dest, revisionReader{ctx, file})
	return err
}

type reviewPatchBody struct {
	patch     limitedPatch
	lines     int64
	marker    byte
	continued bool
}

func (body *reviewPatchBody) Write(data []byte) (int, error) {
	size := len(data)
	for len(data) > 0 {
		if !body.continued {
			body.patch.Write([]byte{body.marker})
			body.lines++
		}

		newline := bytes.IndexByte(data, '\n')
		body.continued = newline < 0
		if body.continued {
			body.patch.Write(data)
			break
		}

		body.patch.Write(data[:newline+1])
		data = data[newline+1:]
	}

	return size, nil
}
