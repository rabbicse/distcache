// Web console editing end-to-end tests: the real distcache-server binary
// serves the console, a plain HTTP client plays the browser's Save and
// Confirm clicks, and go-redis reads the data back over RESP.
package e2e

import (
	"context"
	"encoding/base64"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

var (
	// editCSRFRe finds the session CSRF token in a page's hx-headers.
	editCSRFRe = regexp.MustCompile(`"X-CSRF-Token"\s*:\s*"([^"]+)"`)
	// editLoginCSRFRe finds the pre-session token in the login form.
	editLoginCSRFRe = regexp.MustCompile(`name="csrf" value="([^"]+)"`)
	// editOldSumRe finds the guard checksum in an edit form.
	editOldSumRe = regexp.MustCompile(`name="oldsum" value="([^"]+)"`)
	// editConfirmIDRe finds the confirm id in the fragment POST /key/edit returns.
	editConfirmIDRe = regexp.MustCompile(`name="id" value="([^"]+)"`)
)

// editConflictText is what a failed guard shows.
const editConflictText = "changed since you opened it, reload"

// headerTransport adds fixed headers to every request it sends.
type headerTransport struct {
	header http.Header
}

// RoundTrip sends req with the fixed headers added.
func (h headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for k, v := range h.header {
		req.Header[k] = v
	}
	return http.DefaultTransport.RoundTrip(req)
}

// editBrowser is one browser on a console: its own cookie jar and the CSRF
// token read from the dashboard.
type editBrowser struct {
	t    *testing.T
	base string
	hc   *http.Client
	csrf string
}

// newEditBrowser returns a browser on the console at base whose requests all
// carry extra headers; it has no session until it loads a page or logs in.
func newEditBrowser(t *testing.T, base string, extra http.Header) *editBrowser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: headerTransport{header: extra}}
	return &editBrowser{t: t, base: base, hc: hc}
}

// openConsole waits for the console at base and returns a passwordless
// browser with a session and its CSRF token.
func openConsole(t *testing.T, base string) *editBrowser {
	t.Helper()
	waitHTTP(t, base+"/")
	b := newEditBrowser(t, base, nil)
	_, page := b.get("/")
	b.readCSRF(page)
	return b
}

// readCSRF takes the session token from a console page's hx-headers.
func (b *editBrowser) readCSRF(page string) {
	b.t.Helper()
	m := editCSRFRe.FindStringSubmatch(html.UnescapeString(page))
	if m == nil {
		b.t.Fatalf("page has no CSRF token:\n%.300s", page)
	}
	b.csrf = m[1]
}

// get fetches path and returns the status and body.
func (b *editBrowser) get(path string) (int, string) {
	b.t.Helper()
	code, body := httpGet(b.t, b.hc, b.base+path)
	return code, body
}

