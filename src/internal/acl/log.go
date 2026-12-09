package acl

import "sync"

// logGroupWindowMs is how close in time two similar denials must be for the
// log to count them in one entry (ACL_LOG_GROUPING_MAX_TIME_DELTA).
const logGroupWindowMs = 60000

// logScan is how many recent entries are searched for a similar one.
const logScan = 10

// LogEntry is one ACL LOG entry.
type LogEntry struct {
	Count    int64
	Reason   Result
	Context  int
	Object   string
	Username string
	// Updated and Created are Unix times in milliseconds.
	Updated    int64
	Created    int64
	ClientInfo string
	ID         int64
}

// ReasonName returns the ACL LOG reason of an entry.
func (e *LogEntry) ReasonName() string {
	switch e.Reason {
	case DeniedCmd:
		return "command"
	case DeniedKey:
		return "key"
	case DeniedChannel:
		return "channel"
	case DeniedAuth:
		return "auth"
	}
	return "unknown"
}

// ContextName returns the ACL LOG context of an entry.
func (e *LogEntry) ContextName() string {
	switch e.Context {
	case CtxToplevel:
		return "toplevel"
	case CtxMulti:
		return "multi"
	case CtxLua:
		return "lua"
	case CtxModule:
		return "module"
	}
	return "unknown"
}

// Log is the ACL log: the most recent denials first, similar ones merged.
// It is safe for concurrent use.
type Log struct {
	mu      sync.Mutex
	entries []*LogEntry // newest first
	nextID  int64
}

// Add records a denial at nowMs, merging it into a similar entry among the
// ten most recent (same reason, context, object and user, within 60
// seconds), and trims the log to maxLen entries.
func (l *Log) Add(reason Result, context int, object, username, clientInfo string, nowMs int64, maxLen int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if maxLen <= 0 {
		l.entries = nil
		return
	}
	for i := 0; i < len(l.entries) && i < logScan; i++ {
		e := l.entries[i]
		d := e.Updated - nowMs
		if d < 0 {
			d = -d
		}
		if e.Reason == reason && e.Context == context && d <= logGroupWindowMs && e.Object == object && e.Username == username {
			e.Count++
			e.Updated = nowMs
			e.ClientInfo = clientInfo
			copy(l.entries[1:i+1], l.entries[:i])
			l.entries[0] = e
			return
		}
	}
	e := &LogEntry{Count: 1, Reason: reason, Context: context, Object: object, Username: username,
		Updated: nowMs, Created: nowMs, ClientInfo: clientInfo, ID: l.nextID}
	l.nextID++
	l.entries = append(l.entries, nil)
	copy(l.entries[1:], l.entries)
	l.entries[0] = e
	l.trim(maxLen)
}

// trim drops the oldest entries past maxLen. The caller holds mu.
func (l *Log) trim(maxLen int) {
	if len(l.entries) > maxLen {
		clear(l.entries[maxLen:])
		l.entries = l.entries[:maxLen]
	}
}

// Trim drops the oldest entries past maxLen, as a smaller acllog-max-len
// does on the next denial.
func (l *Log) Trim(maxLen int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.trim(max(maxLen, 0))
}

// Entries returns copies of up to n entries, newest first.
func (l *Log) Entries(n int) []LogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	n = min(n, len(l.entries))
	out := make([]LogEntry, n)
	for i := range out {
		out[i] = *l.entries[i]
	}
	return out
}

// Reset empties the log. Entry IDs keep counting, as in Redis.
func (l *Log) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = nil
}

// Len returns the number of entries.
func (l *Log) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}
