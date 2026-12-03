// Explore page behaviour: htmx does not swap 4xx responses, but the explorer
// answers refusals with a 400 message box, so let those swap into the result
// area. Loaded as an external file because the CSP forbids inline scripts.
document.body.addEventListener("htmx:beforeSwap", function (evt) {
  "use strict";
  var target = evt.detail.target;
  if (evt.detail.xhr.status === 400 && target && target.id === "explore-result") {
    evt.detail.shouldSwap = true;
    evt.detail.isError = false;
  }
});
