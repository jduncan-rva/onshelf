// Interactive controls & subtle motion for the OnShelf landing page.
// Zero external requests. Full prefers-reduced-motion support.
(function () {
  "use strict";

  var reducedMotion = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;

  function withTransition(fn) {
    if (document.startViewTransition && !reducedMotion) {
      var vt = document.startViewTransition(fn);
      vt.ready.catch(function () {});
      vt.finished.catch(function () {});
    } else {
      fn();
    }
  }

  function isFocusWithin(el) {
    return Boolean(el && el.contains(document.activeElement));
  }

  function bindTablistFocus(tablist, onFocusIn, onFocusOut) {
    if (!tablist) return;
    tablist.addEventListener("focusin", onFocusIn);
    tablist.addEventListener("focusout", function (ev) {
      if (ev.relatedTarget && tablist.contains(ev.relatedTarget)) return;
      onFocusOut();
    });
  }

  function bindTabKeys(tabs, onSelect) {
    tabs.forEach(function (tab, i) {
      tab.addEventListener("keydown", function (ev) {
        if (ev.altKey || ev.ctrlKey || ev.metaKey || ev.shiftKey) return;
        var next = -1;
        if (ev.key === "ArrowRight") next = (i + 1) % tabs.length;
        else if (ev.key === "ArrowLeft") next = (i - 1 + tabs.length) % tabs.length;
        else if (ev.key === "Home") next = 0;
        else if (ev.key === "End") next = tabs.length - 1;
        else return;
        ev.preventDefault();
        onSelect(next);
        tabs[next].focus();
      });
    });
  }

  // 1. Hero Bookstore Check Animated Stage
  function initStage() {
    var stage = document.getElementById("bookstore-stage");
    var dataEl = document.getElementById("stage-data");
    if (!stage || !dataEl) return;

    var scenarios = JSON.parse(dataEl.textContent || "[]");
    if (!scenarios.length) return;

    var tablist = stage.querySelector('[role="tablist"]');
    var tabs = Array.prototype.slice.call(stage.querySelectorAll("[data-stage-tab]"));
    var pauseBtn = document.getElementById("st-pause");
    var isbnEl = document.getElementById("st-isbn");
    var statusEl = document.getElementById("st-scan-label");
    var headlineEl = document.getElementById("st-headline");
    var matchEl = document.getElementById("st-match");
    var coverEl = document.getElementById("st-cover");
    var coverTitleEl = document.getElementById("st-cover-title");
    var coverAuthorEl = document.getElementById("st-cover-author");
    var audioIcon = document.getElementById("st-audio-mark");
    var titleEl = document.getElementById("st-title");
    var authorEl = document.getElementById("st-author");
    var noteEl = document.getElementById("st-note");
    var badgesEl = document.getElementById("st-badges");
    var rowsEl = document.getElementById("st-rows");

    var index = 0;
    var paused = reducedMotion;
    var inView = true;
    var timers = [];

    function clearTimers() {
      timers.forEach(function (id) {
        clearTimeout(id);
      });
      timers = [];
    }

    function canAutoplay() {
      return !paused && inView && !isFocusWithin(tablist);
    }

    function later(ms, fn) {
      timers.push(setTimeout(function () {
        if (canAutoplay()) fn();
      }, ms));
    }

    function settleCurrent() {
      clearTimers();
      stage.dataset.phase = "done";
      statusEl.textContent = "Checked ISBN";
      isbnEl.textContent = scenarios[index].isbn;
    }

    function scheduleNext(delay) {
      clearTimers();
      later(delay, function () {
        index = (index + 1) % scenarios.length;
        playCycle();
      });
    }

    function renderScenario(s) {
      tabs.forEach(function (tab, i) {
        var active = i === index;
        tab.setAttribute("aria-selected", String(active));
        tab.tabIndex = active ? 0 : -1;
      });
      matchEl.textContent = s.match;
      headlineEl.textContent = s.headline;
      coverEl.className = "cloth-cover " + s.coverClass;
      coverTitleEl.textContent = s.coverTitle;
      coverAuthorEl.textContent = s.coverAuthor;
      audioIcon.hidden = !s.audio;
      titleEl.textContent = s.title;
      authorEl.textContent = s.author;
      noteEl.textContent = s.note;

      badgesEl.textContent = "";
      s.badges.forEach(function (b) {
        var span = document.createElement("span");
        span.className = "badge " + b.cls;
        span.textContent = b.label;
        badgesEl.appendChild(span);
      });

      rowsEl.textContent = "";
      s.rows.forEach(function (r) {
        var row = document.createElement("div");
        row.className = "verdict-row";
        var k = document.createElement("span");
        k.className = "verdict-row-key";
        k.textContent = r.key;
        var v = document.createElement("span");
        v.className = "verdict-row-val";
        if (r.star) {
          var star = document.createElementNS("http://www.w3.org/2000/svg", "svg");
          star.setAttribute("viewBox", "0 0 24 24");
          star.setAttribute("fill", "currentColor");
          star.setAttribute("class", "star-icon");
          star.setAttribute("aria-hidden", "true");
          var path = document.createElementNS("http://www.w3.org/2000/svg", "path");
          path.setAttribute("d", "M12 2.5l2.84 5.75 6.35.92-4.6 4.48 1.09 6.32L12 17l-5.68 2.97 1.09-6.32-4.6-4.48 6.35-.92L12 2.5z");
          star.appendChild(path);
          v.appendChild(star);
        }
        v.appendChild(document.createTextNode(r.val));
        row.appendChild(k);
        row.appendChild(v);
        rowsEl.appendChild(row);
      });
    }

    function showImmediate(idx) {
      index = idx;
      var s = scenarios[index];
      clearTimers();
      stage.dataset.phase = "done";
      statusEl.textContent = "Checked ISBN";
      isbnEl.textContent = s.isbn;
      withTransition(function () {
        renderScenario(s);
      });
    }

    function playCycle() {
      clearTimers();
      if (!canAutoplay()) return;
      var s = scenarios[index];
      renderScenario(s);
      stage.dataset.phase = "scan";
      statusEl.textContent = "Scanning barcode";
      isbnEl.textContent = "";

      var step = 55;
      for (var i = 1; i <= s.isbn.length; i++) {
        (function (len) {
          later(180 + len * step, function () {
            isbnEl.textContent = s.isbn.slice(0, len);
          });
        })(i);
      }

      var scanDone = 180 + s.isbn.length * step + 280;
      later(scanDone, function () {
        statusEl.textContent = "Checked ISBN";
        stage.dataset.phase = "done";
      });

      later(scanDone + 3600, function () {
        stage.dataset.phase = "out";
        later(280, function () {
          index = (index + 1) % scenarios.length;
          playCycle();
        });
      });
    }

    function setPaused(next) {
      paused = next;
      pauseBtn.setAttribute("aria-pressed", String(paused));
      pauseBtn.textContent = paused ? "Play" : "Pause";
      if (paused) {
        showImmediate(index);
      } else {
        playCycle();
      }
    }

    function selectTab(i) {
      paused = true;
      pauseBtn.setAttribute("aria-pressed", "true");
      pauseBtn.textContent = "Play";
      showImmediate(i);
    }

    tabs.forEach(function (tab, i) {
      tab.addEventListener("click", function () {
        selectTab(i);
      });
    });
    bindTabKeys(tabs, selectTab);

    bindTablistFocus(tablist, function () {
      if (!paused) settleCurrent();
    }, function () {
      if (!paused && inView) scheduleNext(1800);
    });

    pauseBtn.addEventListener("click", function () {
      setPaused(!paused);
    });

    // Sync initial state cleanly (visible settled verdict on first paint)
    renderScenario(scenarios[0]);
    isbnEl.textContent = scenarios[0].isbn;
    statusEl.textContent = "Checked ISBN";
    stage.dataset.phase = "done";
    pauseBtn.setAttribute("aria-pressed", String(paused));
    pauseBtn.textContent = paused ? "Play" : "Pause";

    if ("IntersectionObserver" in window) {
      var io = new IntersectionObserver(function (entries) {
        inView = entries[0].isIntersecting;
        if (!inView) {
          clearTimers();
        } else if (canAutoplay()) {
          scheduleNext(1800);
        }
      }, { threshold: 0.2 });
      io.observe(stage);
    } else if (canAutoplay()) {
      scheduleNext(2200);
    }
  }

  // 2. Real Product Tour (tabs + light/dark screenshot preview)
  function initTour() {
    var tour = document.getElementById("tour");
    if (!tour) return;

    var viewBtns = Array.prototype.slice.call(tour.querySelectorAll("[data-tour-view]"));
    var themeBtns = Array.prototype.slice.call(tour.querySelectorAll("[data-tour-theme]"));
    var panels = Array.prototype.slice.call(tour.querySelectorAll("[data-tour-panel]"));
    var shots = Array.prototype.slice.call(tour.querySelectorAll("img[data-src-light][data-src-dark]"));

    var currentTheme = window.OnShelfSite ? window.OnShelfSite.getEffectiveTheme() : "light";

    function applyTourTheme(theme) {
      currentTheme = theme;
      themeBtns.forEach(function (btn) {
        btn.setAttribute("aria-pressed", String(btn.dataset.tourTheme === theme));
      });
      shots.forEach(function (img) {
        var src = theme === "dark" ? img.dataset.srcDark : img.dataset.srcLight;
        if (img.getAttribute("src") !== src) img.setAttribute("src", src);
      });
    }

    function selectView(view) {
      viewBtns.forEach(function (btn) {
        var active = btn.dataset.tourView === view;
        btn.setAttribute("aria-selected", String(active));
        btn.tabIndex = active ? 0 : -1;
      });
      panels.forEach(function (p) {
        p.hidden = p.dataset.tourPanel !== view;
      });
    }

    function activateView(i) {
      withTransition(function () {
        selectView(viewBtns[i].dataset.tourView);
      });
    }

    viewBtns.forEach(function (btn, i) {
      btn.addEventListener("click", function () {
        activateView(i);
      });
    });
    bindTabKeys(viewBtns, activateView);

    themeBtns.forEach(function (btn) {
      btn.addEventListener("click", function () {
        withTransition(function () {
          applyTourTheme(btn.dataset.tourTheme);
        });
      });
    });

    // Keep preview in sync when global header toggle or OS preference changes
    window.addEventListener("onshelf-theme-change", function (ev) {
      if (ev.detail && (ev.detail.theme === "light" || ev.detail.theme === "dark")) {
        applyTourTheme(ev.detail.theme);
      }
    });
    if (window.matchMedia) {
      var mq = window.matchMedia("(prefers-color-scheme: dark)");
      if (mq.addEventListener) {
        mq.addEventListener("change", function () {
          if (!document.documentElement.dataset.theme) {
            applyTourTheme(mq.matches ? "dark" : "light");
          }
        });
      }
    }

    applyTourTheme(currentTheme);
  }

  // 3. Interactive TBR & Up Next Queue Demo
  function initTBRDemo() {
    var listEl = document.getElementById("tbr-demo-list");
    var filterBtns = Array.prototype.slice.call(document.querySelectorAll("[data-tbr-filter]"));
    if (!listEl || !filterBtns.length) return;

    var filter = "all";
    var items = [
      { id: "persuasion", title: "Persuasion", author: "Jane Austen", owned: true, queue: 1 },
      { id: "jane-eyre", title: "Jane Eyre", author: "Charlotte Brontë", owned: true, queue: 2 },
      { id: "frankenstein", title: "Frankenstein", author: "Mary Shelley", owned: false, queue: null },
      { id: "villette", title: "Villette", author: "Charlotte Brontë", owned: true, queue: null }
    ];

    function nextQueueNum() {
      var max = 0;
      items.forEach(function (it) {
        if (it.queue && it.queue > max) max = it.queue;
      });
      return max + 1;
    }

    function normalizeQueue() {
      var queued = items.filter(function (it) { return it.queue !== null; })
        .sort(function (a, b) { return a.queue - b.queue; });
      queued.forEach(function (it, idx) { it.queue = idx + 1; });
    }

    function render() {
      var visible = items
        .filter(function (it) {
          if (filter === "owned") return it.owned;
          if (filter === "wishlist") return !it.owned;
          return true;
        })
        .sort(function (a, b) {
          if (a.queue !== null && b.queue !== null) return a.queue - b.queue;
          if (a.queue !== null) return -1;
          if (b.queue !== null) return 1;
          return 0;
        });

      listEl.textContent = "";
      visible.forEach(function (it) {
        var li = document.createElement("li");
        li.className = "tbr-item";

        var info = document.createElement("div");
        info.className = "tbr-item-info";
        var t = document.createElement("p");
        t.className = "tbr-item-title";
        t.textContent = it.title;
        var a = document.createElement("p");
        a.className = "tbr-item-author";
        a.textContent = it.author;
        info.appendChild(t);
        info.appendChild(a);

        var actions = document.createElement("div");
        actions.className = "tbr-item-actions";

        var ownBadge = document.createElement("span");
        ownBadge.className = it.owned ? "badge badge-pine" : "badge badge-neutral";
        ownBadge.textContent = it.owned ? "Owned" : "Wishlist";
        actions.appendChild(ownBadge);

        if (it.queue !== null) {
          var qBadge = document.createElement("span");
          qBadge.className = "badge badge-brass font-mono-meta";
          qBadge.textContent = "Up Next #" + it.queue;
          actions.appendChild(qBadge);

          if (it.queue > 1) {
            var upBtn = document.createElement("button");
            upBtn.type = "button";
            upBtn.className = "mini-btn";
            upBtn.textContent = "Move up";
            upBtn.setAttribute("aria-label", "Move " + it.title + " up in Up Next");
            upBtn.addEventListener("click", function () {
              var prev = items.find(function (x) { return x.queue === it.queue - 1; });
              if (prev) {
                prev.queue += 1;
                it.queue -= 1;
                withTransition(render);
              }
            });
            actions.appendChild(upBtn);
          }

          var rmBtn = document.createElement("button");
          rmBtn.type = "button";
          rmBtn.className = "mini-btn";
          rmBtn.textContent = "Remove";
          rmBtn.setAttribute("aria-label", "Remove " + it.title + " from Up Next");
          rmBtn.addEventListener("click", function () {
            it.queue = null;
            normalizeQueue();
            withTransition(render);
          });
          actions.appendChild(rmBtn);
        } else {
          var addBtn = document.createElement("button");
          addBtn.type = "button";
          addBtn.className = "mini-btn mini-btn-accent";
          addBtn.textContent = "+ Up Next";
          addBtn.addEventListener("click", function () {
            it.queue = nextQueueNum();
            withTransition(render);
          });
          actions.appendChild(addBtn);
        }

        li.appendChild(info);
        li.appendChild(actions);
        listEl.appendChild(li);
      });
    }

    filterBtns.forEach(function (btn) {
      btn.addEventListener("click", function () {
        filter = btn.dataset.tbrFilter;
        filterBtns.forEach(function (b) {
          b.setAttribute("aria-pressed", String(b === btn));
        });
        withTransition(render);
      });
    });

    render();
  }

  // 4. Interactive Series Gap Demo
  function initSeriesDemo() {
    var slot = document.getElementById("series-gap-slot");
    var ownedEl = document.getElementById("stat-owned");
    var unreadEl = document.getElementById("stat-unread");
    var resetBtn = document.getElementById("series-reset-btn");
    if (!slot || !ownedEl || !unreadEl || !resetBtn) return;

    var filled = false;

    function render() {
      slot.textContent = "";
      if (filled) {
        var card = document.createElement("div");
        card.className = "series-swatch cloth-cover-pine";
        var numSpan = document.createElement("span");
        numSpan.className = "series-swatch-num";
        numSpan.textContent = "#2.5";
        var statusSpan = document.createElement("span");
        statusSpan.textContent = "Owned";
        card.appendChild(numSpan);
        card.appendChild(statusSpan);
        slot.appendChild(card);
        ownedEl.textContent = "143";
        ownedEl.dataset.bumped = "true";
        unreadEl.textContent = "33";
        unreadEl.dataset.bumped = "true";
        resetBtn.hidden = false;
      } else {
        var btn = document.createElement("button");
        btn.type = "button";
        btn.className = "series-gap-btn";
        var gapNum = document.createElement("span");
        gapNum.textContent = "#2.5";
        var gapAct = document.createElement("span");
        gapAct.className = "series-gap-action";
        gapAct.textContent = "+ Add missing";
        btn.appendChild(gapNum);
        btn.appendChild(gapAct);
        btn.addEventListener("click", function () {
          filled = true;
          withTransition(render);
        });
        slot.appendChild(btn);
        ownedEl.textContent = "142";
        delete ownedEl.dataset.bumped;
        unreadEl.textContent = "32";
        delete unreadEl.dataset.bumped;
        resetBtn.hidden = true;
      }
    }

    resetBtn.addEventListener("click", function () {
      filled = false;
      withTransition(render);
    });

    render();
  }

  // 5. MCP Tool Filter Chips
  function initMCPFilter() {
    var filterBtns = Array.prototype.slice.call(document.querySelectorAll("[data-tool-filter]"));
    var tools = Array.prototype.slice.call(document.querySelectorAll("#mcp-tool-grid li"));
    if (!filterBtns.length || !tools.length) return;

    filterBtns.forEach(function (btn) {
      btn.addEventListener("click", function () {
        var kind = btn.dataset.toolFilter;
        filterBtns.forEach(function (b) {
          b.setAttribute("aria-pressed", String(b === btn));
        });
        tools.forEach(function (li) {
          li.hidden = kind !== "all" && li.dataset.toolKind !== kind;
        });
      });
    });
  }

  // 6. Self-Hosting Code Tabs
  function initHostTabs() {
    var btns = Array.prototype.slice.call(document.querySelectorAll("[data-host-tab]"));
    var panels = Array.prototype.slice.call(document.querySelectorAll("[data-host-panel]"));
    if (!btns.length || !panels.length) return;

    function selectHostTab(i) {
      var target = btns[i].dataset.hostTab;
      btns.forEach(function (b, idx) {
        var active = idx === i;
        b.setAttribute("aria-selected", String(active));
        b.tabIndex = active ? 0 : -1;
      });
      panels.forEach(function (p) {
        p.hidden = p.dataset.hostPanel !== target;
      });
    }

    btns.forEach(function (btn, i) {
      btn.addEventListener("click", function () {
        selectHostTab(i);
      });
    });
    bindTabKeys(btns, selectHostTab);
  }

  initStage();
  initTour();
  initTBRDemo();
  initSeriesDemo();
  initMCPFilter();
  initHostTabs();
})();
