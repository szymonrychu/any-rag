(function () {
  "use strict";
  var script = document.currentScript;
  var src = script && script.getAttribute("data-mermaid");
  var loading = null;
  var seq = 0;

  function load() {
    if (window.mermaid) return Promise.resolve(window.mermaid);
    if (!loading) {
      loading = new Promise(function (resolve, reject) {
        var s = document.createElement("script");
        s.src = src;
        s.onload = function () {
          var dark = window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches;
          window.mermaid.initialize({
            startOnLoad: false,
            securityLevel: "strict",
            theme: dark ? "dark" : "default",
            htmlLabels: false,
            flowchart: { htmlLabels: false }
          });
          resolve(window.mermaid);
        };
        s.onerror = function () { loading = null; reject(new Error("mermaid failed to load")); };
        document.head.appendChild(s);
      });
    }
    return loading;
  }

  function fences(pre) {
    var found = [];
    var spans = pre.querySelectorAll(":scope > span");
    for (var i = 0; i < spans.length; i++) {
      if (!/^```mermaid\s*$/.test(spans[i].textContent)) continue;
      var lines = [];
      for (i++; i < spans.length && !/^```\s*$/.test(spans[i].textContent); i++) lines.push(spans[i].textContent.replace(/\r?\n$/, ""));
      if (i < spans.length) found.push([spans[i], lines.join("\n")]);
    }
    return found;
  }

  function style(node, css) {
    css.split(";").forEach(function (d) {
      var k = d.indexOf(":");
      if (k <= 0) return;
      var v = d.slice(k + 1).trim();
      var important = /!important\s*$/.test(v);
      node.style.setProperty(d.slice(0, k).trim(), v.replace(/\s*!important\s*$/, ""), important ? "important" : "");
    });
  }

  function adopt(svg) {
    var safe = svg
      .replace(/<(\/?)style\b/g, "<$1mstyle")
      .replace(/<[a-zA-Z][^>]*>/g, function (tag) { return tag.replace(/(\s)style=/g, "$1data-mstyle="); });
    var doc = new DOMParser().parseFromString(safe, "image/svg+xml");
    var root = doc.documentElement;
    if (!root || root.nodeName === "parsererror" || doc.querySelector("parsererror")) throw new Error("bad svg");
    var sheets = [];
    root.querySelectorAll("mstyle").forEach(function (s) {
      var cs = new CSSStyleSheet();
      cs.replaceSync(s.textContent);
      sheets.push(cs);
      s.remove();
    });
    var node = document.importNode(root, true);
    [node].concat(Array.prototype.slice.call(node.querySelectorAll("[data-mstyle]"))).forEach(function (el) {
      if (el.hasAttribute("data-mstyle")) {
        style(el, el.getAttribute("data-mstyle"));
        el.removeAttribute("data-mstyle");
      }
    });
    document.adoptedStyleSheets = document.adoptedStyleSheets.concat(sheets);
    return node;
  }

  function figure(svg) {
    var f = document.createElement("figure");
    f.className = "mermaid";
    f.appendChild(svg);
    return f;
  }

  async function draw(m, mark, text, place) {
    mark.dataset.mermaid = "done";
    try {
      var out = await m.render("mermaid-" + (++seq), text);
      place(figure(adopt(out.svg)));
    } catch (e) {
      document.querySelectorAll('body > [id^="dmermaid-"], body > [id^="mermaid-"]').forEach(function (n) { n.remove(); });
    }
  }

  async function run() {
    var jobs = [];
    document.querySelectorAll("pre > code.language-mermaid").forEach(function (code) {
      var pre = code.parentNode;
      if (pre.dataset.mermaid) return;
      pre.dataset.mermaid = "pending";
      jobs.push([pre, code.textContent, function (f) { pre.replaceWith(f); }]);
    });
    var g = document.getElementById("gmermaid");
    if (g && g.tagName === "PRE" && !g.dataset.mermaid) {
      g.dataset.mermaid = "pending";
      jobs.push([g, g.textContent, function (f) { g.before(f); }]);
    }
    document.querySelectorAll("pre.src").forEach(function (pre) {
      fences(pre).forEach(function (f) {
        if (f[0].dataset.mermaid) return;
        f[0].dataset.mermaid = "pending";
        jobs.push([f[0], f[1], function (fig) { f[0].after(fig); }]);
      });
    });
    if (!jobs.length) return;
    try {
      var m = await load();
      for (var i = 0; i < jobs.length; i++) await draw(m, jobs[i][0], jobs[i][1], jobs[i][2]);
    } catch (e) {
      jobs.forEach(function (j) { j[0].dataset.mermaid = "done"; });
    }
  }

  if (!window.__mermaidInit) {
    window.__mermaidInit = true;
    document.addEventListener("DOMContentLoaded", run);
    document.addEventListener("htmx:load", run);
  }
  if (document.readyState !== "loading") run();
})();
