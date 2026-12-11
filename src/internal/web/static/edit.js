// Key page editing: the Edit button swaps a row (or the string value) into its
// form and Cancel swaps it back or clears the confirm panel. Also used by the
// Server and Settings pages for their confirm panels. htmx posts the
// forms (the CSRF header comes from hx-headers on the body). Loaded as an
// external file because the CSP forbids inline scripts.
(function () {
  "use strict";

  // scopeOf returns the row or block an Edit/Cancel button belongs to.
  function scopeOf(el) {
    return el.closest("[data-edit-scope]");
  }

  // setEditing hides the scope's read-only cell and Edit button while its
  // form is showing; turning it off removes the form and restores the row.
  function setEditing(scope, on) {
    if (!on) scope.querySelectorAll(".edit-slot").forEach(function (s) { s.textContent = ""; });
    scope.querySelectorAll(".cell-view, [data-edit-open], [data-whole-open]").forEach(function (v) { v.hidden = on; });
    if (on) {
      var field = scope.querySelector(".edit-form textarea, .edit-form input:not([type=hidden])");
      if (field) field.focus();
    }
  }

  // The Edit button fetches the form into the row's slot (hx-get); once it
  // arrives the row switches to editing. A message in the slot (the element
  // changed, or cannot be edited here) leaves the row as it was.
  document.body.addEventListener("htmx:afterSwap", function (e) {
    var t = e.detail.target;
    if (!(t instanceof Element) || !t.classList.contains("edit-slot")) return;
    var scope = scopeOf(t);
    if (scope && t.querySelector(".edit-form")) setEditing(scope, true);
  });

  document.addEventListener("click", function (e) {
    var t = e.target instanceof Element ? e.target : null;
    if (!t) return;
    var cancel = t.closest("[data-edit-cancel]");
    if (!cancel) return;
    var panel = cancel.closest("#edit-panel, [data-edit-panel]");
    if (panel) {
      panel.textContent = "";
      // On the Settings page Cancel also puts the card's controls back to
      // the live values they showed.
      var card = panel.closest("[data-settings-card]");
      if (card) {
        card.querySelectorAll("form").forEach(function (f) { f.reset(); });
        card.querySelectorAll(".switch input").forEach(syncSwitch);
      }
      return;
    }
    var owner = scopeOf(cancel);
    if (owner) setEditing(owner, false);
  });

  // syncSwitch shows a Settings toggle's state as On or Off beside it.
  function syncSwitch(box) {
    var text = box.parentNode.querySelector(".switch-text");
    if (text) text.textContent = box.checked ? "On" : "Off";
  }
  document.addEventListener("change", function (e) {
    var box = e.target instanceof Element ? e.target.closest(".switch input") : null;
    if (box) syncSwitch(box);
  });

  // The new-key form shows only the first-element fields of the chosen type.
  // A hidden fieldset is also disabled, so its fields are not submitted.
  document.addEventListener("change", function (e) {
    var sel = e.target instanceof Element ? e.target.closest("[data-new-key-type]") : null;
    if (!sel || !sel.form) return;
    sel.form.querySelectorAll("[data-new-key-for]").forEach(function (fs) {
      var on = fs.getAttribute("data-new-key-for") === sel.value;
      fs.hidden = !on;
      fs.disabled = !on;
    });
  });

  // isEditPath reports whether path is an edit route: the key page routes
  // under /key/, the keyspace flush, the server page actions (POST
  // /server/action only; the GET filters on the server pages swap normally)
  // and the Settings page's changes.
  function isEditPath(path) {
    return path.indexOf("/key/") === 0 || path.indexOf("/keyspace/flush") === 0 ||
      path.indexOf("/server/action") === 0 || path.indexOf("/settings/action") === 0;
  }

  // htmx does not swap error statuses; the edit routes answer every 4xx and
  // 5xx with a message fragment that must be shown.
  document.body.addEventListener("htmx:beforeSwap", function (e) {
    var cfg = e.detail.requestConfig;
    if (cfg && cfg.path && isEditPath(cfg.path) && e.detail.xhr.status >= 400) {
      e.detail.shouldSwap = true;
      e.detail.isError = false;
    }
  });
})();

// Key operation menus (Expiry, Rename, Delete) open as popovers: a click
// outside an open one, or Escape, closes it.
(function () {
  "use strict";
  function closeOps(except) {
    document.querySelectorAll(".key-ops details[open]").forEach(function (d) {
      if (d !== except) d.open = false;
    });
  }
  document.addEventListener("click", function (e) {
    var inside = e.target instanceof Element ? e.target.closest(".key-ops details") : null;
    closeOps(inside);
  });
  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape") return;
    var open = document.querySelector(".key-ops details[open]");
    if (!open) return;
    open.open = false;
    var s = open.querySelector("summary");
    if (s) s.focus();
  });
})();
