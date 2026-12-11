// Connect page and docs pages: the language picker and the Copy buttons.
// The picker (Connect only) shows one panel and remembers the choice in
// localStorage; links still work without JavaScript (?lang=). Copy uses the async clipboard API and falls
// back to selecting the code so the user can copy it by hand. Loaded as an
// external file because the CSP forbids inline scripts.
(function () {
  "use strict";
  var root = document.getElementById("connect");
  var key = "distcache.connect.lang";

  function store(id) {
    try {
      window.localStorage.setItem(key, id);
    } catch (e) {
      // Storage blocked: the choice lasts for this page view only.
    }
  }

  function show(id) {
    var panels = root.querySelectorAll(".connect-panel");
    var found = false;
    panels.forEach(function (p) {
      if (p.getAttribute("data-lang") === id) {
        found = true;
      }
    });
    if (!found) {
      return false;
    }
    panels.forEach(function (p) {
      p.hidden = p.getAttribute("data-lang") !== id;
    });
    root.querySelectorAll(".connect-picker a[data-lang]").forEach(function (a) {
      if (a.getAttribute("data-lang") === id) {
        a.setAttribute("aria-current", "true");
      } else {
        a.removeAttribute("aria-current");
      }
    });
    return true;
  }

  if (root) {
    // A ?lang= in the URL wins; otherwise restore the last choice.
    var params = new URLSearchParams(window.location.search);
    if (!params.has("lang")) {
      var saved = null;
      try {
        saved = window.localStorage.getItem(key);
      } catch (e) {
        saved = null;
      }
      if (saved) {
        show(saved);
      }
    } else {
      store(params.get("lang"));
    }

    root.querySelectorAll(".connect-picker a[data-lang]").forEach(function (a) {
      a.addEventListener("click", function (ev) {
        if (ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey || ev.button !== 0) {
          return; // let the browser open a new tab or window
        }
        var id = a.getAttribute("data-lang");
        if (!show(id)) {
          return;
        }
        ev.preventDefault();
        store(id);
        window.history.replaceState(null, "", "/connect?lang=" + encodeURIComponent(id));
      });
    });
  }

  function selectCode(pre) {
    var range = document.createRange();
    range.selectNodeContents(pre);
    var sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
  }

  var status = document.getElementById("connect-status");

  function feedback(button, text) {
    button.textContent = text;
    if (status) {
      status.textContent = text;
    }
    window.clearTimeout(button._connectTimer);
    button._connectTimer = window.setTimeout(function () {
      button.textContent = "Copy";
    }, 1600);
  }

  document.addEventListener("click", function (ev) {
    var button = ev.target.closest("button.snippet-copy");
    if (!button) {
      return;
    }
    var pre = document.getElementById(button.getAttribute("data-copy"));
    if (!pre) {
      return;
    }
    var text = pre.textContent;
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(function () {
        feedback(button, "Copied");
      }, function () {
        selectCode(pre);
        feedback(button, "Press Ctrl+C");
      });
    } else {
      // No clipboard API (plain HTTP beyond localhost): select the code.
      selectCode(pre);
      feedback(button, "Selected: press Ctrl+C");
    }
  });
})();
