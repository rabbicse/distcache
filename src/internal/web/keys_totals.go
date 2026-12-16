// Totals for the key list (GET /keys): how many keys there are, the memory
// they take together and what value compression saves, from INFO memory and
// INFO keyspace. Both are counters the server keeps up to date, so the strip
// costs two INFO calls and no scan. The list also keeps a running total of
// the rows it has shown, carried in the Load more link.

package web

import (
	"fmt"
	"strconv"
	"strings"
)

// keysTotals is the summary strip above the key list.
type keysTotals struct {
	// Keys counts the selected database; DB is its number. AllKeys counts
	// every database and is shown only when it differs.
	Keys, AllKeys int64
	DB            int
	// Memory is the memory of every key in every database (used_memory_
	// dataset), Dataset the same in bytes, PerKey that over AllKeys.
	Memory, PerKey string
	Dataset        int64
	// Comp is set when any value is stored compressed.
	Comp *compTotals
}

// compTotals sums up value compression over the keyspace.
type compTotals struct {
	Values           int64
	Original, Stored string
	// Saved is the bytes compression keeps out of memory, Pct the same as a
	// share of the original length, Ratio original over stored.
	Saved, Pct, Ratio string
	// Bar is the stored length as a percentage of the original, for the
	// two-bar picture.
	Bar int
}

// KeysText and AllKeysText render the counts with thousands separators.
func (t *keysTotals) KeysText() string    { return groupDigits(t.Keys) }
func (t *keysTotals) AllKeysText() string { return groupDigits(t.AllKeys) }

// ValuesText counts the compressed values, e.g. "1 value", "1,204 values".
func (c *compTotals) ValuesText() string {
	if c.Values == 1 {
		return "1 value"
	}
	return groupDigits(c.Values) + " values"
}

// groupDigits writes n with a comma between each group of three digits.
func groupDigits(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	for i := range len(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// infoFields parses the name:value lines of an INFO reply.
func infoFields(text string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && !strings.HasPrefix(k, "#") {
			m[k] = v
		}
	}
	return m
}

// buildKeysTotals assembles the strip from the INFO memory and INFO keyspace
// replies and the current database.
func buildKeysTotals(memInfo, ksInfo string, db int) *keysTotals {
	t := &keysTotals{DB: db}
	for _, m := range infoDBRe.FindAllStringSubmatch(ksInfo, -1) {
		n, _ := strconv.Atoi(m[1])
		k, _ := strconv.ParseInt(m[2], 10, 64)
		t.AllKeys += k
		if n == db {
			t.Keys = k
		}
	}
	f := infoFields(memInfo)
	num := func(name string) int64 { n, _ := strconv.ParseInt(f[name], 10, 64); return n }
	dataset := num("used_memory_dataset")
	t.Memory, t.Dataset = humanBytes(dataset), dataset
	if t.AllKeys > 0 {
		t.PerKey = humanBytes(dataset / t.AllKeys)
	}
	if vals, orig, stored := num("compressed_values"), num("compressed_bytes_original"), num("compressed_bytes_stored"); vals > 0 && orig > 0 {
		c := &compTotals{Values: vals, Original: humanBytes(orig), Stored: humanBytes(stored)}
		c.Saved = humanBytes(max(0, orig-stored))
		c.Pct = fmt.Sprintf("%.0f%%", 100*float64(max(0, orig-stored))/float64(orig))
		if stored > 0 {
			c.Ratio = fmt.Sprintf("%.1f×", float64(orig)/float64(stored))
		}
		c.Bar = int(min(100, max(1, (stored*100+orig/2)/orig)))
		t.Comp = c
	}
	return t
}

// loadKeysTotals reads the selected database and the two INFO sections for
// the strip.
func loadKeysTotals(s *session) (*keysTotals, error) {
	ci, err := s.doOK("CLIENT", "INFO")
	if err != nil {
		return nil, err
	}
	db := 0
	for _, f := range strings.Fields(string(ci.Str)) {
		if n, ok := strings.CutPrefix(f, "db="); ok {
			db, _ = strconv.Atoi(n)
		}
	}
	mem, err := s.doOK("INFO", "memory")
	if err != nil {
		return nil, err
	}
	ks, err := s.doOK("INFO", "keyspace")
	if err != nil {
		return nil, err
	}
	return buildKeysTotals(string(mem.Str), string(ks.Str), db), nil
}

// shownTotals is the running count and memory of the rows the list has
// shown so far, across Load more batches.
type shownTotals struct {
	Keys, Bytes int64
}

// Text renders the running total, e.g. "Listed so far: 120 keys, 48.2 KiB
// in memory".
func (t shownTotals) Text() string {
	noun := "keys"
	if t.Keys == 1 {
		noun = "key"
	}
	return fmt.Sprintf("Listed so far: %s %s, %s in memory", groupDigits(t.Keys), noun, humanBytes(t.Bytes))
}

// parseShown reads the running total from the Load more link's sn and sb
// parameters; anything malformed starts again from zero.
func parseShown(sn, sb string) shownTotals {
	if !isDigits(sn) || !isDigits(sb) {
		return shownTotals{}
	}
	n, err1 := strconv.ParseInt(sn, 10, 64)
	b, err2 := strconv.ParseInt(sb, 10, 64)
	if err1 != nil || err2 != nil {
		return shownTotals{}
	}
	return shownTotals{Keys: n, Bytes: b}
}
