// Command democapture records the web console demo: it starts headless
// Chrome, drives the console through a fixed storyboard over the DevTools
// protocol, and saves numbered PNG frames at a steady frame rate. The
// scripts/demo-gif.sh script turns the frames into the README's GIF.
//
//	democapture -chrome <path> -url http://127.0.0.1:7390 -out <dir>
//
// With -shot it instead loads -url, waits until the JavaScript expression
// -wait is true and saves one screenshot. scripts/screenshots.sh uses it for
// live pages, which Chrome's own --screenshot would capture as soon as the
// document loads, before any streamed data arrives:
//
//	democapture -chrome <path> -url <page> -wait <expr> -shot <file.png>
//
// -click names a CSS selector to click after the page loads and before the
// wait, so a page can be captured after an action, such as the Explore page
// after a demo run. Repeatable -step flags continue after the click
// (click:SELECTOR, fill:SELECTOR=>text, wait:JS), so a page can be captured
// after several actions, such as editing a hash row and pressing Save.
//
// It needs a running server with the console's sample data loaded.
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// options are the command-line settings.
type options struct {
	chrome        string
	base          string
	out           string
	fps           int
	width, height int
	// shot, when set, is the PNG file for single-screenshot mode, taken once
	// the JavaScript expression wait is true.
	shot string
	wait string
	// click, when set, is a CSS selector clicked after the page loads and
	// before the wait expression is checked.
	click string
	// steps run in order after click, each "click:SELECTOR",
	// "fill:SELECTOR=>text" (replaces the field's value) or "wait:JS".
	steps stepList
}

// stepList is a repeatable string flag.
type stepList []string

// String implements flag.Value.
func (s *stepList) String() string { return strings.Join(*s, "; ") }

// Set implements flag.Value by appending one step.
func (s *stepList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// runStep performs one -step of single-screenshot mode.
func runStep(pg *page, step string) error {
	kind, arg, ok := strings.Cut(step, ":")
	if !ok {
		return fmt.Errorf("bad -step %q: want click:, fill: or wait:", step)
	}
	switch kind {
	case "click":
		return pg.click(arg)
	case "fill":
		sel, text, ok := strings.Cut(arg, "=>")
		if !ok {
			return fmt.Errorf("bad -step %q: fill wants SELECTOR=>text", step)
		}
		if err := pg.waitSelector(sel); err != nil {
			return err
		}
		_, err := pg.eval("(function(e){e.value=" + jsString(text) + ";e.dispatchEvent(new Event('input',{bubbles:true}))})(document.querySelector(" + jsString(sel) + "))")
		return err
	case "wait":
		return pg.waitFor(arg, arg, shotTimeout)
	}
	return fmt.Errorf("bad -step %q: unknown kind %q", step, kind)
}

// shotTimeout bounds how long single-screenshot mode waits for -wait.
const shotTimeout = 30 * time.Second

func main() {
	var o options
	flag.StringVar(&o.chrome, "chrome", "", "path to Chrome or Chromium")
	flag.StringVar(&o.base, "url", "http://127.0.0.1:7380", "console base URL")
	flag.StringVar(&o.out, "out", "frames", "directory for the numbered PNG frames")
	flag.IntVar(&o.fps, "fps", 8, "frames per second")
	flag.IntVar(&o.width, "width", 1280, "viewport width")
	flag.IntVar(&o.height, "height", 800, "viewport height")
	flag.StringVar(&o.shot, "shot", "", "take one screenshot of -url into this PNG file instead of recording")
	flag.StringVar(&o.wait, "wait", "true", "with -shot: JavaScript expression that must be true before the screenshot")
	flag.StringVar(&o.click, "click", "", "with -shot: CSS selector to click after the page loads, before waiting")
	flag.Var(&o.steps, "step", "with -shot: repeatable step after -click: click:SELECTOR, fill:SELECTOR=>text or wait:JS")
	flag.Parse()
	if o.chrome == "" {
		fmt.Fprintln(os.Stderr, "democapture: -chrome is required")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, o)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "democapture:", err)
		os.Exit(1)
	}
}