// postRaw posts form to path the way htmx does; withCSRF adds the token.
func (b *editBrowser) postRaw(path string, form url.Values, withCSRF bool) (int, string) {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, b.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Origin", b.base)
	if withCSRF {
		req.Header.Set("X-CSRF-Token", b.csrf)
	}
	resp, err := b.hc.Do(req)
	if err != nil {
		b.t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }() // best-effort: test teardown
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// post posts form to path with the session's CSRF token.
func (b *editBrowser) post(path string, form url.Values) (int, string) {
	b.t.Helper()
	return b.postRaw(path, form, true)
}

// login signs in with password and reads the CSRF token off the dashboard.
func (b *editBrowser) login(password string) {
	b.t.Helper()
	code, page := b.get("/login")
	m := editLoginCSRFRe.FindStringSubmatch(page)
	if code != http.StatusOK || m == nil {
		b.t.Fatalf("GET /login: %d, no csrf field:\n%.300s", code, page)
	}
	form := url.Values{"csrf": {html.UnescapeString(m[1])}, "username": {"default"}, "password": {password}}
	if code, body := b.postRaw("/login", form, false); code != http.StatusOK {
		b.t.Fatalf("POST /login: %d\n%.300s", code, body)
	}
	code, dash := b.get("/")
	if code != http.StatusOK {
		b.t.Fatalf("dashboard after login: %d", code)
	}
	b.readCSRF(dash)
}

// formOldSum opens the edit form at path (a /key/form query) and returns the
// guard checksum it carries, as a click on the row does.
func (b *editBrowser) formOldSum(query url.Values) string {
	b.t.Helper()
	code, form := b.get("/key/form?" + query.Encode())
	m := editOldSumRe.FindStringSubmatch(form)
	if code != http.StatusOK || m == nil {
		b.t.Fatalf("GET /key/form?%s: %d, no oldsum:\n%.300s", query.Encode(), code, form)
	}
	return html.UnescapeString(m[1])
}

// save posts /key/edit for key and returns the confirm id.
func (b *editBrowser) save(key string, form url.Values) string {
	b.t.Helper()
	form.Set("k", encodeEditKey(key))
	if !form.Has("db") {
		form.Set("db", "0")
	}
	code, body := b.post("/key/edit", form)
	m := editConfirmIDRe.FindStringSubmatch(body)
	if code != http.StatusOK || m == nil {
		b.t.Fatalf("POST /key/edit %v: %d, no confirm id:\n%.300s", form, code, body)
	}
	return html.UnescapeString(m[1])
}

// confirm posts /key/confirm for id.
func (b *editBrowser) confirm(id string) (int, string) {
	b.t.Helper()
	return b.post("/key/confirm", url.Values{"id": {id}})
}

// editOK runs a whole edit that must apply.
func (b *editBrowser) editOK(key string, form url.Values) {
	b.t.Helper()
	if code, body := b.confirm(b.save(key, form)); code != http.StatusOK {
		b.t.Fatalf("confirm %v: %d\n%.300s", form, code, body)
	}
}

// encodeEditKey is the console's URL form of a key name.
func encodeEditKey(key string) string { return base64.RawURLEncoding.EncodeToString([]byte(key)) }

// hashForm is the /key/form query of one hash field in db0.
func hashForm(key, field string) url.Values {
	return url.Values{"k": {encodeEditKey(key)}, "kind": {"hash"}, "field": {field}, "db": {"0"}}
}

// TestWebEdit_ConcurrentWriterConflicts races a RESP writer incrementing a
// hash field against console edits of the same field. Every confirm either
// applies or reports the conflict, and no increment is ever lost: each reply
// the writer saw is the previous one plus one, or an applied set plus one.
// On odd rounds the test itself increments the field between Save and
// Confirm, so those rounds always conflict while the writer keeps racing.
func TestWebEdit_ConcurrentWriterConflicts(t *testing.T) {
	ctx := context.Background()
	wp := freePort(t)
	p := startProc(t, t.TempDir(), "--web-port", strconv.Itoa(wp))
	b := openConsole(t, "http://127.0.0.1:"+strconv.Itoa(wp))
	if err := p.rc.HSet(ctx, "h", "f", 0).Err(); err != nil {
		t.Fatal(err)
	}

	// mu orders the increments with their replies: each HINCRBY and the
	// append of its reply happen under it, by the writer or the test.
	var mu sync.Mutex
	var replies []int64
	var writerErr error
	var paused atomic.Bool // set on even rounds so those edits can apply
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if paused.Load() {
				time.Sleep(time.Millisecond)
				continue
			}
			mu.Lock()
			n, err := p.rc.HIncrBy(ctx, "h", "f", 1).Result()
			if err == nil {
				replies = append(replies, n)
			}
			mu.Unlock()
			if err != nil {
				writerErr = err
				return
			}
		}
	}()

	const rounds = 20
	var applied []int64
	conflicts := 0
	for k := int64(1); k <= rounds; k++ {
		paused.Store(k%2 == 0)
		time.Sleep(20 * time.Millisecond) // let the writer settle into the round's mode
		sum := b.formOldSum(hashForm("h", "f"))
		val := k * 1_000_000
		id := b.save("h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {strconv.FormatInt(val, 10)}, "oldsum": {sum}})
		racing := k%2 == 1
		if racing {
			// Move the field under the open edit, so this round must conflict.
			mu.Lock()
			n, err := p.rc.HIncrBy(ctx, "h", "f", 1).Result()
			if err == nil {
				replies = append(replies, n)
			}
			mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
		}
		code, body := b.confirm(id)
		switch {
		case code == http.StatusOK && racing:
			t.Fatalf("round %d: confirm applied although the field changed after Save", k)
		case code == http.StatusOK:
			applied = append(applied, val)
		case code == http.StatusConflict && strings.Contains(body, editConflictText):
			conflicts++
		default:
			t.Fatalf("round %d confirm: %d, neither applied nor the conflict text:\n%.300s", k, code, body)
		}
	}
	paused.Store(false)
	close(stop)
	<-done
	if writerErr != nil {
		t.Fatalf("writer: %v", writerErr)
	}
	if conflicts < rounds/2 {
		t.Fatalf("%d conflicts, want at least the %d racing rounds", conflicts, rounds/2)
	}
	if len(applied)+conflicts != rounds {
		t.Fatalf("applied %d + conflicts %d != %d rounds", len(applied), conflicts, rounds)
	}
	if len(applied) == 0 || conflicts == 0 {
		t.Fatalf("applied %d, conflicts %d: both outcomes should occur", len(applied), conflicts)
	}
	t.Logf("%d applied, %d conflicts, %d increments", len(applied), conflicts, len(replies))

	isApplied := func(v int64) bool {
		for _, a := range applied {
			if a == v {
				return true
			}
		}
		return false
	}
	for i, r := range replies {
		prev := int64(0)
		if i > 0 {
			prev = replies[i-1]
		}
		if r != prev+1 && !isApplied(r-1) {
			t.Fatalf("reply %d = %d after %d: an increment was lost (applied sets %v)", i, r, prev, applied)
		}
	}
	final, err := p.rc.HGet(ctx, "h", "f").Int64()
	if err != nil {
		t.Fatal(err)
	}
	ok := len(replies) > 0 && final == replies[len(replies)-1]
	if len(applied) > 0 && final == applied[len(applied)-1] {
		ok = true // the last applied set landed after the last increment
	}
	if len(replies) == 0 && len(applied) == 0 {
		ok = final == 0
	}
	if !ok {
		t.Fatalf("final value %d is neither the last reply nor the last applied set (replies %d, applied %v)", final, len(replies), applied)
	}
}

