// This file launches Chrome and speaks the DevTools protocol to one of its
// pages: numbered request/response calls over the websocket, plus a few
// helpers (evaluate, wait for a selector, click, type) built on them.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// errTimeout is wrapped by call errors when Chrome does not answer in time.
var errTimeout = errors.New("timed out")

// errCaptureTimeout is returned by screenshot when Chrome does not answer.
var errCaptureTimeout = errors.New("screenshot timed out")

// devtoolsLine matches the line Chrome prints once the debugging port is open.
var devtoolsLine = regexp.MustCompile(`DevTools listening on (ws://[^\s]+)`)

// chrome is a running headless Chrome with its own profile directory.
type chrome struct {
	cmd     *exec.Cmd
	profile string
	wsURL   string // the browser endpoint, ws://127.0.0.1:port/devtools/browser/id
}

// startChrome launches Chrome with a temporary profile and waits for the
// DevTools URL on its stderr. On failure it cleans up after itself.
func startChrome(ctx context.Context, path string, width, height int) (*chrome, error) {
	profile, err := os.MkdirTemp("", "democapture-chrome-")
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, "--headless=new", "--remote-debugging-port=0",
		"--user-data-dir="+profile, "--hide-scrollbars", "--disable-gpu",
		"--no-first-run", "--no-default-browser-check",
		fmt.Sprintf("--window-size=%d,%d", width, height), "about:blank")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = os.RemoveAll(profile)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(profile)
		return nil, err
	}
	c := &chrome{cmd: cmd, profile: profile}
	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		sent := false
		for sc.Scan() { // keep draining so Chrome never blocks on a full pipe
			if m := devtoolsLine.FindStringSubmatch(sc.Text()); m != nil && !sent {
				found <- m[1]
				sent = true
			}
		}
	}()
	select {
	case c.wsURL = <-found:
		return c, nil
	case <-ctx.Done():
		c.stop()
		return nil, ctx.Err()
	case <-time.After(20 * time.Second):
		c.stop()
		return nil, errors.New("Chrome did not print a DevTools URL within 20 seconds")
	}
}

// stop kills Chrome and removes its profile directory.
func (c *chrome) stop() {
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		_ = c.cmd.Wait()
	}
	_ = os.RemoveAll(c.profile)
}

// pageURL asks Chrome's HTTP endpoint for the first page target's websocket URL.
func (c *chrome) pageURL(ctx context.Context) (string, error) {
	host, _, ok := strings.Cut(strings.TrimPrefix(c.wsURL, "ws://"), "/")
	if !ok || host == "" {
		return "", fmt.Errorf("unexpected DevTools URL %q", c.wsURL)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	var lastErr error
	for i := 0; i < 50; i++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		resp, err := client.Get("http://" + host + "/json/list")
		if err == nil {
			var targets []struct {
				Type string `json:"type"`
				WS   string `json:"webSocketDebuggerUrl"`
			}
			err = json.NewDecoder(resp.Body).Decode(&targets)
			_ = resp.Body.Close()
			if err == nil {
				for _, t := range targets {
					if t.Type == "page" && t.WS != "" {
						return t.WS, nil
					}
				}
				err = errors.New("no page target")
			}
		}
		lastErr = err
		time.Sleep(100 * time.Millisecond)
	}
	return "", lastErr
}

// cdpMessage is the envelope of every DevTools message.
type cdpMessage struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// page is a DevTools session on one page target.
type page struct {
	ws      *wsConn
	mu      sync.Mutex
	nextID  int
	pending map[int]chan cdpMessage
	done    chan struct{} // closed when the read loop ends
}

// openPage connects to the page target and starts its read loop.
func openPage(wsURL string) (*page, error) {
	ws, err := dialWS(wsURL)
	if err != nil {
		return nil, err
	}
	p := &page{ws: ws, pending: map[int]chan cdpMessage{}, done: make(chan struct{})}
	go p.readLoop()
	return p, nil
}

