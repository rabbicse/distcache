// The run store: one JSON file per run under <data>/runs, written to a
// temporary file and renamed so a reader never sees half a record.
package run

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrBadID is returned for a run id that is not of the form YYYY-MM-DD-NNNN.
var ErrBadID = errors.New("run: bad run id")

// idPattern is the form of a run id: the date and a sequence number per day.
var idPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-\d{4}$`)

// Store keeps run records as <dir>/runs/<id>.json. It is safe for
// concurrent use within one process.
type Store struct {
	dir  string
	mu   sync.Mutex
	logf func(format string, args ...any)
}

// OpenStore opens the store under dir, creating <dir>/runs if needed. It
// logs through the standard logger until SetLogger is called.
func OpenStore(dir string) (*Store, error) {
	runs := filepath.Join(dir, "runs")
	if err := os.MkdirAll(runs, 0o755); err != nil {
		return nil, fmt.Errorf("run: open store: %w", err)
	}
	return &Store{dir: runs, logf: log.Printf}, nil
}

// SetLogger makes the store log through l; call it before the store is
// used.
func (s *Store) SetLogger(l *log.Logger) { s.logf = l.Printf }

// path returns the file of run id, or ErrBadID.
func (s *Store) path(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("%w: %q", ErrBadID, id)
	}
	return filepath.Join(s.dir, id+".json"), nil
}

// Save writes r to its file atomically: a temporary file in the same
// directory, synced, then renamed over the old record.
func (s *Store) Save(r *Run) error {
	dst, err := s.path(r.ID)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("run: encode %s: %w", r.ID, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.CreateTemp(s.dir, r.ID+"-*.tmp")
	if err != nil {
		return fmt.Errorf("run: save %s: %w", r.ID, err)
	}
	tmp := f.Name()
	_, werr := f.Write(append(data, '\n'))
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, dst)
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("run: save %s: %w", r.ID, werr)
	}
	return nil
}

// Load reads run id. An id not of the form YYYY-MM-DD-NNNN is ErrBadID.
func (s *Store) Load(id string) (*Run, error) {
	p, err := s.path(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("run: load %s: %w", id, err)
	}
	var r Run
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("run: load %s: %w", id, err)
	}
	return &r, nil
}

// ids returns the ids of every stored run, in ascending order.
func (s *Store) ids() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("run: list: %w", err)
	}
	var ids []string
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if ok && !e.IsDir() && idPattern.MatchString(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// List returns every stored run that can be read, newest first (ids sort
// by date, then by sequence number). A file that cannot be read or decoded
// is logged and skipped, so one bad record does not hide the others; only
// a failure to read the directory is an error.
func (s *Store) List() ([]*Run, error) {
	ids, err := s.ids()
	if err != nil {
		return nil, err
	}
	runs := make([]*Run, 0, len(ids))
	for i := len(ids) - 1; i >= 0; i-- {
		r, err := s.Load(ids[i])
		if err != nil {
			s.logf("run store: skipping %s: %v", ids[i], err)
			continue
		}
		runs = append(runs, r)
	}
	return runs, nil
}

// NextID returns the next free id for the date of now (in now's location):
// YYYY-MM-DD followed by one more than the highest sequence number stored
// for that day. It does not reserve the id; the caller saves a record under
// it before asking again.
func (s *Store) NextID(now time.Time) (string, error) {
	day := now.Format("2006-01-02")
	ids, err := s.ids()
	if err != nil {
		return "", err
	}
	next := 1
	for _, id := range ids {
		rest, ok := strings.CutPrefix(id, day+"-")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(rest); err == nil && n >= next {
			next = n + 1
		}
	}
	if next > 9999 {
		return "", fmt.Errorf("run: no run ids left for %s", day)
	}
	return fmt.Sprintf("%s-%04d", day, next), nil
}
