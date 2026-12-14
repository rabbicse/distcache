// Docs pages: tabs ([data-tabs], such as Getting started's ways to run
// DistCache) and the outline beside the page, which marks the section being
// read. Without JavaScript every tab panel shows, one after another under
// its own heading, and the outline is a plain list of links. Loaded as an
// external file because the CSP forbids inline scripts.
(function () {
  "use strict";

  // setupTabs turns one [data-tabs] block into an ARIA tab set: the tab
  // list appears, each panel gets role="tabpanel", and only the selected
  // panel shows. Arrow keys, Home and End move between tabs (automatic
  // activation, roving tabindex).
  function setupTabs(root) {
    var list = root.querySelector("[role=tablist]");
    if (!list) {
      return;
    }
    var tabs = Array.prototype.slice.call(list.querySelectorAll("[role=tab]"));
    var panels = tabs.map(function (t) {
      return document.getElementById(t.getAttribute("aria-controls"));
    });
    if (!tabs.length || panels.indexOf(null) !== -1) {
      return;
    }
    panels.forEach(function (p, i) {
      p.setAttribute("role", "tabpanel");
      p.setAttribute("aria-labelledby", tabs[i].id);
    });

    function select(i, focus) {
      tabs.forEach(function (t, j) {
        var on = i === j;
        t.setAttribute("aria-selected", on ? "true" : "false");
        t.tabIndex = on ? 0 : -1;
        panels[j].hidden = !on;
      });
      if (focus) {
        tabs[i].focus();
      }
    }

    var start = 0;
    tabs.forEach(function (t, i) {
      if (t.getAttribute("aria-selected") === "true") {
        start = i;
      }
      t.addEventListener("click", function () {
        select(i, false);
      });
    });
    list.addEventListener("keydown", function (ev) {
      var i = tabs.indexOf(document.activeElement);
      if (i < 0) {
        return;
      }
      var next = -1;
      if (ev.key === "ArrowRight") {
        next = (i + 1) % tabs.length;
      } else if (ev.key === "ArrowLeft") {
        next = (i - 1 + tabs.length) % tabs.length;
      } else if (ev.key === "Home") {
        next = 0;
      } else if (ev.key === "End") {
        next = tabs.length - 1;
      }
      if (next >= 0) {
        ev.preventDefault();
        select(next, true);
      }
    });
    root.classList.add("is-tabbed");
    list.hidden = false;
    select(start, false);
  }

  document.querySelectorAll("[data-tabs]").forEach(setupTabs);

  // The outline marks the last section whose top has scrolled past the
  // band under the top bar, so the mark follows the reader.
  var links = Array.prototype.slice.call(document.querySelectorAll(".docs-toc a[href^='#']"));
  var targets = links.map(function (a) {
    return document.getElementById(decodeURIComponent(a.getAttribute("href").slice(1)));
  });
  if (!links.length || targets.indexOf(null) !== -1) {
    return;
  }

  function mark() {
    var line = 120;
    var current = 0;
    targets.forEach(function (t, i) {
      if (t.getBoundingClientRect().top <= line) {
        current = i;
      }
    });
    // At the very bottom the last short sections can never reach the line.
    if (window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 2) {
      current = targets.length - 1;
    }
    links.forEach(function (a, i) {
      if (i === current) {
        a.setAttribute("aria-current", "location");
      } else {
        a.removeAttribute("aria-current");
      }
    });
  }

  // One measurement per frame at most, however fast the page scrolls.
  var queued = false;
  window.addEventListener("scroll", function () {
    if (!queued) {
      queued = true;
      window.requestAnimationFrame(function () {
        queued = false;
        mark();
      });
    }
  }, { passive: true });
  mark();
})();
