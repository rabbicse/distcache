//go:build load

// This file holds the console-edit load scenario: web console edits racing
// RESP writers on one hash field must never lose an update.

package load

import (
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/web"
)

// consoleSetJump is how far above the current value each console edit sets the
// field, so it is far above every increment reply seen before the set.
const consoleSetJump = 1_000_000

// consoleConflictText is the message a refused Confirm shows.
const consoleConflictText = "changed since you opened it, reload"

var (
	// loadCSRFRe finds the session CSRF token in a page's hx-headers.
	loadCSRFRe = regexp.MustCompile(`"X-CSRF-Token"\s*:\s*"([^"]+)"`)
	// loadOldSumRe finds the guard checksum in an edit form.
	loadOldSumRe = regexp.MustCompile(`name="oldsum" value="([^"]+)"`)
	// loadValueRe finds the current value in a hash-field edit form.
	loadValueRe = regexp.MustCompile(`(?s)<textarea[^>]*>(.*?)</textarea>`)
	// loadConfirmIDRe finds the confirm id in the fragment POST /key/edit returns.
	loadConfirmIDRe = regexp.MustCompile(`name="id" value="([^"]+)"`)
)

// loadConsole is a minimal browser on the web console: one session and its
// CSRF token. Unlike the functional-test driver it returns errors, because it
// runs off the test goroutine.
type loadConsole struct {
	base string
	hc   *http.Client
	csrf string
}

// newLoadConsole opens a session on the console at base.
func newLoadConsole(base string) (*loadConsole, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	lc := &loadConsole{base: base, hc: &http.Client{Jar: jar, Timeout: 30 * time.Second}}
	_, page, err := lc.do(http.MethodGet, "/", nil)
	if err != nil {
		return nil, err
	}
	m := loadCSRFRe.FindStringSubmatch(html.UnescapeString(page))
	if m == nil {
		return nil, fmt.Errorf("dashboard has no CSRF token")
	}
	lc.csrf = m[1]
	return lc, nil
}

// do sends one request the way htmx does and returns status and body.
func (lc *loadConsole) do(method, path string, form url.Values) (int, string, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, lc.base+path, body)
	if err != nil {
		return 0, "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-CSRF-Token", lc.csrf)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("Origin", lc.base)
	}
	resp, err := lc.hc.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

// setField runs one console edit of hash field field of key: open the row
// form, Save with the value chosen from the current one, then Confirm. It
// returns the value it tried to set and whether the edit was applied (false
// means the guard refused it as changed).
func (lc *loadConsole) setField(key, field string) (val int64, applied bool, err error) {
	q := url.Values{"k": {base64.RawURLEncoding.EncodeToString([]byte(key))}, "kind": {"hash"}, "field": {field}}
	code, form, err := lc.do(http.MethodGet, "/key/form?"+q.Encode(), nil)
	if err != nil {
		return 0, false, err
	}
	sum, cur := loadOldSumRe.FindStringSubmatch(form), loadValueRe.FindStringSubmatch(form)
	if code != http.StatusOK || sum == nil || cur == nil {
		return 0, false, fmt.Errorf("GET /key/form: %d, no oldsum or value: %.200s", code, form)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(html.UnescapeString(cur[1])), 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("form value %q is not an integer", cur[1])
	}
	val = n + consoleSetJump
	code, body, err := lc.do(http.MethodPost, "/key/edit", url.Values{
		"k": {base64.RawURLEncoding.EncodeToString([]byte(key))}, "kind": {"hash-set"}, "field": {field},
		"value": {strconv.FormatInt(val, 10)}, "oldsum": {html.UnescapeString(sum[1])},
	})
	if err != nil {
		return 0, false, err
	}
	id := loadConfirmIDRe.FindStringSubmatch(body)
	if code != http.StatusOK || id == nil {
		return 0, false, fmt.Errorf("POST /key/edit: %d, no confirm id: %.200s", code, body)
	}
	code, body, err = lc.do(http.MethodPost, "/key/confirm", url.Values{"id": {html.UnescapeString(id[1])}})
	switch {
	case err != nil:
		return 0, false, err
	case code == http.StatusOK:
		return val, true, nil
	case code == http.StatusConflict && strings.Contains(body, consoleConflictText):
		return val, false, nil
	}
	return 0, false, fmt.Errorf("POST /key/confirm: %d, neither applied nor the conflict message: %.200s", code, body)
}

