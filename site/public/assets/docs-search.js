// Client-side docs search: fetches the pages listed in the docs sidebar,
// indexes heading + full block text (including prose around inline code/links),
// ranks heading matches above body matches, and renders highlighted snippets.
// Zero external requests and safe DOM construction (no innerHTML).
(function () {
  "use strict";

  var q = (new URLSearchParams(location.search).get("q") || "").trim();
  var sidebarInput = document.getElementById("docs-q");
  var inlineInput = document.getElementById("docs-q-inline");
  var status = document.getElementById("search-status");
  var list = document.getElementById("search-results");
  if (sidebarInput) sidebarInput.value = q;
  if (inlineInput) inlineInput.value = q;
  if (!q || !status || !list) return;

  var pages = Array.prototype.map.call(
    document.querySelectorAll('nav[aria-label="Documentation"] a'),
    function (a) {
      return { href: a.getAttribute("href"), title: a.textContent.trim() };
    }
  ).filter(function (p) {
    return p.href !== "/docs/search/";
  });

  function norm(str) {
    return (str || "").replace(/\s+/g, " ").trim();
  }

  function extractSections(page, doc) {
    var out = [];
    var article = doc.getElementById("content");
    if (!article) return out;

    // Seed with an intro bucket so paragraphs before the first h2 are searchable.
    var current = { page: page, id: "content", heading: page.title, text: "" };
    var hasIntro = false;

    function walk(node) {
      var children = node.children;
      for (var i = 0; i < children.length; i++) {
        var el = children[i];
        if (el.matches("h2, h3, h4")) {
          if (hasIntro && current.id === "content" && current.text) {
            out.push(current);
            hasIntro = false;
          }
          var heading = norm(el.textContent);
          if (el.id) {
            current = { page: page, id: el.id, heading: heading, text: "" };
            out.push(current);
          } else if (heading) {
            current.text += (current.text ? " " : "") + heading;
          }
        } else if (el.matches("p, li, td, th, dt, dd, pre, blockquote")) {
          var t = norm(el.textContent);
          if (t) {
            current.text += (current.text ? " " : "") + t;
            if (current.id === "content") hasIntro = true;
          }
        } else {
          walk(el);
        }
      }
    }

    walk(article);
    if (hasIntro && current.id === "content" && current.text) out.push(current);
    return out;
  }

  function makeSnippet(text, terms) {
    if (!text) return null;
    var lower = text.toLowerCase();
    var firstIdx = -1;
    for (var i = 0; i < terms.length; i++) {
      var idx = lower.indexOf(terms[i]);
      if (idx >= 0 && (firstIdx < 0 || idx < firstIdx)) firstIdx = idx;
    }
    var start = firstIdx > 48 ? firstIdx - 48 : 0;
    var end = Math.min(text.length, start + 150);
    var slice = (start > 0 ? "…" : "") + text.slice(start, end).trim() + (end < text.length ? "…" : "");

    var p = document.createElement("p");
    p.className = "search-snippet";

    // Longest first: at an overlapping prefix (e.g. "read" vs "reading") the
    // alternation must prefer the longer term regardless of query order.
    var escaped = terms
      .filter(Boolean)
      .sort(function (a, b) { return b.length - a.length; })
      .map(function (t) { return t.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"); });
    if (!escaped.length) {
      p.textContent = slice;
      return p;
    }
    var re = new RegExp("(" + escaped.join("|") + ")", "gi");
    var parts = slice.split(re);
    parts.forEach(function (part) {
      if (!part) return;
      var isMatch = terms.some(function (t) { return part.toLowerCase() === t; });
      if (isMatch) {
        var mark = document.createElement("mark");
        mark.textContent = part;
        p.appendChild(mark);
      } else {
        p.appendChild(document.createTextNode(part));
      }
    });
    return p;
  }

  function render(matches, terms) {
    list.textContent = "";
    matches.forEach(function (entry) {
      var s = entry.section;
      var li = document.createElement("li");
      var a = document.createElement("a");
      a.className = "inline-link font-serif-editorial";
      a.href = s.page.href + "#" + s.id;
      a.textContent = s.heading;
      li.appendChild(a);

      var meta = document.createElement("p");
      meta.className = "search-result-meta";
      meta.textContent = s.page.title;
      li.appendChild(meta);

      var snippet = makeSnippet(s.text, terms);
      if (snippet) li.appendChild(snippet);

      list.appendChild(li);
    });
    status.textContent = matches.length
      ? matches.length + " result" + (matches.length === 1 ? "" : "s") + " for “" + q + "”"
      : "No results for “" + q + "”.";
  }

  status.textContent = "Searching…";
  Promise.all(
    pages.map(function (p) {
      return fetch(p.href)
        .then(function (r) {
          if (!r.ok) throw new Error(p.href + ": HTTP " + r.status);
          return r.text();
        })
        .then(function (html) {
          return extractSections(p, new DOMParser().parseFromString(html, "text/html"));
        });
    })
  )
    .then(function (all) {
      var terms = q.toLowerCase().split(/\s+/).filter(Boolean);
      var matches = [];
      [].concat.apply([], all).forEach(function (s) {
        var hLower = s.heading.toLowerCase();
        var tLower = s.text.toLowerCase();
        var hay = hLower + " " + tLower;
        if (!terms.every(function (t) { return hay.indexOf(t) >= 0; })) return;
        var score = 0;
        terms.forEach(function (t) {
          if (hLower.indexOf(t) >= 0) score += 10;
          if (tLower.indexOf(t) >= 0) score += 1;
        });
        matches.push({ section: s, score: score });
      });
      matches.sort(function (a, b) {
        return b.score - a.score;
      });
      render(matches, terms);
    })
    .catch(function (err) {
      status.textContent = "Search failed: " + err.message;
    });
})();
