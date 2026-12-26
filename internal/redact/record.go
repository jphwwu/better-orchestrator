package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// Record rewrites JSON values, never serialized syntax. Keep status codes,
// token counts and IDs intact. Omit raw provider bodies and headers, and
// individual deltas that can be joined back into a credential.
func (f Filter) Record(data []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var root any
	if !json.Valid(data) || decoder.Decode(&root) != nil {
		return nil, errors.New("invalid runtime record")
	}
	return json.Marshal(f.recordValue(root))
}

// RecordLines filters the events together so that adjacent records can
// complete a text fragment. A malformed record never falls back to raw text.
func (f Filter) RecordLines(content string) (string, error) {
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.UseNumber()
	var events []any
	for {
		var event any
		err := decoder.Decode(&event)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", errors.New("invalid runtime record")
		}
		events = append(events, event)
	}
	f.recordParts(events)
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	for _, event := range events {
		if err := encoder.Encode(f.recordValue(event)); err != nil {
			return "", err
		}
	}
	return out.String(), nil
}

func (f Filter) recordValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			switch strings.ToLower(key) {
			case "headers", "requestheaders", "responseheaders", "body", "requestbody", "responsebody", "delta", "textdelta", "contentdelta":
				v[key] = hidden
			default:
				if _, ok := child.(string); ok && Sensitive(key) {
					v[key] = hidden
				} else {
					v[key] = f.recordValue(child)
				}
			}
		}
	case []any:
		f.recordParts(v)
		for i, child := range v {
			v[i] = f.recordValue(child)
		}
	case string:
		return f.plain(v)
	}
	return value
}

func (f Filter) recordParts(parts []any) {
	if len(parts) < 2 || len(f.values) == 0 {
		return
	}
	var text []string
	var fields []map[string]any
	for _, part := range parts {
		field, _ := part.(map[string]any)
		if value, ok := field["text"].(string); ok {
			fields = append(fields, field)
			text = append(text, value)
		}
	}
	f.cleanParts(text)
	for i, field := range fields {
		field["text"] = text[i]
	}
}

// Find occurrences across the original text parts, then project just the
// matched byte ranges back to the parts. A suffix such as "password" on
// its own is not evidence that the adjacent text contains a credential.
func (f Filter) cleanParts(parts []string) {
	if len(parts) < 2 {
		return
	}
	joined := strings.Join(parts, "")
	type span struct{ start, end int }
	var matches []span
	for _, value := range f.values {
		for pos := 0; pos < len(joined); {
			i := strings.Index(joined[pos:], value)
			if i < 0 {
				break
			}
			i += pos
			pos = i + len(value)
			if len(value) < 8 && !wholeWord(joined, i, pos) {
				continue
			}
			matches = append(matches, span{i, pos})
		}
	}
	if len(matches) == 0 {
		return
	}
	slices.SortFunc(matches, func(a, b span) int { return a.start - b.start })
	start, skip := 0, 0
	for i, part := range parts {
		end := start + len(part)
		var clean strings.Builder
		for len(matches) > 0 && matches[0].start < end {
			m := matches[0]
			matches = matches[1:]
			if m.start >= skip {
				clean.WriteString(joined[max(start, skip):m.start])
				clean.WriteString(hidden)
			}
			skip = max(skip, m.end)
		}
		if skip < end {
			clean.WriteString(joined[max(start, skip):end])
		}
		parts[i] = clean.String()
		start = end
	}
}

// jsonText edits only string values. Byte offsets come from the decoder,
// so a masked quote cannot change a review verdict's structure, and the
// original spelling and layout of unaffected fields stay intact.
func (f Filter) jsonText(text string) string {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	type edit struct {
		start, end      int
		original, clean string
	}
	var edits []edit
	var parts []string
	var indices []int
	key := ""
	endOfJSON := len(strings.TrimRight(text, " \n\t\r"))
	for int(decoder.InputOffset()) < endOfJSON {
		before := int(decoder.InputOffset())
		token, err := decoder.Token()
		if err != nil {
			return hidden
		}
		value, ok := token.(string)
		if !ok {
			key = ""
			continue
		}
		end := int(decoder.InputOffset())
		if strings.HasPrefix(strings.TrimLeft(text[end:], " \n\t\r"), ":") {
			key = value
			continue
		}
		// The reviewer and verifier use these values to identify a
		// decision, even if a short credential happens to be the same word.
		if key == "verdict" && (value == "clean" || value == "findings" || value == "incomplete") ||
			key == "status" && (value == "confirmed" || value == "refuted") {
			key = ""
			continue
		}
		clean := value
		if Sensitive(key) {
			clean = hidden
		}
		if key == "text" && len(f.values) != 0 {
			parts = append(parts, value)
			indices = append(indices, len(edits))
		}
		edits = append(edits, edit{before + strings.IndexByte(text[before:end], '"'), end, value, clean})
		key = ""
	}
	f.cleanParts(parts)
	for i, index := range indices {
		edits[index].clean = parts[i]
	}
	var out strings.Builder
	start := 0
	for _, item := range edits {
		clean := f.plain(item.clean)
		if clean != item.original {
			out.WriteString(text[start:item.start])
			quoted, _ := json.Marshal(clean)
			out.Write(quoted)
			start = item.end
		}
	}
	if start == 0 {
		return text
	}
	out.WriteString(text[start:])
	return out.String()
}