// run starts Chrome, plays the storyboard while recording, and always stops
// Chrome and removes its profile before returning, also when ctx is cancelled
// (SIGINT or SIGTERM), which closes the DevTools connection and so ends the
// storyboard.
func run(ctx context.Context, o options) error {
	if o.shot == "" {
		if err := os.MkdirAll(o.out, 0o755); err != nil {
			return err
		}
		old, _ := filepath.Glob(filepath.Join(o.out, "frame_*.png"))
		for _, f := range old {
			_ = os.Remove(f)
		}
	}
	ch, err := startChrome(ctx, o.chrome, o.width, o.height)
	if err != nil {
		return err
	}
	defer ch.stop()
	wsURL, err := ch.pageURL(ctx)
	if err != nil {
		return err
	}
	pg, err := openPage(wsURL)
	if err != nil {
		return err
	}
	defer func() { _ = pg.ws.close() }()
	go func() {
		select {
		case <-ctx.Done():
			_ = pg.ws.close()
		case <-pg.done:
		}
	}()
	if _, err := pg.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": o.width, "height": o.height, "deviceScaleFactor": 1, "mobile": false,
	}); err != nil {
		return err
	}
	if _, err := pg.call("Page.enable", map[string]any{}); err != nil {
		return err
	}
	if _, err := pg.call("Page.bringToFront", map[string]any{}); err != nil {
		return err
	}
	if o.shot != "" {
		return shoot(pg, o)
	}
	// Load the first page before recording so the clip does not open on a blank frame.
	if err := pg.navigate(o.base + "/"); err != nil {
		return err
	}

	rec := startRecording(pg, o)
	playErr := storyboard(pg, o.base)
	frames, stale, recErr := rec.stop()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if playErr != nil {
		return playErr
	}
	if recErr != nil {
		return recErr
	}
	if frames == 0 {
		return errors.New("no frames were captured")
	}
	fmt.Printf("wrote %d frames (%.1f s) to %s; %d of them repeat the previous image because a capture did not answer\n",
		frames, float64(frames)/float64(o.fps), o.out, stale)
	return nil
}

// shoot loads o.base, waits until o.wait is true and writes one screenshot
// to o.shot. Unlike a recording it is not paced, so the capture may take as
// long as shotTimeout (a large window on a busy machine is slow to encode).
func shoot(pg *page, o options) error {
	if err := pg.navigate(o.base); err != nil {
		return err
	}
	if o.click != "" {
		if err := pg.click(o.click); err != nil {
			return err
		}
	}
	for _, st := range o.steps {
		if err := runStep(pg, st); err != nil {
			return err
		}
	}
	if err := pg.waitFor(o.wait, o.wait, shotTimeout); err != nil {
		return err
	}
	png, err := pg.capture(shotTimeout)
	if err != nil {
		return err
	}
	return os.WriteFile(o.shot, png, 0o644)
}

// maxStall is how long captures may go unanswered before the run fails.
const maxStall = 4 * time.Second

// recorder captures screenshots in a loop and writes one file per frame slot.
type recorder struct {
	stopCh chan struct{}
	wg     sync.WaitGroup
	frames int
	stale  int // frame slots filled with an image that was already used
	err    error
}

