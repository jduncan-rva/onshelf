// Client-side docs search: fetches the pages listed in the docs sidebar,
// indexes their h2/h3 sections, and renders links to page#id. No external requests.
(function () {
  "use strict";
  var q = (new URLSearchParams(location.search).get("q") || "").trim();
  var input = document.getElementById("docs-q");
  var status = document.getElementById("search-status");
  var list = document.getElementById("search-results");
  if (input) input.value = q;
  if (!q) return;

  var pages = Array.prototype.map.call(
    document.querySelectorAll('nav[aria-label="Documentation"] a'),
    function (a) { return { href: a.getAttribute("href"), title: a.textContent.trim() }; }
  ).filter(function (p) { return p.href !== "/docs/search/"; });

  function sections(page, doc) {
    var out = [];
    var article = doc.getElementById("content");
    if (!article) return out;
    var current = null;
    Array.prototype.forEach.call(article.querySelectorAll("*"), function (el) {
      if (el.matches("h2, h3")) {
        current = el.id ? { page: page, id: el.id, heading: el.textContent.trim(), text: "" } : null;
        if (current) out.push(current);
      } else if (current && el.children.length === 0) {
        current.text += " " + el.textContent;
      }
    });
    return out;
  }

  function render(matches) {
    list.textContent = "";
    matches.forEach(function (s) {
      var li = document.createElement("li");
      var a = document.createElement("a");
      a.className = "inline-link";
      a.href = s.page.href + "#" + s.id;
      a.textContent = s.heading;
      var meta = document.createElement("p");
      meta.className = "section-subtitle";
      meta.textContent = s.page.title;
      li.appendChild(a);
      li.appendChild(meta);
      list.appendChild(li);
    });
    status.textContent = matches.length
      ? matches.length + " result" + (matches.length === 1 ? "" : "s") + " for “" + q + "”"
      : "No results for “" + q + "”.";
  }

  status.textContent = "Searching…";
  Promise.all(pages.map(function (p) {
    return fetch(p.href).then(function (r) {
      if (!r.ok) throw new Error(p.href + ": HTTP " + r.status);
      return r.text();
    }).then(function (html) {
      return sections(p, new DOMParser().parseFromString(html, "text/html"));
    });
  })).then(function (all) {
    var terms = q.toLowerCase().split(/\s+/);
    var matches = [].concat.apply([], all).filter(function (s) {
      var hay = (s.heading + " " + s.text).toLowerCase();
      return terms.every(function (t) { return hay.indexOf(t) >= 0; });
    });
    render(matches);
  }).catch(function (err) {
    status.textContent = "Search failed: " + err.message;
  });
})();
