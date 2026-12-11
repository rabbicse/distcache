// Top-bar Docs menu: a <details> disclosure, so it opens and closes with
// the keyboard and works without JavaScript. This adds what <details>
// lacks for a menu: Escape closes it and returns focus to its button, and a
// click or focus outside closes it. Loaded as an external file because the
// CSP forbids inline scripts.
(function () {
  "use strict";
  var menu = document.getElementById("nav-docs");
  if (!menu) {
    return;
  }
  var summary = menu.querySelector("summary");

  function close(focus) {
    if (!menu.open) {
      return;
    }
    menu.open = false;
    if (focus && summary) {
      summary.focus();
    }
  }

  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape" && menu.open) {
      ev.preventDefault();
      close(menu.contains(document.activeElement));
    }
  });
  document.addEventListener("click", function (ev) {
    if (!menu.contains(ev.target)) {
      close(false);
    }
  });
  document.addEventListener("focusin", function (ev) {
    if (!menu.contains(ev.target)) {
      close(false);
    }
  });
})();