// readLoop routes responses to their callers; events are ignored.
func (p *page) readLoop() {
	defer close(p.done)
	for {
		raw, err := p.ws.read()
		if err != nil {
			return
		}
		var m cdpMessage
		if json.Unmarshal(raw, &m) != nil || m.ID == 0 {
			continue
		}
		p.mu.Lock()
		ch := p.pending[m.ID]
		delete(p.pending, m.ID)
		p.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
}

// call sends one command and waits up to 30 seconds for its result.
func (p *page) call(method string, params any) (json.RawMessage, error) {
	return p.callTimeout(method, params, 30*time.Second)
}

// callTimeout sends one command and waits up to timeout for its result.
func (p *page) callTimeout(method string, params any, timeout time.Duration) (json.RawMessage, error) {
	p.mu.Lock()
	p.nextID++
	id := p.nextID
	ch := make(chan cdpMessage, 1)
	p.pending[id] = ch
	p.mu.Unlock()
	body, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	if err := p.ws.write(opText, body); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		return m.Result, nil
	case <-p.done:
		return nil, io.ErrUnexpectedEOF
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return nil, fmt.Errorf("%s: %w", method, errTimeout)
	}
}

// eval runs a JavaScript expression in the page and returns its value as JSON.
func (p *page) eval(expr string) (json.RawMessage, error) {
	raw, err := p.call("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
	if err != nil {
		return nil, err
	}
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if r.Exception != nil {
		return nil, fmt.Errorf("script error in %q: %s", expr, r.Exception.Text)
	}
	return r.Result.Value, nil
}

// evalBool runs expr and reports whether it evaluated to true.
func (p *page) evalBool(expr string) (bool, error) {
	v, err := p.eval(expr)
	if err != nil {
		return false, err
	}
	return string(v) == "true", nil
}

// jsString quotes s as a JavaScript string literal.
func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// waitFor polls until expr is true, or fails after timeout naming what.
func (p *page) waitFor(what, expr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ok, err := p.evalBool(expr)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for %s", what)
}

// waitSelector waits for a CSS selector to match an element.
func (p *page) waitSelector(sel string) error {
	return p.waitFor("selector "+sel, "!!document.querySelector("+jsString(sel)+")", 10*time.Second)
}

// click clicks the element matching sel, failing with the selector if absent.
func (p *page) click(sel string) error {
	if err := p.waitSelector(sel); err != nil {
		return err
	}
	_, err := p.eval("document.querySelector(" + jsString(sel) + ").click()")
	return err
}

// typeInto focuses the element matching sel and types text into it one
// character at a time, delay apart, as real input events.
func (p *page) typeInto(sel, text string, delay time.Duration) error {
	if err := p.waitSelector(sel); err != nil {
		return err
	}
	if _, err := p.eval("document.querySelector(" + jsString(sel) + ").focus()"); err != nil {
		return err
	}
	for _, r := range text {
		if _, err := p.call("Input.insertText", map[string]any{"text": string(r)}); err != nil {
			return err
		}
		time.Sleep(delay)
	}
	return nil
}

// navigate loads url and waits until the document is complete.
func (p *page) navigate(url string) error {
	if _, err := p.eval("window.__nav = 1"); err != nil {
		return err
	}
	if _, err := p.call("Page.navigate", map[string]any{"url": url}); err != nil {
		return err
	}
	return p.waitNavigated()
}

// waitNavigated waits for a navigation that began after the page set
// window.__nav: the marker disappears with the old document.
func (p *page) waitNavigated() error {
	return p.waitFor("page load", "window.__nav !== 1 && document.readyState === 'complete'", 15*time.Second)
}

// clickNavigating clicks sel and waits for the page it loads.
func (p *page) clickNavigating(sel string) error {
	if err := p.waitSelector(sel); err != nil {
		return err
	}
	if _, err := p.eval("window.__nav = 1"); err != nil {
		return err
	}
	if err := p.click(sel); err != nil {
		return err
	}
	return p.waitNavigated()
}

// screenshot returns the page as PNG bytes, giving Chrome 250 ms to answer
// so the recorder keeps its frame rate.
func (p *page) screenshot() ([]byte, error) { return p.capture(250 * time.Millisecond) }

// capture returns the page as PNG bytes, or errCaptureTimeout when Chrome
// does not answer within timeout.
func (p *page) capture(timeout time.Duration) ([]byte, error) {
	raw, err := p.callTimeout("Page.captureScreenshot", map[string]any{"format": "png"}, timeout)
	if errors.Is(err, errTimeout) {
		return nil, errCaptureTimeout
	}
	if err != nil {
		return nil, err
	}
	var r struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(r.Data)
}