// TestWebEdit_SurvivesRestart edits a string, a hash field and a TTL through
// the console, restarts the server on the same directory with the append-only
// file and reads the edits back.
func TestWebEdit_SurvivesRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	wp := freePort(t)
	p := startProc(t, dir, "--appendonly", "yes", "--appendfsync", "always", "--web-port", strconv.Itoa(wp))
	b := openConsole(t, "http://127.0.0.1:"+strconv.Itoa(wp))
	if err := p.rc.Set(ctx, "s", "old", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := p.rc.HSet(ctx, "h", "f", "old").Err(); err != nil {
		t.Fatal(err)
	}

	sum := b.formOldSum(url.Values{"k": {encodeEditKey("s")}, "kind": {"string"}, "db": {"0"}})
	b.editOK("s", url.Values{"kind": {"string-set"}, "value": {"edited-string"}, "oldsum": {sum}})
	sum = b.formOldSum(hashForm("h", "f"))
	b.editOK("h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"edited-field"}, "oldsum": {sum}})
	b.editOK("s", url.Values{"kind": {"ttl-set"}, "seconds": {"3600"}, "oldttl": {"persistent"}})

	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Wait(); err != nil {
		t.Fatalf("server did not exit cleanly on SIGTERM: %v\n%s", err, p.log)
	}

	p2 := startProc(t, dir, "--appendonly", "yes", "--appendfsync", "always")
	if got := p2.rc.Get(ctx, "s").Val(); got != "edited-string" {
		t.Fatalf("GET s after restart = %q, want edited-string", got)
	}
	if got := p2.rc.HGet(ctx, "h", "f").Val(); got != "edited-field" {
		t.Fatalf("HGET h f after restart = %q, want edited-field", got)
	}
	if ttl := p2.rc.TTL(ctx, "s").Val(); ttl <= 0 || ttl > time.Hour {
		t.Fatalf("TTL s after restart = %v, want within (0, 1h]", ttl)
	}
}

// TestWebEdit_ReplicaRefuses edits through the console of a replica: the
// write is refused with READONLY, shown in the panel, and the master keeps
// its value.
func TestWebEdit_ReplicaRefuses(t *testing.T) {
	ctx := context.Background()
	master := startProc(t, t.TempDir())
	wp := freePort(t)
	replica := startProc(t, t.TempDir(), "--web-port", strconv.Itoa(wp))
	if err := master.rc.HSet(ctx, "h", "f", "old").Err(); err != nil {
		t.Fatal(err)
	}
	replicate(t, replica.rc, master.rc.Options().Addr)
	waitFor(t, 5*time.Second, "h f on replica", func() bool { return replica.rc.HGet(ctx, "h", "f").Val() == "old" })

	b := openConsole(t, "http://127.0.0.1:"+strconv.Itoa(wp))
	sum := b.formOldSum(hashForm("h", "f"))
	id := b.save("h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"new"}, "oldsum": {sum}})
	code, body := b.confirm(id)
	if code == http.StatusOK || !strings.Contains(body, "READONLY") {
		t.Fatalf("confirm on replica: %d, want an error naming READONLY:\n%.300s", code, body)
	}
	if got := master.rc.HGet(ctx, "h", "f").Val(); got != "old" {
		t.Fatalf("master HGET h f = %q, want old", got)
	}
	if got := replica.rc.HGet(ctx, "h", "f").Val(); got != "old" {
		t.Fatalf("replica HGET h f = %q, want old", got)
	}
}

// TestWebEdit_RemoteNeedsLogin reaches the console as a remote client (a
// trusted proxy forwarding a public address): editing without a session is
// refused, and after login with the CSRF token it works.
func TestWebEdit_RemoteNeedsLogin(t *testing.T) {
	ctx := context.Background()
	wp := freePort(t)
	p := startProc(t, t.TempDir(), "--requirepass", "pw", "--web-port", strconv.Itoa(wp),
		"--web-bind", "127.0.0.1", "--web-trusted-proxy", "127.0.0.1/32")
	base := "http://127.0.0.1:" + strconv.Itoa(wp)
	waitHTTP(t, base+"/login")
	if err := p.rc.HSet(ctx, "h", "f", "old").Err(); err != nil {
		t.Fatal(err)
	}

	b := newEditBrowser(t, base, http.Header{"X-Forwarded-For": {"203.0.113.9"}})
	form := url.Values{"k": {encodeEditKey("h")}, "kind": {"hash-set"}, "field": {"f"}, "value": {"hacked"}, "oldsum": {"x"}}
	if code, body := b.postRaw("/key/edit", form, false); code != http.StatusUnauthorized {
		t.Fatalf("POST /key/edit without a session: %d, want 401:\n%.300s", code, body)
	}

	b.login("pw")
	sum := b.formOldSum(hashForm("h", "f"))
	b.editOK("h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"new"}, "oldsum": {sum}})
	if got := p.rc.HGet(ctx, "h", "f").Val(); got != "new" {
		t.Fatalf("HGET h f = %q after the logged-in edit, want new", got)
	}
}
