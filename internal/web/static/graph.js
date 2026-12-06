(function () {
  var box = document.getElementById("graph");
  if (!box || typeof cytoscape === "undefined") return;
  fetch(box.dataset.src, { credentials: "same-origin" })
    .then(function (r) { if (!r.ok) throw new Error("graph data " + r.status); return r.json(); })
    .then(function (g) {
      var cy = cytoscape({
        container: box,
        elements: g.nodes.map(function (n) { return { group: "nodes", data: n }; })
          .concat(g.edges.map(function (e) { return { group: "edges", data: e, classes: e.dashed ? "ingest" : "" }; })),
        layout: { name: "cose", animate: false },
        style: [
          { selector: "node", style: { label: "data(label)", "font-size": 10, "background-color": "#0969da", width: "mapData(degree, 0, 20, 14, 40)", height: "mapData(degree, 0, 20, 14, 40)" } },
          { selector: "node#query", style: { "background-color": "#bf8700", shape: "diamond", width: 28, height: 28 } },
          { selector: "edge", style: { label: "data(label)", "font-size": 8, width: 1.5, "curve-style": "bezier", "target-arrow-shape": "triangle", "line-color": "#8c959f", "target-arrow-color": "#8c959f" } },
          { selector: "edge.ingest", style: { "line-style": "dashed" } }
        ]
      });
      cy.on("tap", "node", function (ev) { var u = ev.target.data("url"); if (u) window.location.assign(u); });
    })
    .catch(function (e) { box.textContent = String(e); });
})();
