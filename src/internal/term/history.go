// Command history for the line editor, persisted one entry per line in a
// plain text file (~/.distcachecli_history by default).

package term

import (
	"bufio"
	"os"
	"strings"
)

// DefaultHistoryLimit is how many entries are kept, as in linenoise.
const DefaultHistoryLimit = 100

// History is an ordered list of entered lines, oldest first.
type History struct {
	entries []string
	// Limit caps the number of entries; the oldest are dropped first.
	Limit int
	// Path is the file Save writes to; "", /dev/null or os.DevNull (NUL on
	// Windows) disables saving.
	Path string
	// Private, when set, reports lines that stay in memory but are never
	// written to the file (commands carrying passwords).
	Private func(line string) bool
}

// NewHistory returns an empty history that saves to path.
func NewHistory(path string) *History {
	return &History{Limit: DefaultHistoryLimit, Path: path}
}

// Len returns the number of entries.
func (h *History) Len() int { return len(h.entries) }

// At returns the i-th newest entry: At(1) is the most recent.
func (h *History) At(i int) string { return h.entries[len(h.entries)-i] }

// Add appends line unless it is empty or repeats the newest entry.
func (h *History) Add(line string) {
	if line == "" || (len(h.entries) > 0 && h.entries[len(h.entries)-1] == line) {
		return
	}
	h.entries = append(h.entries, line)
	if h.Limit > 0 && len(h.entries) > h.Limit {
		h.entries = append([]string(nil), h.entries[len(h.entries)-h.Limit:]...)
	}
}

// disabled reports whether the history file is turned off. /dev/null counts
// on every platform, since redis-cli's documentation tells users to set
// REDISCLI_HISTFILE to it.
func (h *History) disabled() bool {
	return h.Path == "" || h.Path == "/dev/null" || h.Path == os.DevNull
}

// Load reads entries from Path; a missing file is not an error.
func (h *History) Load() error {
	if h.disabled() {
		return nil
	}
	f, err := os.Open(h.Path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }() // read-only
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		h.Add(strings.TrimRight(sc.Text(), "\r"))
	}
	return sc.Err()
}

// Save writes all entries to Path, readable only by the user since lines
// may hold data the user typed.
func (h *History) Save() error {
	if h.disabled() {
		return nil
	}
	var sb strings.Builder
	for _, e := range h.entries {
		if h.Private != nil && h.Private(e) {
			continue
		}
		sb.WriteString(e)
		sb.WriteByte('\n')
	}
	return os.WriteFile(h.Path, []byte(sb.String()), 0o600)
}
