package local

import (
	"bytes"
	"encoding/json"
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
	title string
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
// the transcript again only when its size or modification time changed.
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

	title := lastCustomTitle(file, stamp.size)
	if title == "" {
		title = firstPromptTitle(file, stamp.size)
	}
	title = cleanTitle(title)

	titleCache.Lock()
	if len(titleCache.titles) >= titleCacheLimit {
		clear(titleCache.titles)
	}
	titleCache.titles[path] = cachedTitle{stamp: stamp, title: title}
	titleCache.Unlock()

	return title
}

// lastCustomTitle finds the newest custom-title line, reading from the end in growing windows.
func lastCustomTitle(file *os.File, size int64) string {
	for window := int64(titleTailWindow); ; window *= 2 {
		offset := max(0, size-window)
		data, err := readSection(file, offset, size-offset)
		if err != nil {
			return ""
		}

		lines := bytes.Split(data, []byte("\n"))
		if offset > 0 {
			// The first line starts before the window.
			lines = lines[1:]
		}
		for i := len(lines) - 1; i >= 0; i-- {
			if !bytes.Contains(lines[i], customTitleMarker) {
				continue
			}

			var entry struct {
				Type  string `json:"type"`
				Title string `json:"customTitle"`
			}
			if json.Unmarshal(lines[i], &entry) == nil && entry.Type == "custom-title" && entry.Title != "" {
				return entry.Title
			}
		}

		if offset == 0 || window >= titleTailLimit {
			return ""
		}
	}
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
