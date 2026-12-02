// Pub/Sub page behaviour: pause/resume and clear for the live message log,
// and the cap on rows kept on screen (data-max). Loaded as an external file
// because the CSP forbids inline scripts.
(function () {
  "use strict";
  var log = document.getElementById("pubsub-log");
  if (!log) return;
  var max = parseInt(log.getAttribute("data-max"), 10) || 500;
  var pause = document.getElementById("pubsub-pause");
  var clear = document.getElementById("pubsub-clear");
  var state = document.getElementById("pubsub-state");
  var paused = false;

  // While paused, incoming rows are dropped rather than queued.
  log.addEventListener("htmx:sseBeforeMessage", function (e) {
    if (paused) e.preventDefault();
  });
  log.addEventListener("htmx:sseMessage", function () {
    while (log.children.length > max) log.removeChild(log.lastElementChild);
  });
  if (pause) {
    pause.addEventListener("click", function () {
      paused = !paused;
      pause.textContent = paused ? "Resume" : "Pause";
      pause.setAttribute("aria-pressed", paused ? "true" : "false");
      if (state) state.textContent = paused ? "Paused: new messages are not shown." : "";
    });
  }
  if (clear) {
    clear.addEventListener("click", function () {
      while (log.firstChild) log.removeChild(log.firstChild);
    });
  }
})();
