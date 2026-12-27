/* Linux compatibility section for the companion settings page.
   Mounts a "Linux" entry into the ZZZ kit's left rail and renders the
   wallpaper media-integration fix inside the kit's content column.
   Only runs when the server emitted #zzz-linux-boot (Linux builds). */
(function () {
  "use strict";

  var boot = document.getElementById("zzz-linux-boot");
  if (!boot) return;

  var CFG = {
    patch: boot.getAttribute("data-patch") || "/wallpaper/patch",
    health: boot.getAttribute("data-health") || "/api/health",
    version: boot.getAttribute("data-version") || "",
    build: boot.getAttribute("data-build") || ""
  };

  var S = {
    status: null,
    health: null,
    busy: false,
    armed: false,
    armTimer: null,
    autoRefresh: true,
    poll: null,
    active: false,
    lastCheck: 0,
    injected: false,
    mounting: false
  };

  var rail = null, railList = null, item = null, host = null, panel = null;
  var activeClasses = [], usesAria = false, fallback = false;

  /* ---------------- helpers ---------------- */

  function esc(v) {
    return String(v == null ? "" : v).replace(/[&<>"']/g, function (c) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
    });
  }

  function txt(el, s) { if (el) el.textContent = s; }

  function setLabel(el, text) {
    var w = document.createTreeWalker(el, NodeFilter.SHOW_TEXT, null), n, last = null;
    while ((n = w.nextNode())) { if (n.nodeValue && n.nodeValue.trim()) last = n; }
    if (last) last.nodeValue = text; else el.textContent = text;
  }

  function icon(name) {
    var p = {
      check: '<path d="M20 6 9 17l-5-5"/>',
      undo: '<path d="M3 7v6h6"/><path d="M3.5 13a9 9 0 1 0 2.1-9.4L3 7"/>',
      refresh: '<path d="M21 12a9 9 0 1 1-3-6.7"/><path d="M21 3v6h-6"/>',
      copy: '<rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/>',
      bolt: '<path d="M13 2 4 14h7l-1 8 9-12h-7l1-8z"/>'
    }[name] || "";
    return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' + p + "</svg>";
  }

  function toast(msg, kind) {
    if (!panel) return;
    var box = panel.querySelector(".zl-toasts");
    if (!box) return;
    var t = document.createElement("div");
    t.className = "zl-toast zl-toast--" + (kind || "info");
    t.setAttribute("role", "status");
    t.textContent = msg;
    box.appendChild(t);
    setTimeout(function () {
      t.classList.add("zl-out");
      setTimeout(function () { if (t.parentNode) t.parentNode.removeChild(t); }, 260);
    }, 3200);
  }

  function ago(ms) {
    if (!ms) return "never";
    var s = Math.max(0, Math.round((Date.now() - ms) / 1000));
    if (s < 5) return "just now";
    if (s < 60) return s + "s ago";
    return Math.round(s / 60) + "m ago";
  }

  /* ---------------- data ---------------- */

  function getJSON(url) {
    return fetch(url, { headers: { Accept: "application/json" }, cache: "no-store" }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (j) {
        if (!r.ok) throw new Error(j && j.error ? j.error : "HTTP " + r.status);
        return j;
      });
    });
  }

  function postJSON(url, body) {
    return fetch(url, {
      method: "POST",
      headers: { "Content-Type": "application/json", Accept: "application/json" },
      body: JSON.stringify(body)
    }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (j) {
        if (!r.ok) throw new Error(j && j.error ? j.error : "HTTP " + r.status);
        return j;
      });
    });
  }

  function refresh(silent) {
    S.lastCheck = Date.now();
    paint();
    return Promise.all([
      getJSON(CFG.patch).then(function (j) { S.status = j; }).catch(function (e) {
        S.status = { error: e.message || "status unavailable" };
      }),
      getJSON(CFG.health).then(function (j) { S.health = j; }).catch(function () { S.health = null; })
    ]).then(function () {
      paint();
      if (!silent) toast("Status re-checked", "info");
    });
  }

  function act(action) {
    if (S.busy) return;
    S.busy = true; paint();
    postJSON(CFG.patch, { action: action }).then(function (j) {
      S.status = j;
      return getJSON(CFG.health).then(function (h) { S.health = h; }).catch(function () {});
    }).then(function () {
      S.busy = false; S.lastCheck = Date.now(); paint();
      toast(action === "apply" ? "Fix applied — reload the wallpaper" : "Reverted to the original file", action === "apply" ? "ok" : "info");
    }).catch(function (e) {
      S.busy = false; paint();
      toast(e.message || "Action failed", "err");
    });
  }

  function copyPath() {
    var p = S.status && S.status.dir;
    if (!p) { toast("No workshop path resolved", "err"); return; }
    var done = function () { toast("Path copied", "ok"); };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(p).then(done, function () { legacyCopy(p, done); });
    } else legacyCopy(p, done);
  }

  function legacyCopy(text, done) {
    var ta = document.createElement("textarea");
    ta.value = text; ta.setAttribute("readonly", "");
    ta.style.cssText = "position:fixed;top:-1000px;opacity:0";
    document.body.appendChild(ta); ta.select();
    var ok = false;
    try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
    document.body.removeChild(ta);
    ok ? done() : toast("Copy blocked by the browser", "err");
  }

  /* ---------------- panel markup ---------------- */

  function build() {
    var el = document.createElement("section");
    el.className = "zzz-linux";
    el.id = "zzz-linux-panel";
    el.setAttribute("role", "tabpanel");
    el.setAttribute("aria-label", "Linux");
    el.innerHTML =
      '<header class="zl-head">' +
        '<span class="zl-kicker">Inter-Knot · Linux</span>' +
        '<h2 class="zl-title">Platform <em>compatibility</em></h2>' +
        '<p class="zl-sub">Waywallen and other Linux renderers deliver media events but never send Wallpaper Engine\u2019s <code>mediaintegration</code> property, so the TV shows <b>MEDIA INTEGRATION IS OFF</b> while the track below it keeps updating. The shim restores that property locally and is re-applied after Steam updates the wallpaper.</p>' +
      "</header>" +

      '<article class="zl-card">' +
        '<div class="zl-card-h"><h3 class="zl-card-t">Media integration fix</h3><span class="zl-chip zl-mute" data-r="autoChip"><span class="zl-dot"></span><span data-r="autoTxt">auto</span></span></div>' +
        '<div class="zl-state" data-r="stateBox">' +
          '<div><div class="zl-state-big" data-r="stateBig">Checking\u2026</div><div class="zl-state-meta" data-r="stateMeta">Reading workshop state</div></div>' +
          '<div class="zl-state-spacer"></div>' +
          '<span class="zl-chip zl-mute" data-r="stateChip"><span class="zl-dot"></span><span data-r="stateChipTxt">idle</span></span>' +
        "</div>" +
        '<div class="zl-path"><span class="zl-path-label">Workshop</span><span class="zl-path-val" data-r="path">resolving\u2026</span>' +
          '<button type="button" class="zl-btn zl-btn--ghost zl-btn--icon" data-a="copy" title="Copy path" aria-label="Copy workshop path">' + icon("copy") + "</button>" +
        "</div>" +
        '<div class="zl-actions">' +
          '<button type="button" class="zl-btn zl-btn--primary" data-a="apply">' + icon("bolt") + "<span>Apply fix</span></button>" +
          '<button type="button" class="zl-btn zl-btn--danger" data-a="revert">' + icon("undo") + '<span data-r="revertTxt">Revert</span></button>' +
          '<button type="button" class="zl-btn zl-btn--ghost" data-a="refresh">' + icon("refresh") + "<span>Re-check</span></button>" +
          '<label class="zl-toggle"><input type="checkbox" data-a="auto" checked><span class="zl-track"><span class="zl-knob"></span></span><span>Live status</span></label>' +
        "</div>" +
        '<div class="zl-note"><span>' + icon("bolt") + '</span><span><b>Reload the wallpaper</b> in Waywallen after applying — the shim loads with the page. Reverting restores the untouched <code>index.html</code> from the backup and pauses automatic re-application.</span></div>' +
      "</article>" +

      '<article class="zl-card zl-card--info">' +
        '<div class="zl-card-h"><h3 class="zl-card-t">Companion runtime</h3><span class="zl-chip zl-info" data-r="healthChip"><span class="zl-dot"></span><span data-r="healthTxt">linking</span></span></div>' +
        '<p class="zl-card-d">Live readout from the running companion on this machine.</p>' +
        '<div class="zl-grid">' +
          '<div class="zl-tile"><div class="zl-tile-k">Version</div><div class="zl-tile-v" data-r="hVer">\u2014<small data-r="hBuild">build</small></div></div>' +
          '<div class="zl-tile"><div class="zl-tile-k">Protocol</div><div class="zl-tile-v" data-r="hProto">\u2014<small>negotiated range</small></div></div>' +
          '<div class="zl-tile"><div class="zl-tile-k">yt-dlp</div><div class="zl-tile-v" data-r="hYt">\u2014<small>YouTube resolver</small></div></div>' +
          '<div class="zl-tile"><div class="zl-tile-k">FFmpeg</div><div class="zl-tile-v" data-r="hFf">\u2014<small>live transcode</small></div></div>' +
        "</div>" +
        '<div class="zl-caps" data-r="caps"></div>' +
      "</article>" +

      '<div class="zl-toasts" data-r="toasts"></div>';

    el.addEventListener("click", function (ev) {
      var b = ev.target.closest ? ev.target.closest("[data-a]") : null;
      if (!b || !el.contains(b)) return;
      var a = b.getAttribute("data-a");
      if (a === "apply") { disarm(); act("apply"); }
      else if (a === "revert") {
        if (!S.armed) { arm(); }
        else { disarm(); act("revert"); }
      }
      else if (a === "refresh") { disarm(); refresh(false); }
      else if (a === "copy") copyPath();
    });

    var autoInput = el.querySelector('[data-a="auto"]');
    autoInput.addEventListener("change", function () {
      S.autoRefresh = autoInput.checked;
      schedule();
      toast(S.autoRefresh ? "Live status on" : "Live status paused", "info");
    });

    return el;
  }

  function arm() {
    S.armed = true;
    clearTimeout(S.armTimer);
    S.armTimer = setTimeout(disarm, 4500);
    paint();
  }
  function disarm() {
    if (!S.armed) return;
    S.armed = false;
    clearTimeout(S.armTimer);
    paint();
  }

  function ref(name) { return panel ? panel.querySelector('[data-r="' + name + '"]') : null; }

  function paint() {
    if (!panel) return;
    var st = S.status, h = S.health;

    var box = ref("stateBox"), big = ref("stateBig"), meta = ref("stateMeta");
    var chip = ref("stateChip"), chipTxt = ref("stateChipTxt");
    box.classList.remove("zl-state--on", "zl-state--off", "zl-state--err");
    chip.className = "zl-chip";

    if (S.busy) {
      big.textContent = "Working\u2026";
      meta.textContent = "Writing to the workshop folder";
      box.classList.add("zl-state--off");
      chip.classList.add("zl-pending"); chipTxt.textContent = "busy";
    } else if (!st) {
      big.textContent = "Checking\u2026";
      meta.textContent = "Reading workshop state";
      chip.classList.add("zl-pending"); chipTxt.textContent = "loading";
    } else if (st.error && !st.dir) {
      big.textContent = "Not found";
      meta.textContent = st.error;
      box.classList.add("zl-state--err");
      chip.classList.add("zl-bad"); chipTxt.textContent = "error";
    } else if (st.patched) {
      big.textContent = "Applied";
      big.style.color = "var(--zl-green)";
      meta.textContent = "Shim present in index.html \u00b7 checked " + ago(S.lastCheck);
      box.classList.add("zl-state--on");
      chip.classList.add("zl-ok"); chipTxt.textContent = "healthy";
    } else {
      big.textContent = "Not applied";
      big.style.color = "var(--zl-amber)";
      meta.textContent = "Original wallpaper file \u00b7 checked " + ago(S.lastCheck);
      box.classList.add("zl-state--off");
      chip.classList.add("zl-warn"); chipTxt.textContent = "pending";
    }
    if (st && !st.error) big.style.color = st.patched ? "var(--zl-green)" : "var(--zl-amber)";
    if (st && st.error && !st.dir) big.style.color = "var(--zl-red)";

    txt(ref("path"), (st && st.dir) ? st.dir : ((st && st.error) || "workshop folder not found"));

    var ac = ref("autoChip");
    ac.className = "zl-chip " + (st && st.auto ? "zl-ok" : "zl-mute");
    txt(ref("autoTxt"), st && st.auto ? "auto re-apply on" : "auto re-apply off");

    var applyBtn = panel.querySelector('[data-a="apply"]');
    var revertBtn = panel.querySelector('[data-a="revert"]');
    var refreshBtn = panel.querySelector('[data-a="refresh"]');
    var copyBtn = panel.querySelector('[data-a="copy"]');
    applyBtn.disabled = S.busy || !st || !st.dir || !!st.patched;
    revertBtn.disabled = S.busy || !st || !st.dir || (!st.patched && !(st.auto === false));
    refreshBtn.disabled = S.busy;
    copyBtn.disabled = !st || !st.dir;
    revertBtn.classList.toggle("zl-btn--armed", S.armed);
    txt(ref("revertTxt"), S.armed ? "Confirm revert?" : "Revert");

    var hc = ref("healthChip");
    if (h) {
      hc.className = "zl-chip " + (h.ready ? "zl-ok" : "zl-warn");
      txt(ref("healthTxt"), h.ready ? "ready" : "warming up");
      txt(ref("hVer"), h.version || CFG.version || "\u2014");
      txt(ref("hBuild"), "build " + (CFG.build || "dev"));
      txt(ref("hProto"), "v" + (h.protocolVersion != null ? h.protocolVersion : "?"));
      var pr = ref("hProto").querySelector("small");
      if (pr) pr.textContent = "range " + (h.protocolMin != null ? h.protocolMin : "?") + "\u2013" + (h.protocolMax != null ? h.protocolMax : "?");
      txt(ref("hYt"), h.ytDlpReady ? "Ready" : "Fetching");
      ref("hYt").style.color = h.ytDlpReady ? "var(--zl-green)" : "var(--zl-amber)";
      var yts = ref("hYt").querySelector("small"); if (yts) yts.textContent = "YouTube resolver";
      txt(ref("hFf"), h.ffmpegReady ? "Ready" : "Missing");
      ref("hFf").style.color = h.ffmpegReady ? "var(--zl-green)" : "var(--zl-red)";
      var ffs = ref("hFf").querySelector("small"); if (ffs) ffs.textContent = "live transcode";
      var caps = ref("caps"); caps.innerHTML = "";
      var names = h.capabilities ? Object.keys(h.capabilities) : [];
      names.forEach(function (k) {
        if (!h.capabilities[k]) return;
        var s = document.createElement("span");
        s.className = "zl-cap";
        s.textContent = k.replace(/([A-Z])/g, " $1").trim();
        caps.appendChild(s);
      });
      if (!names.length) caps.innerHTML = '<span class="zl-cap">no capabilities reported</span>';
    } else {
      hc.className = "zl-chip zl-bad";
      txt(ref("healthTxt"), "offline");
      txt(ref("hVer"), CFG.version || "\u2014");
      txt(ref("hProto"), "\u2014");
      txt(ref("hYt"), "\u2014");
      txt(ref("hFf"), "\u2014");
      ref("caps").innerHTML = '<span class="zl-cap">companion not responding</span>';
    }
  }

  function schedule() {
    clearInterval(S.poll);
    S.poll = null;
    if (!S.autoRefresh) return;
    S.poll = setInterval(function () {
      if (S.busy || document.hidden) return;
      if (!fallback && !S.active) return;
      refresh(true);
    }, 15000);
  }

  /* ---------------- kit integration ---------------- */

  function findRail() {
    var all = document.querySelectorAll("div,nav,ul,aside,section");
    var best = null, bestArea = Infinity;
    for (var i = 0; i < all.length; i++) {
      var el = all[i];
      if (el.contains(panel)) continue;
      var t = el.textContent || "";
      if (t.indexOf("Language") < 0 || t.indexOf("Connection") < 0) continue;
      var r = el.getBoundingClientRect();
      if (r.width < 70 || r.width > 380 || r.height < 80) continue;
      var area = r.width * r.height;
      if (area < bestArea) { bestArea = area; best = el; }
    }
    return best;
  }

  function itemFor(railEl, label) {
    var nodes = railEl.querySelectorAll("*");
    var found = null;
    for (var i = 0; i < nodes.length; i++) {
      var n = nodes[i];
      if ((n.textContent || "").trim() !== label) continue;
      if (n.querySelector("input,select,textarea")) continue;
      found = n;
    }
    return found;
  }

  function contentHost(railEl) {
    var anchor = document.getElementById("language") || document.querySelector("select");
    if (!anchor) return null;
    var rr = railEl.getBoundingClientRect();
    var node = anchor, best = null;
    while (node && node !== document.body) {
      var r = node.getBoundingClientRect();
      if (r.left >= rr.right - 12 && r.width > rr.width * 1.4 && r.height > 120) best = node;
      node = node.parentElement;
    }
    return best;
  }

  function mount() {
    if (S.mounting) return;
    S.mounting = true;
    try {
      rail = findRail();
      if (!rail) { mountFallback(); return; }

      var lang = itemFor(rail, "Language");
      var conn = itemFor(rail, "Connection") || itemFor(rail, "YouTube Playback");
      if (!lang || !conn) { mountFallback(); return; }

      railList = conn.parentElement;
      if (!railList || !railList.contains(lang)) { mountFallback(); return; }

      activeClasses = [];
      for (var i = 0; i < lang.classList.length; i++) {
        var c = lang.classList[i];
        if (!conn.classList.contains(c)) activeClasses.push(c);
      }
      usesAria = lang.hasAttribute("aria-selected");

      if (!item || !railList.contains(item)) {
        item = conn.cloneNode(true);
        item.removeAttribute("id");
        item.removeAttribute("aria-controls");
        item.setAttribute("data-zz-linux", "1");
        setLabel(item, "Linux");
        if (item.tagName !== "BUTTON" && item.tagName !== "A") {
          item.setAttribute("role", "tab");
          item.setAttribute("tabindex", "0");
        }
        item.addEventListener("click", function (ev) { ev.preventDefault(); ev.stopPropagation(); select(); });
        item.addEventListener("keydown", function (ev) {
          if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); select(); }
        });
        railList.appendChild(item);
      }

      host = contentHost(rail);
      if (!host) { mountFallback(); return; }

      if (!panel) { panel = build(); }
      panel.classList.remove("zzz-linux--fallback");
      if (panel.parentElement !== host) host.appendChild(panel);
      panel.style.display = "none";
      fallback = false;
      S.injected = true;

      if (!rail.__zzLinuxBound) {
        rail.__zzLinuxBound = true;
        rail.addEventListener("click", function (ev) {
          var t = ev.target;
          if (item && (t === item || item.contains(t))) return;
          deselect();
        }, true);
      }
      paint();
    } finally {
      S.mounting = false;
    }
  }

  function mountFallback() {
    fallback = true;
    if (!panel) panel = build();
    panel.classList.add("zzz-linux--fallback");
    var form = document.getElementById("settings") || document.querySelector("main") || document.body;
    if (panel.parentElement !== form) form.appendChild(panel);
    panel.style.display = "";
    S.injected = true;
    paint();
  }

  function select() {
    if (!item || !host || !panel) return;
    S.active = true;
    var siblings = railList.children;
    for (var i = 0; i < siblings.length; i++) {
      var s = siblings[i];
      for (var j = 0; j < activeClasses.length; j++) s.classList.remove(activeClasses[j]);
      if (usesAria) s.setAttribute("aria-selected", s === item ? "true" : "false");
    }
    for (var k = 0; k < activeClasses.length; k++) item.classList.add(activeClasses[k]);
    if (usesAria) item.setAttribute("aria-selected", "true");

    var kids = host.children;
    for (var n = 0; n < kids.length; n++) {
      var ch = kids[n];
      if (ch === panel) continue;
      if (ch.getAttribute("data-zz-prev") === null) ch.setAttribute("data-zz-prev", ch.style.display || "");
      ch.style.display = "none";
    }
    panel.style.display = "";
    panel.scrollTop = 0;
    refresh(true);
  }

  function deselect() {
    if (!S.active) return;
    S.active = false;
    disarm();
    if (item) {
      for (var j = 0; j < activeClasses.length; j++) item.classList.remove(activeClasses[j]);
      if (usesAria) item.setAttribute("aria-selected", "false");
    }
    if (panel) panel.style.display = "none";
    if (host) {
      var kids = host.children;
      for (var n = 0; n < kids.length; n++) {
        var ch = kids[n];
        if (ch === panel) continue;
        var prev = ch.getAttribute("data-zz-prev");
        if (prev !== null) { ch.style.display = prev; ch.removeAttribute("data-zz-prev"); }
      }
    }
  }

  /* ---------------- boot ---------------- */

  var reMountTimer = null;
  function ensure() {
    clearTimeout(reMountTimer);
    reMountTimer = setTimeout(function () {
      var railGone = !item || !document.body.contains(item);
      var panelGone = !panel || !document.body.contains(panel);
      if (railGone || panelGone) {
        var wasActive = S.active;
        S.active = false;
        item = null;
        mount();
        if (wasActive && !fallback) select();
      }
    }, 120);
  }

  function start() {
    mount();
    refresh(true);
    schedule();
    var mo = new MutationObserver(function (muts) {
      for (var i = 0; i < muts.length; i++) {
        var m = muts[i];
        if (m.target && panel && (m.target === panel || panel.contains(m.target))) continue;
        ensure();
        return;
      }
    });
    mo.observe(document.body, { childList: true, subtree: true });
    document.addEventListener("visibilitychange", function () {
      if (!document.hidden && (S.active || fallback)) refresh(true);
    });
    window.addEventListener("beforeunload", function () { clearInterval(S.poll); clearTimeout(S.armTimer); });
  }

  if (document.readyState === "complete") setTimeout(start, 0);
  else window.addEventListener("load", function () { setTimeout(start, 0); });
})();