// TestLoad_ConsoleEditNoLostUpdates: LOAD_CLIENTS RESP writers HINCRBY one hash
// field while a console client keeps replacing it through Save/Confirm. Each
// applied edit sets the field to (value it saw)+1,000,000, far above any
// increment reply seen before it, so the final value must equal the last
// applied set plus the increments whose reply is above that set value.
func TestLoad_ConsoleEditNoLostUpdates(t *testing.T) {
	if cfg.addr != "" {
		t.Skip("needs an in-process web console; LOAD_ADDR points at an external server")
	}
	s := newScenario(t, "console-edit")
	defer s.finish()

	console, err := web.New(web.Options{Server: s.tg.srv, Config: s.tg.conf})
	if err != nil {
		t.Fatalf("web.New: %v", err)
	}
	t.Cleanup(func() { _ = console.Close() })
	hs := httptest.NewServer(console.Handler())
	t.Cleanup(hs.Close)
	lc, err := newLoadConsole(hs.URL)
	if err != nil {
		t.Fatalf("console session: %v", err)
	}

	key := s.key("edit")
	if err := s.ctl.send("HSET", key, "n", "0"); err != nil {
		t.Fatal(err)
	}
	if err := s.ctl.flush(); err != nil {
		t.Fatal(err)
	}
	if v, err := s.ctl.read(); err != nil || v.Int != 1 {
		t.Fatalf("HSET: %v %+v", err, v)
	}

	// The console client: one edit after another until the deadline.
	var (
		applied, conflicted int
		lastSet             int64 // last applied set value; 0 is the initial value
		consoleDone         sync.WaitGroup
	)
	deadline := time.Now().Add(cfg.duration)
	consoleDone.Add(1)
	go func() {
		defer consoleDone.Done()
		for time.Now().Before(deadline) {
			val, ok, err := lc.setField(key, "n")
			if err != nil {
				s.errorf("console-edit: %v", err)
				return
			}
			if ok {
				applied++
				lastSet = val
			} else {
				conflicted++
			}
		}
	}()

	// The writers: every HINCRBY reply is kept, per worker, for the check.
	replies := make([][]int64, cfg.clients)
	s.run(runOpts{clients: cfg.clients}, func(w *worker) (int, error) {
		v, err := w.c.do("HINCRBY", key, "n", "1")
		if err != nil {
			return 0, err
		}
		if v.Type != ':' {
			return 0, fmt.Errorf("HINCRBY replied %q", v.Str)
		}
		replies[w.id] = append(replies[w.id], v.Int)
		return 1, nil
	})
	consoleDone.Wait()

	var after int64
	for _, r := range replies {
		for _, x := range r {
			if x > lastSet {
				after++
			}
		}
	}
	want := lastSet + after
	v, err := s.ctl.do("HGET", key, "n")
	if err != nil {
		t.Fatal(err)
	}
	got, err := strconv.ParseInt(string(v.Str), 10, 64)
	if err != nil {
		t.Fatalf("final HGET n = %q", v.Str)
	}
	t.Logf("console-edit confirms: applied=%d conflicted=%d; last set=%d, increments after it=%d, final=%d",
		applied, conflicted, lastSet, after, got)
	if got != want {
		t.Errorf("lost or phantom updates: final n = %d, want last set %d + %d increments after it = %d", got, lastSet, after, want)
	}
	if applied == 0 {
		t.Errorf("no console edit was applied, so the scenario proved nothing")
	}
}
