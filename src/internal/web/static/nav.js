// Top-bar menus (Data, Tools, Server, Docs): <details> disclosures, so they
// open and close with the keyboard and work without JavaScript. This adds
// what <details> lacks for a menu: one menu open at a time, Escape closes it
// and returns focus to its button, and a click or focus outside closes it.
// Loaded as an external file because the CSP forbids inline scripts.
(function () {
  "use strict";
  var menus = Array.prototype.slice.call(document.querySelectorAll("details.nav-menu"));
  if (!menus.length) {
    return;
  }

  function close(menu, focus) {
    if (!menu.open) {
      return;
    }
    menu.open = false;
    var summary = menu.querySelector("summary");
    if (focus && summary) {
      summary.focus();
    }
  }

  menus.forEach(function (menu) {
    menu.addEventListener("toggle", function () {
      if (menu.open) {
        menus.forEach(function (other) {
          if (other !== menu) {
            close(other, false);
          }
        });
      }
    });
  });
  document.addEventListener("keydown", function (ev) {
    if (ev.key !== "Escape") {
      return;
    }
    menus.forEach(function (menu) {
      if (menu.open) {
        ev.preventDefault();
        close(menu, menu.contains(document.activeElement));
      }
    });
  });
  document.addEventListener("click", function (ev) {
    menus.forEach(function (menu) {
      if (!menu.contains(ev.target)) {
        close(menu, false);
      }
    });
  });
  document.addEventListener("focusin", function (ev) {
    menus.forEach(function (menu) {
      if (!menu.contains(ev.target)) {
        close(menu, false);
      }
    });
  });
})();
