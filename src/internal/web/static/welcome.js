// Dashboard welcome panel: shown until the user dismisses it, and the
// dismissal is remembered in localStorage. The panel is rendered hidden so a
// returning user never sees it flash. Loaded as an external file because the
// CSP forbids inline scripts.
(function () {
  "use strict";
  var key = "distcache.welcome.dismissed";
  var panel = document.getElementById("welcome");
  var button = document.getElementById("welcome-dismiss");
  if (!panel || !button) {
    return;
  }
  var dismissed = false;
  try {
    dismissed = window.localStorage.getItem(key) === "1";
  } catch (e) {
    dismissed = false; // storage blocked: show the panel, forget the choice
  }
  if (dismissed) {
    return;
  }
  panel.hidden = false;
  button.addEventListener("click", function () {
    try {
      window.localStorage.setItem(key, "1");
    } catch (e) {
      // Storage blocked: hide for this page view only.
    }
    panel.hidden = true;
    var heading = document.querySelector("main h1");
    if (heading) {
      heading.setAttribute("tabindex", "-1");
      heading.focus();
    }
  });
})();
