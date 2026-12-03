// Command democapture records the web console demo: it starts headless
// Chrome, drives the console through a fixed storyboard over the DevTools
// protocol, and saves numbered PNG frames at a steady frame rate. The
// scripts/demo-gif.sh script turns the frames into the README's GIF.
//
//	democapture -chrome <path> -url http://127.0.0.1:7390 -out <dir>
//
// It needs a running server with the console's sample data loaded.
package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// options are the command-line settings.
type options struct {
	chrome        string
	base          string
	out           string
	fps           int
	width, height int
}

func main() {
	var o options
	flag.StringVar(&o.chrome, "chrome", "", "path to Chrome or Chromium")
	flag.StringVar(&o.base, "url", "http://127.0.0.1:7380", "console base URL")
	flag.StringVar(&o.out, "out", "frames", "directory for the numbered PNG frames")
	flag.IntVar(&o.fps, "fps", 8, "frames per second")
	flag.IntVar(&o.width, "width", 1280, "viewport width")
	flag.IntVar(&o.height, "height", 800, "viewport height")
	flag.Parse()
	if o.chrome == "" {
		fmt.Fprintln(os.Stderr, "democapture: -chrome is required")
		os.Exit(2)
	}
	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, "democapture:", err)
		os.Exit(1)
	}
}

// run starts Chrome, plays the storyboard while recording, and always stops
// Chrome and removes its profile before returning.
func run(o options) error {
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return err
	}
	old, _ := filepath.Glob(filepath.Join(o.out, "frame_*.png"))
	for _, f := range old {
		os.Remove(f)
	}
	ch, err := startChrome(o.chrome, o.width, o.height)
	if err != nil {
		return err
	}
	defer ch.stop()
	wsURL, err := ch.pageURL()
	if err != nil {
		return err
	}
	pg, err := openPage(wsURL)
	if err != nil {
		return err
	}
	defer pg.ws.close()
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
	// Load the first page before recording so the clip does not open on a blank frame.
	if err := pg.navigate(o.base + "/"); err != nil {
		return err
	}

	rec := startRecording(pg, o)
	playErr := storyboard(pg, o.base)
	frames, recErr := rec.stop()
	if playErr != nil {
		return playErr
	}
	if recErr != nil {
		return recErr
	}
	fmt.Printf("wrote %d frames (%.1f s) to %s\n", frames, float64(frames)/float64(o.fps), o.out)
	return nil
}

// recorder captures screenshots in a loop and writes one file per frame slot.
type recorder struct {
	stopCh chan struct{}
	wg     sync.WaitGroup
	frames int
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
		for {
			select {
			case <-r.stopCh:
				return
			default:
			}
			shot, err := pg.screenshot()
			switch {
			case err == nil:
				failures = 0
				png = shot
			case errors.Is(err, errCaptureTimeout):
				// Chrome does not answer a capture while an idle page produces no
				// new frame, so the page has not changed: keep the last image.
				failures = 0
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

// stop ends the capture loop and returns the frame count and any error.
func (r *recorder) stop() (int, error) {
	close(r.stopCh)
	r.wg.Wait()
	return r.frames, r.err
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
	pause(3500 * time.Millisecond)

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
	if err := runCommand(pg, "ZRANGE sample:zset 0 -1 WITHSCORES", 1500*time.Millisecond); err != nil {
		return err
	}
	if err := runCommand(pg, "GEODIST sample:geo Dhaka Chittagong km", time.Second); err != nil {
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
	pause(2 * time.Second)
	filtered := base + "/keys?pattern=" + url.QueryEscape("sample:*")
	if err := pg.navigate(filtered); err != nil {
		return err
	}
	if err := pg.clickNavigating(keyLink("sample:geo")); err != nil {
		return err
	}
	pause(2 * time.Second)

	// 4. Keyspace.
	if err := pg.clickNavigating(`nav a[href="/keyspace"]`); err != nil {
		return err
	}
	pause(2 * time.Second)
	return nil
}
