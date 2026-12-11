// Dashboard chart readout: a crosshair and a value box over the live
// time-series charts, by pointer or by keyboard (arrow keys on a focused
// plot). The server renders every chart; this script only reads the
// formatted values it put in data-l0/data-l1 and writes text with
// textContent. The charts are replaced once a second by the SSE swap, so the
// hovered chart and position are remembered and drawn again after each swap.
(function () {
  "use strict";
  var hold = null; // {chart: id, back: points from the newest} while reading

  function plotOf(id) {
    return document.querySelector('.ts[data-chart="' + id + '"] .ts-plot');
  }

  function clearAll() {
    document.querySelectorAll(".ts-cross, .ts-read").forEach(function (el) {
      el.remove();
    });
  }

  function ago(secs) {
    if (secs <= 0) return "now";
    if (secs < 60) return secs + " s ago";
    var m = Math.floor(secs / 60), s = secs % 60;
    return m + " min" + (s ? " " + s + " s" : "") + " ago";
  }

  // draw puts the crosshair and readout on plot at the point `back` places
  // before the newest one.
  function draw(plot, back) {
    clearAll();
    var n = +plot.dataset.n, slots = +plot.dataset.slots, step = +plot.dataset.step;
    if (!n || slots < 2) return;
    back = Math.max(0, Math.min(n - 1, back));
    var idx = n - 1 - back;
    var frac = 1 - back / (slots - 1);
    var names = (plot.dataset.names || "").split("|");
    var cross = document.createElement("span");
    cross.className = "ts-cross";
    cross.style.left = (frac * 100) + "%";
    var read = document.createElement("div");
    read.className = "ts-read";
    read.setAttribute("role", "status");
    var when = document.createElement("div");
    when.className = "ts-when";
    when.textContent = ago(back * step) + (step > 1 ? " (peak of " + step + " s)" : "");
    read.appendChild(when);
    ["l0", "l1"].forEach(function (k, i) {
      if (!plot.dataset[k]) return;
      var row = document.createElement("div");
      row.className = "ts-row s" + (i + 1);
      var v = document.createElement("b");
      v.textContent = plot.dataset[k].split("|")[idx] || "—";
      row.appendChild(v);
      row.appendChild(document.createTextNode(" " + (names[i] || "")));
      read.appendChild(row);
    });
    if (frac > 0.6) {
      read.classList.add("ts-read-left");
    }
    read.style.left = (frac * 100) + "%";
    plot.appendChild(cross);
    plot.appendChild(read);
  }

  function chartId(plot) {
    return plot.closest(".ts").dataset.chart;
  }

  document.addEventListener("pointermove", function (e) {
    var plot = e.target.closest && e.target.closest(".ts-plot");
    if (!plot) {
      if (hold && document.activeElement && !document.activeElement.classList.contains("ts-plot")) {
        hold = null;
        clearAll();
      }
      return;
    }
    var r = plot.getBoundingClientRect();
    var slots = +plot.dataset.slots;
    var frac = Math.max(0, Math.min(1, (e.clientX - r.left) / r.width));
    hold = { chart: chartId(plot), back: Math.round((1 - frac) * (slots - 1)) };
    draw(plot, hold.back);
  });

  document.addEventListener("keydown", function (e) {
    var plot = e.target.closest && e.target.closest(".ts-plot");
    if (!plot) return;
    var back = hold && hold.chart === chartId(plot) ? hold.back : 0;
    if (e.key === "ArrowLeft") back += 1;
    else if (e.key === "ArrowRight") back -= 1;
    else if (e.key === "Home") back = +plot.dataset.n - 1;
    else if (e.key === "End") back = 0;
    else if (e.key === "Escape") { hold = null; clearAll(); return; }
    else return;
    e.preventDefault();
    hold = { chart: chartId(plot), back: Math.max(0, Math.min(+plot.dataset.n - 1, back)) };
    draw(plot, hold.back);
  });

  var swapping = false; // set while an SSE swap replaces the charts
  var focused = null; // chart id that had keyboard focus before the swap

  document.addEventListener("focusin", function (e) {
    if (e.target.classList && e.target.classList.contains("ts-plot")) {
      var id = chartId(e.target);
      if (!hold || hold.chart !== id) hold = { chart: id, back: 0 };
      draw(e.target, hold.back);
    }
  });

  document.addEventListener("focusout", function (e) {
    if (!swapping && e.target.classList && e.target.classList.contains("ts-plot")) {
      hold = null;
      clearAll();
    }
  });

  // After each SSE swap the charts are new elements: keep keyboard focus on
  // the chart that had it and draw the readout again where it was.
  document.addEventListener("htmx:sseBeforeMessage", function () {
    swapping = true;
    var a = document.activeElement;
    focused = a && a.classList && a.classList.contains("ts-plot") ? chartId(a) : null;
  });
  document.addEventListener("htmx:sseMessage", function () {
    if (focused) {
      var f = plotOf(focused);
      if (f) f.focus({ preventScroll: true });
    }
    swapping = false;
    if (!hold) return;
    var plot = plotOf(hold.chart);
    if (plot) draw(plot, hold.back);
  });
})();
