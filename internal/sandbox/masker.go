package sandbox

import (
	"bytes"
	"cmp"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/jphwwu/better-orchestrator/internal/redact"
)

// MinMaskedLength is the shortest ordinary value a Masker hides. Shorter
// values (a port, "test", "postgres") would mask ordinary words all over a
// build's output; they stay visible.
const MinMaskedLength = 8

// maskedValue replaces each masked value.
const maskedValue = "[masked]"

// Masker hides the values of an env file in a command's output. It is best
// effort against accidental display, not against a command that wants a
// value out: it does not catch a value changed on the way (base64, split
// with other text in between).
type Masker struct {
	// values are the masked values, longest first, so the longest value
	// that matches at a position wins.
	values [][]byte
	// first marks the bytes a value starts with.
	first [256]bool
}

// NewMasker returns a masker for the values of the KEY=VALUE entries in
// variables that have at least MinMaskedLength characters.
func NewMasker(variables []string) *Masker {
	return newMasker(variables, nil)
}

func newMasker(variables, credentials []string) *Masker {
	masker := &Masker{}
	for _, variable := range variables {
		_, value, _ := strings.Cut(variable, "=")
		if len(value) >= MinMaskedLength {
			credentials = append(credentials, value)
		}
	}
	for _, value := range credentials {
		if value == "" || slices.ContainsFunc(masker.values, func(known []byte) bool { return string(known) == value }) {
			continue
		}
		masker.values = append(masker.values, []byte(value))
		masker.first[value[0]] = true
	}
	slices.SortStableFunc(masker.values, func(a, b []byte) int { return cmp.Compare(len(b), len(a)) })
	return masker
}

// Values are the values the masker hides.
func (m *Masker) Values() []string {
	if m == nil {
		return nil
	}
	values := make([]string, 0, len(m.values))
	for _, value := range m.values {
		values = append(values, string(value))
	}
	return values
}

// Mask returns text with every value replaced.
func (m *Masker) Mask(text string) string {
	if m == nil || len(m.values) == 0 {
		return text
	}
	masked, _ := m.scan([]byte(text), true, false)
	return string(masked)
}

// scan masks data from the left, the longest value first at each position.
// Unless final, it stops where the rest of data could still become a value
// and returns that rest unmasked, for the next write.
func (m *Masker) scan(data []byte, final, afterWord bool) (masked, rest []byte) {
	masked = make([]byte, 0, len(data))
	i := 0
	for i < len(data) {
		if !m.first[data[i]] {
			masked = append(masked, data[i])
			i++
			continue
		}
		remaining := data[i:]
		matched, incomplete := 0, false
		for _, value := range m.values {
			if len(value) < MinMaskedLength {
				if i == 0 && afterWord || i > 0 && redact.WordByte(data[i-1]) {
					continue
				}
				if len(remaining) == len(value) && !final && bytes.Equal(remaining, value) {
					incomplete = true
					continue
				}
				if len(remaining) > len(value) && redact.WordByte(remaining[len(value)]) {
					continue
				}
			}
			switch {
			case len(remaining) >= len(value):
				if matched == 0 && bytes.HasPrefix(remaining, value) {
					matched = len(value)
				}
			case !final && bytes.HasPrefix(value, remaining):
				incomplete = true
			}
		}
		if incomplete {
			// A longer value may still complete here.
			break
		}
		if matched > 0 {
			masked = append(masked, maskedValue...)
			i += matched
			continue
		}
		masked = append(masked, data[i])
		i++
	}
	return masked, data[i:]
}

// Writer returns a writer that masks what it passes to out. It holds back
// the end of a write that could be the start of a value, so a value split
// across two writes is masked too; Flush passes on what it holds.
func (m *Masker) Writer(out io.Writer) *MaskingWriter {
	return &MaskingWriter{masker: m, out: out}
}

// MaskingWriter is a Masker's writer.
type MaskingWriter struct {
	masker    *Masker
	out       io.Writer
	mu        sync.Mutex
	pending   []byte
	afterWord bool
}

func (w *MaskingWriter) Write(data []byte) (int, error) {
	if w.masker == nil || len(w.masker.values) == 0 {
		return w.out.Write(data)
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	w.pending = append(w.pending, data...)
	masked, rest := w.masker.scan(w.pending, false, w.afterWord)
	if n := len(w.pending) - len(rest); n > 0 {
		w.afterWord = redact.WordByte(w.pending[n-1])
	}
	w.pending = append(w.pending[:0], rest...)
	if len(masked) > 0 {
		if _, err := w.out.Write(masked); err != nil {
			return 0, err
		}
	}
	return len(data), nil
}

// Flush passes on what the writer holds back.
func (w *MaskingWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 {
		return
	}
	masked, _ := w.masker.scan(w.pending, true, w.afterWord)
	w.pending = nil
	_, _ = w.out.Write(masked)
}
