package local

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	// titleTailWindow is the first read from the end of a transcript; it doubles up to titleTailLimit.
	titleTailWindow = 256 << 10
	titleTailLimit  = 8 << 20
	// titleHeadLimit bounds the read from the start of a transcript for the first prompt.
	titleHeadLimit   = 512 << 10
	titlePromptWords = 6
	titleRunes       = 120
	titleCacheLimit  = 256
)

var customTitleMarker = []byte(`"type":"custom-title"`)

type transcriptStamp struct {
	size     int64
	modified time.Time
}

type cachedTitle struct {
	stamp transcriptStamp
	// scanned ends the last complete line searched for a custom title. A
	// transcript only grows, so the next search starts there.
	scanned int64
	file    os.FileInfo
	title   string
}

var titleCache = struct {
	sync.Mutex
	titles map[string]cachedTitle
}{titles: make(map[string]cachedTitle)}

// conversationTranscript is the transcript of the conversation an event belongs to.
// A log written before the hook reported it only knows the subagent's transcript,
// <project>/<session>/subagents/<agent>.jsonl, which belongs to <project>/<session>.jsonl.
func conversationTranscript(event claudeSubagentEvent) string {
	if event.ConversationPath != "" {
		return event.ConversationPath
	}

	subagents := filepath.Dir(event.TranscriptPath)
	if event.TranscriptPath == "" || filepath.Base(subagents) != "subagents" {
		return ""
	}

	return filepath.Dir(subagents) + ".jsonl"
}

// claudeConversationTitle names a conversation from its transcript. It reads
// the transcript again only when its size or modification time changed, and
// then only what was added: the transcript of a running conversation changes
// about once a second and can be 100 MB long.
func claudeConversationTitle(path string) string {
	if path == "" || !filepath.IsAbs(path) || filepath.Ext(path) != ".jsonl" {
		return ""
	}

	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}

	stamp := transcriptStamp{size: info.Size(), modified: info.ModTime()}
	titleCache.Lock()
	cached, found := titleCache.titles[path]
	titleCache.Unlock()
	if found && cached.stamp == stamp {
		return cached.title
	}

	var title string
	var scanned int64
	if added := stamp.size - cached.scanned; found && cached.title != "" && os.SameFile(cached.file, info) && stamp.size > cached.stamp.size && added <= titleTailLimit {
		title, scanned = customTitleIn(file, cached.scanned, added)
		scanned += cached.scanned
		title = cleanTitle(title)
		if title == "" {
			title = cached.title
		}
	} else {
		title, scanned = lastCustomTitle(file, stamp.size)
		if title == "" {
			title = firstPromptTitle(file, stamp.size)
		}
		title = cleanTitle(title)
	}

	titleCache.Lock()
	if len(titleCache.titles) >= titleCacheLimit {
		clear(titleCache.titles)
	}
	titleCache.titles[path] = cachedTitle{stamp: stamp, scanned: scanned, file: info, title: title}
	titleCache.Unlock()

	return title
}

// lastCustomTitle finds the newest custom-title line, reading from the end in
// growing windows, and where the last complete line ends.
func lastCustomTitle(file *os.File, size int64) (string, int64) {
	for window := int64(titleTailWindow); ; window *= 2 {
		offset := max(0, size-window)
		title, scanned := customTitleIn(file, offset, size-offset)
		if title != "" || offset == 0 || window >= titleTailLimit {
			return title, offset + scanned
		}
	}
}

// customTitleIn finds the newest custom-title line of a section, and how many
// of its bytes end with the last complete line. A line cut off at either end
// of the section does not parse.
func customTitleIn(file *os.File, offset, length int64) (string, int64) {
	data := make([]byte, length)
	read, err := file.ReadAt(data, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", 0
	}
	data = data[:read]
	scanned := int64(bytes.LastIndexByte(data, '\n') + 1)

	for end := len(data); end > 0; {
		marker := bytes.LastIndex(data[:end], customTitleMarker)
		if marker < 0 {
			break
		}
		start := bytes.LastIndexByte(data[:marker], '\n') + 1
		line := data[start:]
		if stop := bytes.IndexByte(line, '\n'); stop >= 0 {
			line = line[:stop]
		}
		var entry struct {
			Type  string `json:"type"`
			Title string `json:"customTitle"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.Type == "custom-title" && entry.Title != "" {
			return entry.Title, scanned
		}
		end = start
	}

	return "", scanned
}

// firstPromptTitle is the first words of the first prompt the user typed. It
// skips injected text, which starts with a tag.
func firstPromptTitle(file *os.File, size int64) string {
	data, err := readSection(file, 0, min(size, titleHeadLimit))
	if err != nil {
		return ""
	}

	for _, line := range bytes.Split(data, []byte("\n")) {
		var entry struct {
			Type    string `json:"type"`
			IsMeta  bool   `json:"isMeta"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil || entry.Type != "user" || entry.IsMeta {
			continue
		}

		for _, text := range promptTexts(entry.Message.Content) {
			words := strings.Fields(cleanTitle(text))
			if len(words) == 0 || strings.HasPrefix(words[0], "<") {
				continue
			}

			title := strings.Join(words[:min(len(words), titlePromptWords)], " ")
			if len(words) > titlePromptWords {
				title += "…"
			}

			return title
		}
	}

	return ""
}

func promptTexts(content json.RawMessage) []string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return []string{text}
	}

	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}

	var texts []string
	for _, block := range blocks {
		if block.Type == "text" {
			texts = append(texts, block.Text)
		}
	}

	return texts
}

func readSection(file *os.File, offset, length int64) ([]byte, error) {
	return io.ReadAll(io.NewSectionReader(file, offset, length))
}

// cleanTitle makes untrusted transcript text safe for a tab: no control or
// format characters, a bounded length.
func cleanTitle(title string) string {
	title = sanitizeLabel(title)
	if utf8.RuneCountInString(title) > titleRunes {
		title = string([]rune(title)[:titleRunes]) + "…"
	}

	return title
}
