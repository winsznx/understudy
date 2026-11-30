// Understudy keeper screens. Everything here runs under a CSP with no
// inline script, so behaviour hangs off data-action and data-form
// attributes, and all text that reaches the DOM goes through textContent.
(function () {
  "use strict";

  var csrfMeta = document.querySelector('meta[name="csrf-token"]');
  var csrf = csrfMeta ? csrfMeta.getAttribute("content") : "";
  var stepLabel = document.body.getAttribute("data-step-label") || "Step %d of %d";

  // ---- helpers ----

  function $(root, sel) { return root.querySelector(sel); }
  function $$(root, sel) { return Array.prototype.slice.call(root.querySelectorAll(sel)); }
  function field(root, name) { return root.querySelector('[data-field="' + name + '"]'); }

  function format(tpl) {
    var args = Array.prototype.slice.call(arguments, 1);
    var i = 0;
    return String(tpl).replace(/%[sd]/g, function () { return i < args.length ? String(args[i++]) : ""; });
  }

  function api(method, url, body) {
    var opts = { method: method, headers: { "Accept": "application/json" }, credentials: "same-origin" };
    if (method !== "GET") {
      opts.headers["X-CSRF-Token"] = csrf;
    }
    if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    return fetch(url, opts).then(function (res) {
      return res.text().then(function (text) {
        var data = null;
        if (text) {
          try { data = JSON.parse(text); } catch (e) { data = null; }
        }
        if (!res.ok) {
          var msg = data && data.error && data.error.message ? data.error.message : res.status + " " + res.statusText;
          var err = new Error(msg);
          err.status = res.status;
          throw err;
        }
        return data || {};
      });
    });
  }

  // inline renders the copy's two marks, `code` and **button names**, as
  // DOM nodes, matching the server's inlineHTML.
  function inline(el, text) {
    el.textContent = "";
    var parts = String(text || "").split("`");
    if (parts.length % 2 === 0) {
      var tail = parts.pop();
      parts[parts.length - 1] += "`" + tail;
    }
    parts.forEach(function (part, i) {
      if (i % 2 === 1) {
        var code = document.createElement("code");
        code.textContent = part;
        el.appendChild(code);
        return;
      }
      var bold = part.split("**");
      if (bold.length % 2 === 0) {
        var t = bold.pop();
        bold[bold.length - 1] += "**" + t;
      }
      bold.forEach(function (b, j) {
        if (j % 2 === 1) {
          var strong = document.createElement("strong");
          strong.textContent = b;
          el.appendChild(strong);
        } else if (b) {
          el.appendChild(document.createTextNode(b));
        }
      });
    });
  }

  function pad(n) { return n < 10 ? "0" + n : String(n); }

  var months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

  function localText(d, mode) {
    var clock = pad(d.getHours()) + ":" + pad(d.getMinutes());
    var now = new Date();
    var sameDay = d.toDateString() === now.toDateString();
    if (mode === "datetime") {
      return d.getDate() + " " + months[d.getMonth()] + " " + clock;
    }
    clock += ":" + pad(d.getSeconds());
    return sameDay ? clock : d.getDate() + " " + months[d.getMonth()] + " " + clock;
  }

  function utcTitle(d) {
    return d.getUTCFullYear() + "-" + pad(d.getUTCMonth() + 1) + "-" + pad(d.getUTCDate()) + " " +
      pad(d.getUTCHours()) + ":" + pad(d.getUTCMinutes()) + ":" + pad(d.getUTCSeconds()) + " UTC";
  }

  // localTimes rewrites server-rendered UTC times into the owner's local
  // time, keeping UTC in the title for hover (PRD 10.5).
  function localTimes(root) {
    $$(root, "time[data-local]").forEach(function (el) {
      var d = new Date(el.getAttribute("datetime"));
      if (!isNaN(d.getTime())) {
        el.textContent = localText(d, el.getAttribute("data-local"));
      }
    });
  }

  function timeEl(iso, mode) {
    var el = document.createElement("time");
    var d = new Date(iso);
    el.setAttribute("datetime", iso);
    el.setAttribute("data-local", mode);
    if (!isNaN(d.getTime())) {
      el.title = utcTitle(d);
      el.textContent = localText(d, mode);
    }
    return el;
  }

  function ago(iso) {
    var s = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 1000));
    if (s < 60) return s + " s ago";
    if (s < 3600) return Math.floor(s / 60) + " min ago";
    if (s < 48 * 3600) return Math.floor(s / 3600) + " h ago";
    return Math.floor(s / 86400) + " days ago";
  }

  function duration(ns) {
    var ms = Math.round((ns || 0) / 1e6);
    if (ms <= 0) return "";
    if (ms < 1000) return ms + " ms";
    if (ms < 10000) return (ms / 1000).toFixed(1) + " s";
    var s = Math.round(ms / 1000);
    if (s < 60) return s + " s";
    return Math.floor(s / 60) + " min " + (s % 60) + " s";
  }

  function setHidden(el, hidden) {
    if (el) el.hidden = !!hidden;
  }

  function note(el, text, isError) {
    if (!el) return;
    el.textContent = text || "";
    el.classList.toggle("is-error", !!isError);
    el.classList.toggle("is-ok", !isError && !!text);
  }

  function lines(value) {
    return String(value || "").split("\n").map(function (s) { return s.trim(); }).filter(Boolean);
  }

  function backoff(attempt) {
    return Math.min(30000, 1000 * Math.pow(2, attempt)) + Math.floor(Math.random() * 500);
  }

  // ---- cards ----

  var tones = ["calm", "neutral", "amber", "red"];

  function fillCard(el, card) {
    el.setAttribute("data-card", card.name);
    el.setAttribute("data-state", card.state);
    el.setAttribute("data-attention", card.attention ? "true" : "false");
    tones.forEach(function (t) { el.classList.remove("tone-" + t); });
    el.classList.add("tone-" + (card.tone || "neutral"));

    var name = field(el, "name");
    if (name) {
      name.textContent = card.name;
      if (name.tagName === "A") name.setAttribute("href", "/sprites/" + encodeURIComponent(card.name));
    }
    var badge = field(el, "badge");
    if (badge) badge.textContent = card.badge;
    var status = field(el, "status");
    if (status && status.textContent !== card.status) status.textContent = card.status;
    var jev = field(el, "jev");
    if (jev) {
      jev.textContent = card.jev || "";
      setHidden(jev, !card.jev);
    }
    $$(el, '[data-action="step-in-now"]').forEach(function (b) {
      b.setAttribute("data-name", card.name);
      setHidden(b, !card.can_step_in);
    });
    $$(el, '[data-action="keep-waiting"]').forEach(function (b) {
      b.setAttribute("data-name", card.name);
      setHidden(b, !card.can_keep_waiting);
    });
    var incident = field(el, "incident");
    if (incident) {
      if (card.incident_id) incident.setAttribute("href", "/incidents/" + card.incident_id);
      setHidden(incident, !card.incident_id);
    }
    setHidden(field(el, "flystatus"), card.state !== "platform_trouble");
    if (card.state !== "stepping_in") setHidden(field(el, "progress"), true);

    var foot = field(el, "footer");
    if (foot) {
      foot.textContent = "";
      (card.footer || []).forEach(function (line) {
        var li = document.createElement("li");
        li.textContent = line;
        foot.appendChild(li);
      });
    }
  }

  // ---- step-in ----

  function stepProgress(st) {
    var n = 0;
    var steps = st.steps || [];
    for (var i = 0; i < steps.length; i++) {
      if (steps[i].status === "doing" || steps[i].status === "failed") { n = i + 1; break; }
      if (steps[i].status === "done") n = i + 1;
    }
    return { n: n, of: steps.length, current: steps[Math.max(0, n - 1)] };
  }

  function fillStepIn(section, st) {
    section.setAttribute("data-outcome", st.failed ? "failed" : st.done ? "done" : "running");
    var p = stepProgress(st);
    var count = field(section, "count");
    if (count) count.textContent = format(stepLabel, p.n, p.of);

    var list = field(section, "steps");
    if (list) {
      list.textContent = "";
      (st.steps || []).forEach(function (step) {
        var li = document.createElement("li");
        li.className = "step";
        li.setAttribute("data-status", step.status);
        var state = document.createElement("span");
        state.className = "step-state";
        state.textContent = step.status;
        var text = document.createElement("span");
        text.className = "step-text";
        text.textContent = step.text;
        if (step.detail) {
          var detail = document.createElement("span");
          detail.className = "step-detail";
          detail.textContent = step.detail;
          text.appendChild(detail);
        }
        var dur = document.createElement("span");
        dur.className = "step-dur";
        dur.textContent = duration(step.duration);
        li.appendChild(state);
        li.appendChild(text);
        li.appendChild(dur);
        list.appendChild(li);
      });
    }

    var message = field(section, "message");
    if (message) {
      message.textContent = "";
      if (st.message) {
        var mp = document.createElement("p");
        inline(mp, st.message);
        message.appendChild(mp);
      }
    }
    var success = field(section, "success");
    if (success) {
      setHidden(success, !st.done || st.failed);
      var consoleEl = field(success, "console");
      if (consoleEl) consoleEl.textContent = st.console || "";
      var resume = field(success, "resume");
      if (resume) inline(resume, st.resume || "");
      var urlWrap = field(success, "newurl-wrap");
      var url = field(success, "newurl");
      if (url && st.new_url) {
        url.textContent = st.new_url;
        url.setAttribute("href", st.new_url);
      }
      setHidden(urlWrap, !st.new_url);
    }
  }

  // The board shows a step-in's progress on the frozen Sprite's card, so a
  // glance says how far the move has got.
  function stepInOnCard(card, st) {
    var progress = field(card, "progress");
    if (!progress) return;
    var p = stepProgress(st);
    if (st.done || st.failed) {
      progress.textContent = st.message || "";
    } else {
      progress.textContent = format(stepLabel, p.n, p.of) + (p.current ? ": " + p.current.text : "");
    }
    setHidden(progress, !progress.textContent);
  }

  // ---- live updates ----

  // connect keeps an SSE stream open, reconnecting with backoff. onReopen
  // runs after a reconnect, when updates may have been missed.
  function connect(url, onUpdate, onReopen) {
    var attempt = 0;
    var opened = false;
    var source = null;
    function open() {
      source = new EventSource(url);
      source.addEventListener("open", function () {
        attempt = 0;
        if (opened && onReopen) onReopen();
        opened = true;
      });
      source.addEventListener("update", function (ev) {
        var u;
        try { u = JSON.parse(ev.data); } catch (e) { return; }
        onUpdate(u);
      });
      source.addEventListener("error", function () {
        source.close();
        setTimeout(open, backoff(attempt++));
      });
    }
    open();
    window.addEventListener("pagehide", function () { if (source) source.close(); });
  }

  function cardIndex(container) {
    var map = {};
    $$(container, "[data-card]").forEach(function (el) { map[el.getAttribute("data-card")] = el; });
    return map;
  }

  // reorder keeps attention cards first and otherwise leaves cards where
  // they are, the same stable order the server renders.
  function reorder(container) {
    var cards = $$(container, ":scope > [data-card]");
    var first = cards.filter(function (c) { return c.getAttribute("data-attention") === "true"; });
    var rest = cards.filter(function (c) { return c.getAttribute("data-attention") !== "true"; });
    var wanted = first.concat(rest);
    var same = wanted.every(function (c, i) { return cards[i] === c; });
    if (same) return;
    wanted.forEach(function (c) { container.appendChild(c); });
  }

  function initBoard(board) {
    var container = field(board, "cards");
    var tpl = field(board, "card-template");
    var hero = field(board, "hero");
    var head = field(board, "head");
    var empty = field(board, "empty");
    var loading = field(board, "loading");
    var error = field(board, "error");

    function syncChrome() {
      var hasCards = !!container.querySelector("[data-card]");
      if (hero) setHidden(hero, hasCards);
      if (head && hero) setHidden(head, !hasCards);
      if (empty) setHidden(empty, hasCards);
    }

    function upsert(card) {
      var el = cardIndex(container)[card.name];
      if (!el) {
        if (!tpl) return;
        el = tpl.content.firstElementChild.cloneNode(true);
        container.appendChild(el);
      }
      fillCard(el, card);
    }

    function replaceAll(cards) {
      var keep = {};
      (cards || []).forEach(function (c) { keep[c.name] = true; upsert(c); });
      $$(container, "[data-card]").forEach(function (el) {
        if (!keep[el.getAttribute("data-card")]) el.remove();
      });
      reorder(container);
      syncChrome();
    }

    function apply(u) {
      if (u.board) {
        replaceAll(u.board.cards);
        if (error && !board.hasAttribute("data-readonly")) {
          error.textContent = u.board.error || "";
          setHidden(error, !u.board.error);
        }
        setHidden(loading, true);
      }
      if (u.card) {
        upsert(u.card);
        reorder(container);
        syncChrome();
        setHidden(loading, true);
      }
      if (u.step_in) {
        var el = cardIndex(container)[u.step_in.old];
        if (el) stepInOnCard(el, u.step_in);
      }
    }

    // A board that loaded slowly or hit an error fills itself in from the
    // API, retrying with backoff until the keeper answers.
    function refresh(attempt) {
      api("GET", "/api/v1/sprites").then(function (b) {
        apply({ board: b });
        board.removeAttribute("data-loading");
        board.removeAttribute("data-retry");
      }).catch(function (err) {
        if (err.status === 401) return;
        if (error && err.message && board.hasAttribute("data-retry")) {
          error.textContent = err.message;
          setHidden(error, false);
        }
        setTimeout(function () { refresh(attempt + 1); }, backoff(attempt));
      });
    }

    var readOnly = board.hasAttribute("data-readonly");
    if (!readOnly && (board.hasAttribute("data-loading") || board.hasAttribute("data-retry"))) {
      refresh(0);
    }
    connect(board.getAttribute("data-events"), apply, readOnly ? null : function () { refresh(0); });
  }

  var reloadedFor = {};

  // rememberReload reports whether this page hasn't already reloaded for a
  // step-in, so a keeper that doesn't list it can't cause a reload loop.
  function rememberReload(id) {
    var key = "understudy-reload-" + id;
    try {
      if (window.sessionStorage.getItem(key)) return false;
      window.sessionStorage.setItem(key, "1");
    } catch (e) {
      return false;
    }
    return true;
  }

  // timelineItem matches the server's timeline markup: local time, with
  // UTC in the title.
  function timelineItem(entry) {
    var li = document.createElement("li");
    var t = document.createElement("span");
    t.className = "tl-time";
    t.appendChild(timeEl(entry.at, "time"));
    var p = document.createElement("span");
    p.className = "tl-text";
    p.textContent = entry.plain;
    li.appendChild(t);
    li.appendChild(p);
    return li;
  }

  function initDetail(detail) {
    var name = detail.getAttribute("data-detail");
    var head = $(detail, "[data-card]");
    var timeline = field(detail, "timeline");
    var timelineEmpty = field(detail, "timeline-empty");

    connect(detail.getAttribute("data-events"), function (u) {
      if (u.card && u.card.name === name && head) fillCard(head, u.card);
      if (u.timeline && u.sprite === name && timeline) {
        timeline.insertBefore(timelineItem(u.timeline), timeline.firstChild);
        setHidden(timelineEmpty, true);
      }
      if (u.step_in && u.step_in.old === name) {
        var section = $(document, '[data-stepin="' + u.step_in.id + '"]');
        if (section) {
          fillStepIn(section, u.step_in);
        } else if (!reloadedFor[u.step_in.id]) {
          // A step-in started after the page loaded: reload once to show it.
          reloadedFor[u.step_in.id] = true;
          if (rememberReload(u.step_in.id)) window.location.reload();
        }
      }
    });
  }

  function initIncident(incident) {
    var section = $(incident, "[data-stepin]");
    if (!section) return;
    var id = section.getAttribute("data-stepin");
    connect(incident.getAttribute("data-events"), function (u) {
      if (u.step_in && String(u.step_in.id) === id) fillStepIn(section, u.step_in);
    });
  }

  // ---- dialogs ----

  function openDialog(dialog) {
    var err = field(dialog, "error");
    if (err) { err.textContent = ""; err.hidden = true; }
    if (typeof dialog.showModal === "function") dialog.showModal();
    else dialog.setAttribute("open", "");
  }

  function closeDialog(dialog) {
    if (typeof dialog.close === "function") dialog.close();
    else dialog.removeAttribute("open");
  }

  function dialogError(dialog, message) {
    var err = field(dialog, "error");
    if (!err) return;
    err.textContent = message;
    err.hidden = false;
  }

  // ---- watch picker ----

  function openPicker() {
    var dialog = document.getElementById("watch-dialog");
    if (!dialog) return;
    var form = $(dialog, "form");
    var loading = field(dialog, "loading");
    var empty = field(dialog, "empty");
    var wrap = field(dialog, "list-wrap");
    var list = field(dialog, "list");
    var options = field(dialog, "options");
    var submit = field(dialog, "submit");
    var rowTpl = field(dialog, "row-template");

    form.reset();
    list.textContent = "";
    setHidden(loading, false);
    setHidden(empty, true);
    setHidden(wrap, true);
    setHidden(options, true);
    submit.disabled = true;
    submit.textContent = dialog.getAttribute("data-choose");
    openDialog(dialog);

    api("GET", "/api/v1/org-sprites").then(function (data) {
      var sprites = data.sprites || [];
      setHidden(loading, true);
      if (!sprites.length) {
        setHidden(empty, false);
        return;
      }
      sprites.forEach(function (sp) {
        var row = rowTpl.content.firstElementChild.cloneNode(true);
        var input = $(row, "input");
        input.value = sp.name;
        $(row, ".picker-name").textContent = sp.name;
        var meta = [sp.status];
        if (sp.labels && sp.labels.length) meta.push(sp.labels.join(", "));
        if (sp.created_at) meta.push(format(dialog.getAttribute("data-created"), ago(sp.created_at)));
        $(row, ".picker-meta").textContent = meta.filter(Boolean).join(" · ");
        list.appendChild(row);
      });
      setHidden(wrap, false);
      setHidden(options, false);
      var first = $(list, "input");
      if (first) first.focus();
    }).catch(function (err) {
      setHidden(loading, true);
      dialogError(dialog, err.message);
    });

    list.onchange = function (ev) {
      if (ev.target && ev.target.name === "name") {
        submit.disabled = false;
        submit.textContent = format(dialog.getAttribute("data-watch-label"), ev.target.value);
      }
    };
  }

  function submitWatch(form) {
    var dialog = form.closest("dialog");
    var data = new FormData(form);
    var name = data.get("name");
    if (!name) return;
    var body = {
      name: String(name),
      save_interval_s: parseInt(data.get("save_interval_s"), 10) || 30,
      auto_step_in: data.get("auto_step_in") !== "false",
      skip_paths: lines(data.get("skip_paths")),
      rehearse: String(data.get("rehearse") || "daily_if_used")
    };
    var submit = field(form, "submit");
    submit.disabled = true;
    api("POST", "/api/v1/sprites", body).then(function () {
      window.location.assign("/sprites/" + encodeURIComponent(body.name));
    }).catch(function (err) {
      submit.disabled = false;
      dialogError(dialog, err.message);
    });
  }

  // ---- actions ----

  function cardNote(button, text, isError) {
    var holder = button.closest(".card-actions");
    note(holder ? field(holder, "note") : null, text, isError);
  }

  function stepInNow(name) {
    return api("POST", "/api/v1/sprites/" + encodeURIComponent(name) + "/step-in", { confirm: name }).then(function () {
      window.location.assign("/sprites/" + encodeURIComponent(name));
    });
  }

  function reportMarkdown() {
    var src = document.querySelector('[data-field="markdown"]');
    return src ? src.textContent : "";
  }

  function copyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      return navigator.clipboard.writeText(text);
    }
    return new Promise(function (resolve, reject) {
      var ta = document.createElement("textarea");
      ta.value = text;
      ta.setAttribute("readonly", "");
      ta.className = "offscreen";
      document.body.appendChild(ta);
      ta.select();
      var ok = document.execCommand("copy");
      ta.remove();
      if (ok) resolve(); else reject(new Error("Copy failed. Select the report and copy it yourself."));
    });
  }

  function formResult(form, text, isError) {
    note(field(form, "result"), text, isError);
  }

  var actions = {
    "logout": function () {
      api("POST", "/auth/logout").then(function () {
        window.location.assign("/");
      }).catch(function () {
        window.location.assign("/");
      });
    },
    "watch-open": openPicker,
    "dialog-close": function (button) {
      var dialog = button.closest("dialog");
      if (dialog) closeDialog(dialog);
    },
    "step-in-now": function (button) {
      var name = button.getAttribute("data-name");
      button.disabled = true;
      stepInNow(name).catch(function (err) {
        button.disabled = false;
        cardNote(button, err.message, true);
      });
    },
    "keep-waiting": function (button) {
      var name = button.getAttribute("data-name");
      button.disabled = true;
      api("POST", "/api/v1/sprites/" + encodeURIComponent(name) + "/keep-waiting").then(function () {
        button.disabled = false;
        button.hidden = true;
      }).catch(function (err) {
        button.disabled = false;
        cardNote(button, err.message, true);
      });
    },
    "step-in-confirm": function () {
      var dialog = document.getElementById("stepin-dialog");
      if (dialog) openDialog(dialog);
    },
    "rehearse": function (button) {
      var name = button.getAttribute("data-name");
      button.disabled = true;
      api("POST", "/api/v1/sprites/" + encodeURIComponent(name) + "/rehearsals").then(function (r) {
        window.location.assign("/rehearsals/" + r.rehearsal_id);
      }).catch(function (err) {
        button.disabled = false;
        cardNote(button, err.message, true);
      });
    },
    "stop-open": function () {
      var dialog = document.getElementById("stop-dialog");
      if (dialog) {
        $(dialog, "form").reset();
        openDialog(dialog);
      }
    },
    "recheck": function (link, ev) {
      var loading = document.querySelector('.setup [data-field="loading"]');
      setHidden(loading, false);
      link.setAttribute("aria-disabled", "true");
      if (ev) ev.preventDefault();
      window.location.assign(link.getAttribute("href"));
    },
    "copy-report": function (button) {
      var result = field(button.parentNode, "result");
      copyText(reportMarkdown()).then(function () {
        note(result, button.getAttribute("data-ok"), false);
      }).catch(function (err) {
        note(result, err.message, true);
      });
    },
    "download-report": function (button) {
      var blob = new Blob([reportMarkdown()], { type: "text/markdown;charset=utf-8" });
      var url = URL.createObjectURL(blob);
      var a = document.createElement("a");
      a.href = url;
      a.download = button.getAttribute("data-filename") || "INCIDENT.md";
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(function () { URL.revokeObjectURL(url); }, 1000);
    },
    "post-open": function (button) {
      var dialog = document.getElementById("post-dialog");
      if (!dialog) return;
      var form = $(dialog, "form");
      var submit = field(form, "submit");
      submit.disabled = true;
      form.removeAttribute("data-token");
      formResult(form, "", false);
      openDialog(dialog);
      // The confirm token is issued when the dialog opens, so a post always
      // needs this second, deliberate click (PRD 18.1). The preview shows
      // the report as the keeper holds it now, the exact text to be posted.
      api("POST", "/api/v1/reports/" + button.getAttribute("data-report") + "/post", {}).then(function (r) {
        var preview = $(form, ".preview");
        if (preview && r.report) preview.textContent = r.report.markdown;
        form.setAttribute("data-token", r.confirm_token);
        submit.disabled = false;
      }).catch(function (err) {
        dialogError(dialog, err.message);
      });
    }
  };

  var forms = {
    "watch": submitWatch,
    "step-in": function (form) {
      var dialog = form.closest("dialog");
      var button = $(form, 'button[type="submit"]');
      button.disabled = true;
      stepInNow(form.getAttribute("data-name")).catch(function (err) {
        button.disabled = false;
        dialogError(dialog, err.message);
      });
    },
    "stop": function (form) {
      var dialog = form.closest("dialog");
      var name = form.getAttribute("data-name");
      var standby = form.getAttribute("data-standby");
      var mismatch = form.getAttribute("data-mismatch");
      var data = new FormData(form);
      var typedStandby = String(data.get("delete_standby_confirm") || "").trim();
      var typedSaves = String(data.get("delete_saves_confirm") || "").trim();
      // Nothing is deleted unless the exact name is typed (F16 AC1).
      if (typedStandby && typedStandby !== standby) { dialogError(dialog, format(mismatch, standby)); return; }
      if (typedSaves && typedSaves !== name) { dialogError(dialog, format(mismatch, name)); return; }
      var body = {};
      if (typedStandby) body.delete_standby_confirm = typedStandby;
      if (typedSaves) body.delete_saves_confirm = typedSaves;
      api("DELETE", "/api/v1/sprites/" + encodeURIComponent(name), body).then(function () {
        window.location.assign("/");
      }).catch(function (err) {
        dialogError(dialog, err.message);
      });
    },
    "sprite-settings": function (form) {
      var data = new FormData(form);
      var body = {
        save_interval_s: parseInt(data.get("save_interval_s"), 10) || 0,
        auto_step_in: data.get("auto_step_in") !== "false",
        skip_paths: lines(data.get("skip_paths")),
        allow_paths: lines(data.get("allow_paths")),
        rehearse: String(data.get("rehearse") || "daily_if_used")
      };
      var result = field(form, "result");
      api("PATCH", "/api/v1/sprites/" + encodeURIComponent(form.getAttribute("data-name")), body).then(function () {
        note(result, result.getAttribute("data-ok"), false);
      }).catch(function (err) {
        note(result, err.message, true);
      });
    },
    "settings": function (form) {
      var data = new FormData(form);
      var body = {
        quiet_from: String(data.get("quiet_from") || ""),
        quiet_to: String(data.get("quiet_to") || ""),
        never_copy_extra: lines(data.get("never_copy_extra")),
        box_root: String(data.get("box_root") || "")
      };
      var interval = parseInt(data.get("default_save_interval_s"), 10);
      if (!isNaN(interval)) body.default_save_interval_s = interval;
      var key = String(data.get("pushover_key") || "").trim();
      if (key) body.pushover_key = key;
      var result = field(form, "result");
      api("PATCH", "/api/v1/settings", body).then(function () {
        note(result, result.getAttribute("data-ok"), false);
        var input = form.querySelector('[name="pushover_key"]');
        if (input) input.value = "";
      }).catch(function (err) {
        note(result, err.message, true);
      });
    },
    "pushover-test": function (form) {
      var key = String(new FormData(form).get("pushover_key") || "").trim();
      var result = field(form, "result");
      var save = key ? api("PATCH", "/api/v1/settings", { pushover_key: key }) : Promise.resolve();
      note(result, "", false);
      save.then(function () {
        return api("POST", "/api/v1/notifications/test");
      }).then(function () {
        note(result, result.getAttribute("data-ok"), false);
        var input = form.querySelector('[name="pushover_key"]');
        if (input) input.value = "";
      }).catch(function (err) {
        // Pushover's own errors, word for word (PRD 10.2).
        note(result, err.message, true);
      });
    },
    "post": function (form) {
      var dialog = form.closest("dialog");
      var submit = field(form, "submit");
      var token = form.getAttribute("data-token");
      if (!token) return;
      submit.disabled = true;
      api("POST", "/api/v1/reports/" + form.getAttribute("data-report") + "/post", { confirm_token: token }).then(function (r) {
        form.removeAttribute("data-token");
        var result = field(form, "result");
        result.textContent = form.getAttribute("data-posted") + " ";
        var a = document.createElement("a");
        a.href = r.url;
        a.textContent = r.url;
        result.appendChild(a);
        var opener = document.querySelector('[data-action="post-open"]');
        if (opener) opener.hidden = true;
      }).catch(function (err) {
        dialogError(dialog, err.message);
      });
    }
  };

  document.addEventListener("click", function (ev) {
    var target = ev.target.closest("[data-action]");
    if (!target || target.disabled) return;
    var fn = actions[target.getAttribute("data-action")];
    if (!fn) return;
    if (target.tagName !== "A") ev.preventDefault();
    fn(target, ev);
  });

  document.addEventListener("submit", function (ev) {
    var form = ev.target.closest("[data-form]");
    if (!form) return;
    var fn = forms[form.getAttribute("data-form")];
    if (!fn) return;
    ev.preventDefault();
    fn(form);
  });

  // ---- landing page ----

  var reducedMotion = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;

  // whenVisible runs fn once, the first time el scrolls into view. Without
  // IntersectionObserver it runs at once, so nothing stays hidden.
  function whenVisible(el, fn, threshold) {
    if (!("IntersectionObserver" in window)) { fn(); return; }
    var io = new IntersectionObserver(function (entries) {
      entries.forEach(function (entry) {
        if (entry.isIntersecting) {
          io.disconnect();
          fn();
        }
      });
    }, { threshold: threshold || 0.25 });
    io.observe(el);
  }

  function initReveals() {
    $$(document, "[data-reveal]").forEach(function (el) {
      whenVisible(el, function () { el.classList.add("is-in"); });
    });
  }

  // initStepper drives "How it works": a click picks a step; while the
  // section is on screen and nobody has clicked, it advances on its own.
  function initStepper(root) {
    var buttons = $$(root, ".l-how-step");
    var details = buttons.map(function (b) { return document.getElementById(b.getAttribute("aria-controls")); });
    var current = 0;
    var timer = null;
    var onScreen = false;

    function show(i) {
      current = i;
      buttons.forEach(function (b, j) { b.setAttribute("aria-pressed", j === i ? "true" : "false"); });
      details.forEach(function (d, j) { if (d) d.classList.toggle("is-active", j === i); });
    }

    function stop() {
      if (timer) clearInterval(timer);
      timer = null;
    }

    buttons.forEach(function (b, i) {
      b.addEventListener("click", function () { stop(); show(i); });
    });
    show(0);
    if (reducedMotion || !("IntersectionObserver" in window)) return;

    var io = new IntersectionObserver(function (entries) {
      onScreen = entries[0].isIntersecting;
      if (onScreen && !timer && !root.hasAttribute("data-touched")) {
        timer = setInterval(function () { show((current + 1) % buttons.length); }, 3200);
      } else if (!onScreen) {
        stop();
      }
    }, { threshold: 0.4 });
    io.observe(root);
    root.addEventListener("click", function () { root.setAttribute("data-touched", ""); });
    root.addEventListener("focusin", function () { root.setAttribute("data-touched", ""); stop(); });
  }

  // initRun replays the first live step-in once, when it scrolls into view.
  // The markup holds the finished state, which is what reduced motion and
  // no-JS visitors see.
  function initRun(card) {
    if (reducedMotion) return;
    var steps = $$(card, ".l-run-steps li");
    var count = $(card, "[data-run-count]");
    var clock = $(card, "[data-run-clock]");
    var total = steps.length;
    var seconds = 99;
    var label = stepLabel;

    function paint(done, doing) {
      steps.forEach(function (li, i) {
        li.setAttribute("data-status", i < done ? "done" : i === doing ? "doing" : "waiting");
      });
      count.textContent = format(label, Math.min(done + 1, total), total);
    }

    whenVisible(card, function () {
      var started = performance.now();
      var perStep = 420;
      card.classList.add("is-running");
      paint(0, 0);
      clock.textContent = "0 s";
      (function tick() {
        var elapsed = performance.now() - started;
        var done = Math.min(total, Math.floor(elapsed / perStep));
        clock.textContent = Math.round(seconds * done / total) + " s";
        if (done >= total) {
          paint(total, -1);
          count.textContent = format(label, total, total);
          clock.textContent = seconds + " s";
          card.classList.remove("is-running");
          return;
        }
        paint(done, done);
        requestAnimationFrame(tick);
      })();
    }, 0.45);
  }

  // ---- page start ----

  function start() {
    document.documentElement.classList.add("js");
    initReveals();
    var stepper = document.querySelector("[data-stepper]");
    if (stepper) initStepper(stepper);
    var run = document.querySelector("[data-run]");
    if (run) initRun(run);
    localTimes(document);
    var board = document.querySelector("[data-board]");
    if (board) initBoard(board);
    var detail = document.querySelector("[data-detail]");
    if (detail) initDetail(detail);
    var incident = document.querySelector("[data-incident]");
    if (incident) initIncident(incident);

    var reload = document.querySelector("[data-reload-ms], [data-refresh-ms]");
    if (reload) {
      var ms = parseInt(reload.getAttribute("data-reload-ms") || reload.getAttribute("data-refresh-ms"), 10);
      if (ms > 0) setTimeout(function () { window.location.reload(); }, ms);
    }
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", start);
  else start();
})();