// startRecording begins capturing pg. When a capture is slower than a frame
// interval the previous image fills the missed slots, so playback keeps real
// time.
func startRecording(pg *page, o options) *recorder {
	r := &recorder{stopCh: make(chan struct{})}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		start := time.Now()
		interval := time.Second / time.Duration(o.fps)
		var png []byte
		failures := 0
		var timeoutSince time.Time // start of the current run of capture timeouts
		for {
			select {
			case <-r.stopCh:
				return
			default:
			}
			fresh := false
			shot, err := pg.screenshot()
			switch {
			case err == nil:
				failures = 0
				timeoutSince = time.Time{}
				png = shot
				fresh = true
			case errors.Is(err, errCaptureTimeout):
				// Chrome does not answer a capture while an idle page produces no
				// new frame, so the page has not changed: keep the last image. A
				// long unbroken run means Chrome is stuck, which is a failure.
				failures = 0
				if timeoutSince.IsZero() {
					timeoutSince = time.Now()
				} else if time.Since(timeoutSince) > maxStall {
					r.err = fmt.Errorf("Chrome did not answer a screenshot for %v", maxStall)
					return
				}
			default:
				// Other failures happen while the page swaps documents; the
				// previous image holds the slot. Give up after a run of them.
				failures++
				if failures > 20 || r.frames == 0 && failures > 5 {
					r.err = err
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
			if png == nil {
				continue
			}
			// Frame slots up to the current time all show the latest image.
			upTo := int(time.Since(start) / interval)
			if upTo <= r.frames {
				upTo = r.frames + 1
			}
			for r.frames < upTo {
				r.frames++
				if !fresh {
					r.stale++
				}
				fresh = false
				name := filepath.Join(o.out, fmt.Sprintf("frame_%04d.png", r.frames))
				if err := os.WriteFile(name, png, 0o644); err != nil {
					r.err = err
					return
				}
			}
			next := start.Add(time.Duration(r.frames) * interval)
			if d := time.Until(next); d > 0 {
				time.Sleep(d)
			}
		}
	}()
	return r
}

// stop ends the capture loop and returns the frame count, how many frames
// repeat an earlier image, and any error.
func (r *recorder) stop() (frames, stale int, err error) {
	close(r.stopCh)
	r.wg.Wait()
	return r.frames, r.stale, r.err
}

// keyLink returns the selector of the link to a key in the key table; key
// names in addresses are base64url without padding.
func keyLink(name string) string {
	return fmt.Sprintf(`a[href="/key?k=%s"]`, base64.RawURLEncoding.EncodeToString([]byte(name)))
}

// pause waits for d.
func pause(d time.Duration) { time.Sleep(d) }

// runCommand types cmd into the console one character every 60 ms, submits it,
// waits for the reply to appear and then holds for hold.
func runCommand(pg *page, cmd string, hold time.Duration) error {
	if err := pg.typeInto("#console-input", cmd, 60*time.Millisecond); err != nil {
		return err
	}
	pause(100 * time.Millisecond)
	before, err := pg.eval("document.getElementById('output').children.length")
	if err != nil {
		return err
	}
	if err := pg.click(`#console-form button[type="submit"]`); err != nil {
		return err
	}
	if err := pg.waitFor("the reply to "+cmd,
		"document.getElementById('output').children.length > "+string(before), 10*time.Second); err != nil {
		return err
	}
	pause(hold)
	return nil
}

// storyboard plays the demo: dashboard, console, key browser, keyspace.
func storyboard(pg *page, base string) error {
	// 1. Dashboard.
	if err := pg.waitSelector(".tiles .tile"); err != nil {
		return err
	}
	pause(2500 * time.Millisecond)

	// 2. Console: sample data, then two commands.
	if err := pg.clickNavigating(`nav a[href="/console"]`); err != nil {
		return err
	}
	if err := pg.click("button.seed"); err != nil {
		return err
	}
	if err := pg.waitFor("the seed reply", "document.getElementById('output').children.length > 0", 10*time.Second); err != nil {
		return err
	}
	pause(700 * time.Millisecond)
	if err := runCommand(pg, "ZRANGE sample:zset 0 -1 WITHSCORES", 1200*time.Millisecond); err != nil {
		return err
	}
	if err := runCommand(pg, "GEODIST sample:geo Dhaka Chittagong km", 800*time.Millisecond); err != nil {
		return err
	}

	// 3. Keys: filter, then open the zset and the geo key.
	if err := pg.clickNavigating(`nav a[href="/keys"]`); err != nil {
		return err
	}
	if err := pg.typeInto(`input[name="pattern"]`, "sample:*", 60*time.Millisecond); err != nil {
		return err
	}
	if _, err := pg.eval("window.__nav = 1"); err != nil {
		return err
	}
	if err := pg.click(`.key-filter button[type="submit"]`); err != nil {
		return err
	}
	if err := pg.waitNavigated(); err != nil {
		return err
	}
	pause(200 * time.Millisecond)
	if err := pg.clickNavigating(keyLink("sample:zset")); err != nil {
		return err
	}
	pause(1500 * time.Millisecond)
	filtered := base + "/keys?pattern=" + url.QueryEscape("sample:*")
	if err := pg.navigate(filtered); err != nil {
		return err
	}
	if err := pg.clickNavigating(keyLink("sample:geo")); err != nil {
		return err
	}
	pause(1500 * time.Millisecond)

	// 4. Explore: pick ZINCRBY, run it and hold on the before and after bars.
	if err := pg.clickNavigating(`nav a[href="/explore"]`); err != nil {
		return err
	}
	if err := pg.typeInto("#explore-q", "ZINCRBY", 60*time.Millisecond); err != nil {
		return err
	}
	if err := pg.waitFor("the ZINCRBY entry", `!!document.querySelector('#explore-list a[href*="name=ZINCRBY"]')`, 10*time.Second); err != nil {
		return err
	}
	if err := pg.click(`#explore-list a[href*="name=ZINCRBY"]`); err != nil {
		return err
	}
	if err := pg.waitSelector(`#explore-panel form.explore-run button[type="submit"]`); err != nil {
		return err
	}
	pause(700 * time.Millisecond)
	if err := pg.click(`#explore-panel form.explore-run button[type="submit"]`); err != nil {
		return err
	}
	if err := pg.waitFor("the before and after views", `document.querySelectorAll('#explore-result .explore-side').length >= 2`, 10*time.Second); err != nil {
		return err
	}
	pause(2500 * time.Millisecond)

	// 5. Keyspace.
	if err := pg.clickNavigating(`nav a[href="/keyspace"]`); err != nil {
		return err
	}
	pause(1500 * time.Millisecond)
	return nil
}
