// Graph page: draws /graph/data with cytoscape and the fcose layout.
// Labels are short file names that show by zoom level (hubs first), the
// full path is the hover title and the details panel. Clicking a node fades
// everything outside its neighbourhood; double-click opens the document.
(function () {
  "use strict";
  var box = document.getElementById("graph");
  if (!box || typeof cytoscape === "undefined") return;

  var $ = function (id) { return document.getElementById(id); };
  var info = $("ginfo"), legend = $("glegend"), stat = $("gstat"), find = $("gfind");
  var dark = window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)") : null;
  var hasFcose = !!cytoscape("layout", "fcose");

  // Categorical palettes, one per scheme; groups past the last color share
  // the muted color.
  var PALETTE = {
    light: ["#2f6fdb", "#d9480f", "#2b8a3e", "#ae3ec9", "#c92a2a", "#0b7285", "#b35c00", "#5c7cfa", "#a61e4d", "#5f3dc4"],
    dark: ["#6ea8fe", "#ff922b", "#69db7c", "#da77f2", "#ff6b6b", "#3bc9db", "#ffd43b", "#91a7ff", "#f783ac", "#b197fc"]
  };

  function cssVar(name) { return getComputedStyle(document.documentElement).getPropertyValue(name).trim(); }
  function fontPx(name) { return parseFloat(cssVar("--md-sys-typescale-" + name + "-font-size")) * parseFloat(getComputedStyle(document.documentElement).fontSize); }
  function isDark() { return !!(dark && dark.matches); }
  function colorOf(gi) {
    var p = PALETTE[isDark() ? "dark" : "light"];
    return gi >= 0 && gi < p.length ? p[gi] : cssVar("--muted");
  }

  // Color by collection when the graph spans several, otherwise by the top
  // folder of the path, so a single collection still splits into groups.
  function grouping(nodes) {
    var cols = {}, folders = 0;
    nodes.forEach(function (n) {
      if (n.id === "query") return;
      cols[n.collection] = true;
      if ((n.path || "").indexOf("/") > 0) folders++;
    });
    if (Object.keys(cols).length > 1 || folders === 0) {
      return { name: "collection", key: function (n) { return n.collection; } };
    }
    return { name: "folder", key: function (n) { var i = n.path.indexOf("/"); return i > 0 ? n.path.slice(0, i) : "(root)"; } };
  }

  function style() {
    var labelPx = fontPx("label-small"), ink = cssVar("--ink"), ink2 = cssVar("--ink-2"), surface = cssVar("--surface"), edge = cssVar("--edge"), accent = cssVar("--accent"), warn = cssVar("--warn"), sim = cssVar("--sim");
    return [
      { selector: "node", style: {
        "background-color": function (n) { return colorOf(n.data("gi")); },
        width: function (n) { return 10 + Math.min(26, 4 * Math.sqrt(n.data("links") || 0)); },
        height: function (n) { return 10 + Math.min(26, 4 * Math.sqrt(n.data("links") || 0)); },
        "border-width": 1, "border-color": surface,
        label: "", color: ink, "font-size": labelPx, "min-zoomed-font-size": 0, "text-valign": "bottom", "text-margin-y": 3,
        "text-wrap": "ellipsis", "text-max-width": 150,
        "text-outline-color": surface, "text-outline-width": 2, "text-outline-opacity": 0.9
      } },
      { selector: "node.lbl, node.hl, node.hov, node.match, node:selected, node.all-labels, node#query", style: { label: "data(label)" } },
      { selector: "node#query", style: { shape: "diamond", "background-color": warn, width: 26, height: 26, "font-weight": 600, "min-zoomed-font-size": 0 } },
      { selector: "edge", style: {
        width: 1, "line-color": edge, opacity: 0.55, "curve-style": "bezier",
        "target-arrow-shape": "triangle", "target-arrow-color": edge, "arrow-scale": 0.7,
        "font-size": labelPx, color: ink2, "text-rotation": "autorotate",
        "text-background-color": surface, "text-background-opacity": 0.9, "text-background-padding": 2
      } },
      { selector: "edge.ingest", style: { "line-style": "dashed" } },
      { selector: "edge.query", style: { "line-style": "dotted", "target-arrow-shape": "none" } },
      { selector: "node.hl, node.hov", style: { "min-zoomed-font-size": 0, "z-index": 10 } },
      { selector: "edge.hl, edge.hov", style: { label: "data(label)", opacity: 1, width: 2, "line-color": accent, "target-arrow-color": accent, "z-index": 9 } },
      { selector: "edge.similar", style: { "line-color": sim, "target-arrow-shape": "none", opacity: 0.3, width: function (e) { return 0.6 + 3 * Math.max(0, (e.data("score") || 0) - 0.5); } } },
      { selector: "edge.similar.hl, edge.similar.hov", style: { "line-color": sim, opacity: 1, width: 2.5 } },
      { selector: "node.match", style: { "border-width": 3, "border-color": warn, "min-zoomed-font-size": 0, "z-index": 11 } },
      { selector: "node:selected", style: { "border-width": 3, "border-color": accent, "font-weight": 600, "z-index": 12 } },
      { selector: ".faded", style: { opacity: 0.12, "text-opacity": 0 } },
      { selector: ".off, .iso", style: { display: "none" } }
    ];
  }

  function layout(cy, animate) {
    var opts = hasFcose ? {
      name: "fcose", quality: "default", randomize: true, animate: animate, animationDuration: 400,
      nodeDimensionsIncludeLabels: false, packComponents: true, tile: true,
      tilingPaddingVertical: 14, tilingPaddingHorizontal: 14,
      nodeRepulsion: 20000,
      // Semantic edges pull less and longer than stored links, so similar
      // documents drift together without hiding the link structure.
      idealEdgeLength: function (e) { return e.hasClass("similar") ? 140 : 90; },
      edgeElasticity: function (e) { return e.hasClass("similar") ? 0.15 : 0.4; }, gravity: 0.3, gravityRange: 3.2,
      nodeSeparation: 80, numIter: 2500, padding: 24
    } : { name: "cose", animate: false, componentSpacing: 60, nodeRepulsion: 9000, padding: 24 };
    cy.elements(":visible").layout(opts).run();
  }

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  fetch(box.dataset.src, { credentials: "same-origin" })
    .then(function (r) { if (!r.ok) throw new Error("graph data " + r.status); return r.json(); })
    .then(draw)
    .catch(function (e) { box.textContent = String(e); });

  function draw(g) {
    var grp = grouping(g.nodes), counts = {}, order = [];
    g.nodes.forEach(function (n) {
      if (n.id === "query") return;
      var k = grp.key(n);
      if (!(k in counts)) { counts[k] = 0; order.push(k); }
      counts[k]++;
    });
    order.sort(function (a, b) { return counts[b] - counts[a] || (a < b ? -1 : 1); });
    var gi = {};
    order.forEach(function (k, i) { gi[k] = i; });

    var big = g.nodes.length > 150;
    var cy = cytoscape({
      container: box,
      elements: g.nodes.map(function (n) {
        var d = Object.assign({}, n, { gi: n.id === "query" ? -1 : gi[grp.key(n)], group: n.id === "query" ? "" : grp.key(n) });
        return { group: "nodes", data: d };
      }).concat(g.edges.map(function (e) {
        var cls = e.source === "query" ? "query" : (e.similar ? "similar" : (e.dashed ? "ingest" : ""));
        return { group: "edges", data: e, classes: cls };
      })),
      style: style(),
      minZoom: 0.05, maxZoom: 4,
      textureOnViewport: big, hideEdgesOnViewport: big, boxSelectionEnabled: false
    });

    // links counts document-to-document edges only: in a search graph every
    // hit has an edge from the query node, which says nothing about the hit.
    var docLinks = cy.edges().not(".query, .similar"), simEdges = cy.edges(".similar");
    cy.nodes().forEach(function (n) { n.data("links", n.connectedEdges().intersection(docLinks).length); });
    cy.style(style());

    var docs = cy.nodes().not("#query");
    stat.textContent = docs.length + " documents, " + docLinks.length + " links, " + simEdges.length + " semantic" + (hasFcose ? "" : " (fallback layout)");
    if (!docs.length) { info.hidden = false; info.replaceChildren(el("p", "muted", "No documents to draw.")); }

    // Labels: the best linked documents get theirs first, and more follow as
    // the view zooms in, so the overview is never a wall of overlapping text.
    var ranked = docs.sort(function (a, b) { return (b.data("links") - a.data("links")) || (a.data("label") < b.data("label") ? -1 : 1); });
    var baseZoom = 1, pending = false;
    function updateLabels() {
      pending = false;
      var r = cy.zoom() / baseZoom, vis = ranked.filter(":visible");
      var budget = r >= 2.5 ? vis.length : Math.max(8, Math.round(vis.length * Math.min(1, 0.1 * r * r)));
      // Keep labels about 12px on screen whatever the zoom.
      var z = cy.zoom(), bodyPx = fontPx("body-small");
      cy.style().selector("node").style({ "font-size": Math.max(4, bodyPx / z), "text-max-width": 160 / z, "text-margin-y": 3 / z })
        .selector("edge").style({ "font-size": Math.max(3, fontPx("label-small") / z) }).update();
      cy.batch(function () {
        cy.nodes().removeClass("lbl");
        vis.slice(0, budget).addClass("lbl");
      });
    }
    function fitAll(animate) {
      var eles = cy.elements(":visible");
      // A small graph would fit at a zoom that blows nodes and text up.
      var done = function () { if (cy.zoom() > 1.4) { cy.zoom(1.4); cy.center(eles); } baseZoom = cy.zoom(); updateLabels(); };
      if (animate) cy.animate({ fit: { eles: eles, padding: 30 } }, { duration: 250, complete: done });
      else { cy.fit(eles, 30); done(); }
    }
    var wrap = $("gwrap"), fullBtn = $("gfull");
    function setFull(on) {
      wrap.classList.toggle("is-full", on);
      fullBtn.setAttribute("aria-pressed", on ? "true" : "false");
      cy.resize();
      fitAll(true);
    }
    fullBtn.addEventListener("click", function () { setFull(!wrap.classList.contains("is-full")); });
    cy.on("zoom", function () { if (!pending) { pending = true; window.requestAnimationFrame(updateLabels); } });

    layout(cy, false);
    fitAll(false);

    // Legend: one toggle per color group.
    if (order.length > 1) {
      legend.hidden = false;
      legend.appendChild(el("div", "muted", "Color by " + grp.name));
      order.forEach(function (k) {
        var b = el("button", "lg"), sw = el("span", "sw");
        b.type = "button";
        b.setAttribute("aria-pressed", "true");
        sw.style.backgroundColor = colorOf(gi[k]);
        b.append(sw, el("span", "lgname", k), el("span", "muted", String(counts[k])));
        b.title = "Show or hide " + k;
        b.addEventListener("click", function () {
          var on = b.getAttribute("aria-pressed") !== "true";
          b.setAttribute("aria-pressed", String(on));
          cy.nodes().filter(function (n) { return n.data("group") === k; })[on ? "removeClass" : "addClass"]("off");
        });
        legend.appendChild(b);
      });
    }

    var focused = null;
    function clearFocus() {
      focused = null;
      cy.elements().removeClass("faded hl");
      cy.nodes().unselect();
      info.hidden = true;
      info.replaceChildren();
    }

    function focus(n, move) {
      cy.elements().removeClass("hl").addClass("faded");
      var es = n.connectedEdges(":visible"), hood = es.union(es.connectedNodes()).union(n);
      hood.removeClass("faded").addClass("hl");
      cy.nodes().unselect();
      n.select();
      focused = n;
      showInfo(n);
      // Keep the node in the part of the canvas the details panel leaves free.
      var free = box.clientWidth - info.offsetWidth - 16, rp = n.renderedPosition();
      if (move || rp.x > free - 40) {
        var z = move ? Math.max(cy.zoom(), 1) : cy.zoom();
        cy.animate({ zoom: z, pan: { x: free / 2 - n.position("x") * z, y: box.clientHeight / 2 - n.position("y") * z } }, { duration: 250 });
      }
    }

    function neighbourList(n, edges, rel, byScore) {
      var rows = edges.map(function (e) {
        var out = e.source().id() === n.id();
        return { other: out ? e.target() : e.source(), rel: rel(e, out), score: e.data("score") || 0 };
      }).sort(function (a, b) {
        if (byScore && a.score !== b.score) return b.score - a.score;
        return a.other.data("label") < b.other.data("label") ? -1 : 1;
      });
      var list = el("ul", "nb");
      rows.forEach(function (r) {
        var li = el("li"), b = el("button", "link", r.other.data("label"));
        b.type = "button";
        b.title = r.other.id();
        b.addEventListener("click", function () { focus(r.other, true); });
        li.append(b, el("span", "muted", r.rel));
        list.appendChild(li);
      });
      return list;
    }

    var previewSeq = 0;
    function showInfo(n) {
      var d = n.data(), parts = [];
      parts.push(el("h2", null, d.label));
      if (d.path) {
        parts.push(el("div", "mono", d.collection + "/" + d.path));
        var open = el("a", "btn primary", "Open document");
        open.href = d.url;
        parts.push(open);
      }
      var links = n.connectedEdges().not(".similar"), sims = n.connectedEdges(".similar");
      parts.push(el("h3", null, "Links (" + links.length + ")"));
      if (links.length) parts.push(neighbourList(n, links, function (e, out) { return (out ? "out " : "in ") + (e.data("label") || ""); }));
      if (sims.length) {
        var h = el("h3", "simh", "Semantically similar (" + sims.length + ")");
        parts.push(h, neighbourList(n, sims, function (e) { return (e.data("score") || 0).toFixed(2); }, true));
      }
      var pv = null;
      if (d.path) {
        parts.push(el("h3", null, "Preview"));
        pv = el("pre", "gprev muted", "Loading...");
        parts.push(pv);
      }
      info.replaceChildren.apply(info, parts);
      info.hidden = false;
      if (!pv) return;
      var seq = ++previewSeq;
      fetch("/graph/preview?" + new URLSearchParams({ collection: d.collection, path: d.path }), { credentials: "same-origin" })
        .then(function (r) { if (!r.ok) throw new Error("preview " + r.status); return r.json(); })
        .then(function (doc) {
          if (seq !== previewSeq) return;
          var keys = Object.keys(doc.meta || {}).sort();
          if (keys.length) {
            var dl = el("dl", "gmeta");
            keys.forEach(function (k) { dl.append(el("dt", null, k), el("dd", null, doc.meta[k])); });
            pv.before(dl);
          }
          pv.className = "gprev";
          pv.textContent = doc.content + (doc.truncated ? "\n..." : "");
        })
        .catch(function (e) { if (seq === previewSeq) pv.textContent = String(e); });
    }

    cy.on("tap", "node", function (ev) { focus(ev.target, false); });
    cy.on("tap", function (ev) { if (ev.target === cy) clearFocus(); });
    cy.on("dbltap", "node", function (ev) { var u = ev.target.data("url"); if (u) window.location.assign(u); });
    cy.on("mouseover", "node", function (ev) {
      var n = ev.target;
      n.addClass("hov");
      if (!focused) n.connectedEdges().addClass("hov");
      box.title = n.data("path") ? n.data("collection") + "/" + n.data("path") : n.data("label");
    });
    cy.on("mouseout", "node", function (ev) { ev.target.removeClass("hov"); ev.target.connectedEdges().removeClass("hov"); box.removeAttribute("title"); });
    cy.on("mouseover", "edge", function (ev) { ev.target.addClass("hov"); });
    cy.on("mouseout", "edge", function (ev) { ev.target.removeClass("hov"); });
    document.addEventListener("keydown", function (ev) {
      if (ev.key !== "Escape") return;
      if (wrap.classList.contains("is-full")) setFull(false);
      else if (focused) clearFocus();
    });

    // Find: highlight nodes whose name or path contains the text; Enter
    // focuses the first match.
    var matches = cy.collection();
    find.addEventListener("input", function () {
      var t = find.value.trim().toLowerCase();
      cy.nodes().removeClass("match");
      matches = t ? docs.filter(function (n) {
        return (n.data("label") + " " + n.id()).toLowerCase().indexOf(t) >= 0;
      }) : cy.collection();
      matches.addClass("match");
      stat.textContent = t ? matches.length + " matching" : docs.length + " documents, " + docLinks.length + " links, " + simEdges.length + " semantic";
    });
    find.addEventListener("keydown", function (ev) {
      if (ev.key !== "Enter") return;
      ev.preventDefault();
      var vis = matches.filter(":visible");
      if (vis.length === 1) focus(vis[0], true);
      else if (vis.length) cy.animate({ fit: { eles: vis, padding: 60 } }, { duration: 250 });
    });

    $("gsimilar").addEventListener("change", function (ev) {
      simEdges[ev.target.checked ? "removeClass" : "addClass"]("off");
      if (focused) focus(focused, false);
    });
    if (!simEdges.length) $("gsimilar").parentNode.hidden = true;
    $("glabels").addEventListener("change", function (ev) { cy.nodes()[ev.target.checked ? "addClass" : "removeClass"]("all-labels"); });
    $("gisolated").addEventListener("change", function (ev) {
      docs.filter(function (n) { return !n.data("links"); })[ev.target.checked ? "addClass" : "removeClass"]("iso");
      relayout();
    });
    function relayout() {
      layout(cy, false);
      fitAll(true);
    }
    $("gfit").addEventListener("click", function () { fitAll(true); });
    $("grelayout").addEventListener("click", relayout);
    if (dark && dark.addEventListener) {
      dark.addEventListener("change", function () {
        cy.style(style());
        updateLabels();
        legend.querySelectorAll(".lg").forEach(function (b, i) { b.querySelector(".sw").style.backgroundColor = colorOf(i); });
      });
    }
  }

  // The collection and size selects apply at once.
  var form = $("gform");
  if (form) form.addEventListener("change", function () { form.requestSubmit ? form.requestSubmit() : form.submit(); });
})();
