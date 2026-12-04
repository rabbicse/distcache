// Monitor page behaviour: Pause and Resume hold back incoming rows and show
// how many are held, Stop closes the stream, and the view keeps at most
// data-max rows. Loaded as an external file because the CSP forbids inline
// scripts. The stream element (#monitor-stream) is swapped in by Start, so
// everything is delegated from the document.
(function () {
  "use strict";
  var held = [];
  var dropped = 0; // held rows discarded past data-max while paused
  var paused = false;

  function el(id) { return document.getElementById(id); }

  // trim removes the oldest rows (the last ones, as new rows go first).
  function trim() {
    var stream = el("monitor-stream");
    var log = el("monitor-log");
    if (!stream || !log) return;
    var max = parseInt(stream.getAttribute("data-max"), 10) || 500;
    while (log.children.length > max) log.removeChild(log.lastElementChild);
  }

  function showState() {
    var state = el("monitor-state");
    if (state) {
      state.textContent = paused
        ? "paused, " + held.length + " held" + (dropped ? " (" + dropped + " dropped)" : "")
        : "";
    }
  }

  // While paused, line events are kept aside instead of being appended.
  document.body.addEventListener("htmx:sseBeforeMessage", function (e) {
    var d = e.detail;
    if (paused && d && d.type === "line" && e.target && e.target.id === "monitor-log") {
      e.preventDefault();
      held.push(d.data);
      var stream = el("monitor-stream");
      var max = (stream && parseInt(stream.getAttribute("data-max"), 10)) || 500;
      while (held.length > max) { held.shift(); dropped++; }
      showState();
    }
  });
  document.body.addEventListener("htmx:sseMessage", function (e) {
    if (e.target && e.target.id === "monitor-log") trim();
    // A stopped run keeps its rows on screen but no longer blocks Start.
    if (e.detail && e.detail.type === "stopped") {
      var stream = el("monitor-stream");
      if (stream) stream.classList.add("ended");
    }
  });

  // A new run starts with a clean pause state.
  document.body.addEventListener("htmx:afterSwap", function (e) {
    if (e.target && e.target.id === "monitor-run") {
      held = [];
      dropped = 0;
      paused = false;
    }
  });

  // end tears the stream down and says why in its place.
  function end(text) {
    var stream = el("monitor-stream");
    if (!stream) return;
    var note = document.createElement("p");
    note.className = "muted";
    note.textContent = text;
    // replaceWith alone skips htmx cleanup, which is what makes the SSE
    // extension close its EventSource; trigger it first.
    htmx.trigger(stream, "htmx:beforeCleanupElement");
    stream.replaceWith(note);
    held = [];
    dropped = 0;
    paused = false;
  }

  document.body.addEventListener("click", function (e) {
    var t = e.target;
    if (!(t instanceof Element)) return;
    var btn = t.closest("button");
    if (!btn) return;
    if (btn.id === "monitor-pause") {
      paused = !paused;
      btn.textContent = paused ? "Resume" : "Pause";
      btn.setAttribute("aria-pressed", paused ? "true" : "false");
      if (!paused) {
        var log = el("monitor-log");
        if (log) {
          held.forEach(function (html) { log.insertAdjacentHTML("afterbegin", html); });
          trim();
        }
        held = [];
      }
      showState();
    } else if (btn.id === "monitor-stop") {
      end("Monitor stopped.");
    }
  });

  // A stream that ends without a stopped event (the session ended, the
  // connection dropped) must not be retried: its token is single use.
  document.body.addEventListener("htmx:sseError", function (e) {
    if (e.target && e.target.id === "monitor-stream") end("Monitor connection ended.");
  });

  // htmx does not swap error statuses; Start answers 409 with a message that
  // must be shown.
  document.body.addEventListener("htmx:beforeSwap", function (e) {
    var cfg = e.detail.requestConfig;
    if (cfg && cfg.path && cfg.path.indexOf("/server/monitor/") === 0 && e.detail.xhr.status >= 400) {
      e.detail.shouldSwap = true;
      e.detail.isError = false;
    }
  });
})();
