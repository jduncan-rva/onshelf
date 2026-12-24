// Shared OnShelf public site enhancements: theme toggle, code copy buttons,
// scroll reveal observer, and docs navigation aids. Zero external requests.
(function () {
  "use strict";

  var root = document.documentElement;
  var THEME_KEY = "onshelf-theme";
  var reducedMotion = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;

  function getSavedTheme() {
    try {
      var val = localStorage.getItem(THEME_KEY);
      return val === "light" || val === "dark" ? val : "";
    } catch (e) {
      return "";
    }
  }

  function getEffectiveTheme() {
    if (root.dataset.theme === "light" || root.dataset.theme === "dark") {
      return root.dataset.theme;
    }
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
  }

  function applyTheme(theme, persist) {
    if (theme === "light" || theme === "dark") {
      root.dataset.theme = theme;
      if (persist) {
        try {
          localStorage.setItem(THEME_KEY, theme);
        } catch (e) {}
      }
      window.dispatchEvent(new CustomEvent("onshelf-theme-change", { detail: { theme: theme } }));
    }
    syncThemeButtons();
  }

  function syncThemeButtons() {
    var current = getEffectiveTheme();
    var nextLabel = current === "dark" ? "Switch to light theme (Rag Paper)" : "Switch to dark theme (Midnight Cloth)";
    document.querySelectorAll("[data-theme-toggle]").forEach(function (btn) {
      btn.setAttribute("aria-label", nextLabel);
      btn.setAttribute("title", nextLabel);
      btn.setAttribute("aria-pressed", String(current === "dark"));
    });
  }

  function initTheme() {
    var saved = getSavedTheme();
    if (saved) root.dataset.theme = saved;
    syncThemeButtons();
    document.querySelectorAll("[data-theme-toggle]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var next = getEffectiveTheme() === "dark" ? "light" : "dark";
        if (document.startViewTransition && !reducedMotion) {
          var vt = document.startViewTransition(function () {
            applyTheme(next, true);
          });
          vt.ready.catch(function () {});
          vt.finished.catch(function () {});
        } else {
          applyTheme(next, true);
        }
      });
    });
    if (window.matchMedia) {
      var mq = window.matchMedia("(prefers-color-scheme: dark)");
      var onChange = function () {
        if (!getSavedTheme()) syncThemeButtons();
      };
      if (mq.addEventListener) mq.addEventListener("change", onChange);
    }
  }

  function initCopyButtons() {
    document.querySelectorAll("pre.code-block, .prose pre").forEach(function (pre) {
      if (pre.parentElement && pre.parentElement.classList.contains("code-wrap")) return;
      var wrap = document.createElement("div");
      wrap.className = "code-wrap";
      pre.parentNode.insertBefore(wrap, pre);
      wrap.appendChild(pre);

      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = "code-copy-btn";
      btn.textContent = "Copy";
      btn.setAttribute("aria-label", "Copy code snippet");
      var timer = null;

      btn.addEventListener("click", function () {
        var code = pre.querySelector("code");
        var text = (code ? code.textContent : pre.textContent) || "";
        var done = function () {
          btn.textContent = "Copied";
          btn.dataset.copied = "true";
          if (timer) clearTimeout(timer);
          timer = setTimeout(function () {
            btn.textContent = "Copy";
            delete btn.dataset.copied;
          }, 1800);
        };
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(text).then(done).catch(function () {
            fallbackCopy(text, done);
          });
        } else {
          fallbackCopy(text, done);
        }
      });

      wrap.appendChild(btn);
    });
  }

  function fallbackCopy(text, done) {
    var ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    try {
      if (document.execCommand("copy")) done();
    } catch (e) {} finally {
      document.body.removeChild(ta);
    }
  }

  function initScrollReveal() {
    var targets = document.querySelectorAll("[data-reveal]");
    if (!targets.length) return;
    if (reducedMotion || !("IntersectionObserver" in window)) {
      targets.forEach(function (el) {
        el.classList.add("is-visible");
      });
      return;
    }
    var io = new IntersectionObserver(
      function (entries) {
        entries.forEach(function (entry) {
          if (entry.isIntersecting) {
            entry.target.classList.add("is-visible");
            io.unobserve(entry.target);
          }
        });
      },
      { rootMargin: "0px 0px -8% 0px", threshold: 0.06 }
    );
    targets.forEach(function (el) {
      io.observe(el);
    });
  }

  function initDocsEnhancements() {
    var article = document.querySelector("#content.prose");
    var nav = document.querySelector('nav[aria-label="Documentation"]');
    if (!article || !nav) return;

    // Subtle anchor links on h2/h3 headings
    var headings = article.querySelectorAll("h2[id], h3[id]");
    headings.forEach(function (h) {
      if (h.querySelector(".heading-anchor")) return;
      var a = document.createElement("a");
      a.className = "heading-anchor";
      a.href = "#" + h.id;
      a.textContent = "#";
      a.setAttribute("aria-label", "Link to " + h.textContent.trim());
      h.appendChild(a);
    });

    // On-page TOC for longer guides (>= 3 h2 sections)
    var h2s = Array.prototype.slice.call(article.querySelectorAll("h2[id]"));
    if (h2s.length >= 3 && !article.querySelector(".docs-toc")) {
      var toc = document.createElement("nav");
      toc.className = "docs-toc";
      toc.setAttribute("aria-label", "On this page");
      var label = document.createElement("p");
      label.className = "docs-toc-label";
      label.textContent = "On this page";
      var ul = document.createElement("ul");
      h2s.forEach(function (h) {
        var li = document.createElement("li");
        var link = document.createElement("a");
        link.href = "#" + h.id;
        // Clone heading without anchor symbol
        var text = "";
        h.childNodes.forEach(function (n) {
          if (n.nodeType === 1 && n.classList.contains("heading-anchor")) return;
          text += n.textContent;
        });
        link.textContent = text.trim();
        li.appendChild(link);
        ul.appendChild(li);
      });
      toc.appendChild(label);
      toc.appendChild(ul);
      article.insertBefore(toc, h2s[0]);
    }

    // Previous / Next guide pager derived from the sidebar nav
    var links = Array.prototype.slice.call(nav.querySelectorAll("a")).filter(function (a) {
      return a.getAttribute("href") !== "/docs/search/";
    });
    var currentIdx = links.findIndex(function (a) {
      return a.getAttribute("aria-current") === "page";
    });
    if (currentIdx >= 0 && !article.parentNode.querySelector(".docs-pager")) {
      var pager = document.createElement("nav");
      pager.className = "docs-pager";
      pager.setAttribute("aria-label", "Guide pagination");

      if (currentIdx > 0) {
        var prev = links[currentIdx - 1];
        var prevLink = document.createElement("a");
        prevLink.className = "docs-pager-link";
        prevLink.href = prev.getAttribute("href");
        var prevDir = document.createElement("span");
        prevDir.className = "docs-pager-dir";
        prevDir.textContent = "Previous";
        prevLink.appendChild(prevDir);
        var prevTitle = document.createElement("span");
        prevTitle.className = "docs-pager-title";
        prevTitle.textContent = prev.textContent.trim();
        prevLink.appendChild(prevTitle);
        pager.appendChild(prevLink);
      }

      if (currentIdx < links.length - 1) {
        var next = links[currentIdx + 1];
        var nextLink = document.createElement("a");
        nextLink.className = "docs-pager-link docs-pager-next";
        nextLink.href = next.getAttribute("href");
        var nextDir = document.createElement("span");
        nextDir.className = "docs-pager-dir";
        nextDir.textContent = "Next";
        nextLink.appendChild(nextDir);
        var nextTitle = document.createElement("span");
        nextTitle.className = "docs-pager-title";
        nextTitle.textContent = next.textContent.trim();
        nextLink.appendChild(nextTitle);
        pager.appendChild(nextLink);
      }

      article.parentNode.appendChild(pager);
    }
  }

  initTheme();
  initCopyButtons();
  initDocsEnhancements();
  initScrollReveal();

  window.OnShelfSite = {
    getEffectiveTheme: getEffectiveTheme,
    applyTheme: applyTheme
  };
})();
