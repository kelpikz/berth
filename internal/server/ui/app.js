(() => {
  let state = null;
  let activeStream = null;
  let currentDrawerID = null;
  let drawerLogLines = [];

  // Directory explorer state
  let explorerOpen = false;
  let explorerData = null;
  let explorerIndex = 0;
  let explorerFetchTimer = null;
  let explorerReqSeq = 0;

  // Project form modal state
  let projectModalOpen = false;
  let editingAppID = null; // null => creating new

  // The open env window, or null. It never holds the text itself.
  let env = null; // { cfg, revision, exists, saved, saving }

  const $ = (id) => document.getElementById(id);

  function el(tag, attrs = {}, ...children) {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (v === undefined || v === null) continue;
      if (k === "className") node.className = v;
      else if (k.startsWith("on") && typeof v === "function") node.addEventListener(k.slice(2).toLowerCase(), v);
      else node.setAttribute(k, String(v));
    }
    for (const ch of children) {
      if (ch === undefined || ch === null || ch === false) continue;
      node.appendChild(typeof ch === "string" ? document.createTextNode(ch) : ch);
    }
    return node;
  }

  function showToast(msg) {
    const t = $("toast");
    t.textContent = msg;
    t.classList.remove("hidden");
    clearTimeout(showToast._timer);
    showToast._timer = setTimeout(() => t.classList.add("hidden"), 3500);
  }

  function formatRelTime(iso) {
    if (!iso || iso.startsWith("0001-")) return "never";
    const diffSec = Math.max(0, Math.floor((Date.now() - new Date(iso).getTime()) / 1000));
    if (diffSec < 10) return "just now";
    if (diffSec < 60) return `${diffSec}s ago`;
    if (diffSec < 3600) return `${Math.floor(diffSec / 60)}m ago`;
    if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}h ago`;
    return `${Math.floor(diffSec / 86400)}d ago`;
  }

  function formatDuration(ms) {
    if (!ms || ms < 0) return "—";
    if (ms < 1000) return `${ms}ms`;
    return `${(ms / 1000).toFixed(1)}s`;
  }

  async function apiGet(url) {
    const res = await fetch(url, { cache: "no-store" });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  async function apiMutate(method, url, body) {
    const opts = {
      method,
      headers: { "X-Berth-Action": "1" },
      cache: "no-store",
    };
    if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    const res = await fetch(url, opts);
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  // A small coloured dot and a word. Colour is used only for status.
  function status(cls, text) {
    return el("span", { className: `status status-${cls}` }, el("span", { className: "dot" }), text);
  }

  function statTile(label, value, sub, percent, warn) {
    const tile = el("div", { className: warn ? "stat warn" : "stat" },
      el("div", { className: "stat-label" }, label),
      el("div", { className: "stat-value" }, value, sub ? el("span", { className: "dim" }, sub) : null),
    );
    if (typeof percent === "number" && isFinite(percent)) {
      const fill = el("span");
      fill.style.width = `${Math.min(100, Math.max(0, percent))}%`;
      tile.appendChild(el("div", { className: "meter" }, fill));
    }
    return tile;
  }

  function renderTelemetry(sys) {
    const wrap = $("telemetry");
    wrap.replaceChildren();
    if (!sys) return;

    if (sys.memory && sys.memory.available) {
      const m = sys.memory;
      wrap.appendChild(statTile("Memory", `${m.mem_used_mb}`, ` / ${m.mem_total_mb} MB`, (m.mem_used_mb / m.mem_total_mb) * 100, false));
      const swapWarn = m.mem_total_mb <= 1536 && m.swap_total_mb === 0;
      wrap.appendChild(swapWarn
        ? statTile("Swap", "None", " configured", undefined, true)
        : statTile("Swap", `${m.swap_used_mb}`, ` / ${m.swap_total_mb} MB`, m.swap_total_mb ? (m.swap_used_mb / m.swap_total_mb) * 100 : 0, false));
    }
    if (sys.disk && sys.disk.available) {
      const diskWarn = sys.disk.used_percent >= 85;
      wrap.appendChild(statTile("Disk", `${sys.disk.free_gb}`, " GB free", sys.disk.used_percent, diskWarn));
    }
    if (Array.isArray(sys.docker)) {
      const img = sys.docker.find((d) => d.type === "Images");
      const cache = sys.docker.find((d) => d.type === "Build Cache");
      if (img) wrap.appendChild(statTile("Images", img.size, "", undefined, false));
      if (cache) wrap.appendChild(statTile("Build cache", cache.size, "", undefined, false));
    }
    wrap.classList.toggle("hidden", wrap.childElementCount === 0);
  }

  function renderBanners(st) {
    const wrap = $("banners");
    wrap.replaceChildren();

    if (st.sysinfo && st.sysinfo.low_memory_warn) {
      wrap.appendChild(el("div", { className: "banner" },
        el("div", { className: "banner-text" }, status("warn", st.sysinfo.low_memory_warn))));
    }

    if (st.active_deploy) {
      const d = st.active_deploy;
      wrap.appendChild(el("div", { className: "banner" },
        el("div", { className: "banner-text" },
          status("run", el("span", {}, "Deploying ", el("strong", {}, d.app_name))),
          el("span", { className: "mono dim" }, d.id)),
        el("button", {
          className: "btn",
          type: "button",
          onClick: () => openDeployDrawer(d.id, d.app_name),
        }, "View live logs")));
    }
  }

  const HEALTH = {
    healthy: { cls: "ok", label: "Healthy" },
    degraded: { cls: "warn", label: "Degraded" },
    down: { cls: "bad", label: "Down" },
  };

  function healthBadge(overall) {
    const h = HEALTH[overall] || { cls: "idle", label: "Checking" };
    return status(h.cls, h.label);
  }

  function syncLine(sync) {
    const s = sync || {};
    const n = (k, word) => `${k} ${word}${k === 1 ? "" : "s"}`;
    switch (s.state) {
      case "in_sync": return status("ok", `Up to date with origin/${s.target_branch || "main"}`);
      case "behind": return status("new", `${n(s.behind, "new commit")} ready to publish`);
      case "ahead": return status("warn", `${n(s.ahead, "local commit")} not on origin`);
      case "diverged": return status("warn", "Local branch diverged from origin");
      case "dirty": return status("warn", "Uncommitted changes on server");
      case "branch_mismatch": return status("warn", `On ${s.current_branch || "?"}, expected ${s.target_branch || "?"}`);
      case undefined: case "": return status("idle", "Checking repository…");
      default: return status("bad", "Could not check repository");
    }
  }

  function commitLine(sha, subject, title) {
    return el("div", { className: "commit" },
      el("span", { className: "sha" }, sha),
      el("span", { className: "subject", title: title || subject }, subject));
  }

  function checkRow(cls, label, right, title) {
    return el("li", {},
      el("span", { className: `status status-${cls}` }, el("span", { className: "dot" }), el("span", { className: "check-name" }, label)),
      el("span", { className: "check-state", title: title || "" }, right));
  }

  function renderApps(st) {
    const list = $("apps-grid");
    list.replaceChildren();
    const apps = st.apps || [];
    const busy = Boolean(st.active_deploy);
    $("apps-count").textContent = apps.length ? String(apps.length) : "";

    if (apps.length === 0) {
      list.appendChild(el("div", { className: "empty-projects" },
        el("p", {}, "No projects yet."),
        el("p", { className: "dim" }, "Pick a folder on the server to add a static site or a Docker Compose stack. Berth finds the Git branch and Compose services for you."),
        el("button", {
          className: "btn btn-primary",
          type: "button",
          onClick: () => openExplorer("~/"),
        }, "Browse folders"),
      ));
      return;
    }

    for (const item of apps) {
      const cfg = item.config;
      const sync = item.sync || {};
      const health = item.health || {};
      const isBehind = sync.state === "behind" && sync.behind > 0;
      const blockedByGit = ["dirty", "branch_mismatch", "diverged"].includes(sync.state);
      const isDeploying = busy && st.active_deploy.app_id === cfg.id;

      const app = el("article", { className: "app" });
      app.appendChild(el("header", { className: "app-head" },
        el("div", { className: "app-title" },
          el("h3", {}, cfg.name),
          el("span", { className: "muted" }, cfg.type === "compose" ? "Compose" : "Static", " · ", el("span", { className: "mono" }, cfg.branch)),
        ),
        healthBadge(health.overall),
      ));

      // Label column on the left, values on the right.
      const info = el("div", { className: "info" });
      const row = (label, ...value) => info.append(
        el("div", { className: "info-k" }, label),
        el("div", { className: "info-v" }, ...value));

      const live = item.live_commit;
      const local = sync.local_commit;
      if (live) {
        const value = [commitLine(live.short_sha, live.subject)];
        if (local && local.sha !== live.sha) {
          value.push(status("warn", `Not running yet: ${local.short_sha} ${local.subject}`));
        }
        row("Live", ...value);
      } else if (local) {
        // The running version is unknown, so this is only the code in the folder.
        row("Code", commitLine(local.short_sha, local.subject));
      } else {
        row("Path", el("div", { className: "commit" }, el("span", { className: "subject mono", title: cfg.path }, cfg.path)));
      }

      const repo = [syncLine(sync)];
      if (Array.isArray(sync.pending_commits) && sync.pending_commits.length > 0) {
        const commits = el("div", { className: "commits" });
        for (const c of sync.pending_commits.slice(0, 5)) {
          commits.appendChild(commitLine(c.short_sha, c.subject, `${c.subject} — ${c.author}`));
        }
        if (sync.behind > 5) {
          commits.appendChild(el("div", { className: "more" }, `+ ${sync.behind - 5} more`));
        }
        repo.push(commits);
      }
      if (sync.error) repo.push(el("div", { className: "error-note" }, sync.error));
      row("Repo", ...repo);

      const checks = el("ul", { className: "checks" });
      if (cfg.type === "compose") {
        if (health.container_error) {
          checks.appendChild(checkRow("bad", "Docker", "check failed", health.container_error));
        } else if (Array.isArray(health.containers) && health.containers.length > 0) {
          for (const c of health.containers) {
            const running = (c.state || "").toLowerCase() === "running";
            const unhealthy = (c.health || "").toLowerCase() === "unhealthy";
            const cls = running && !unhealthy ? "ok" : running ? "warn" : "bad";
            const label = c.health ? `${c.state} · ${c.health}` : c.state;
            checks.appendChild(checkRow(cls, c.service || c.name, label, c.status));
          }
        } else {
          checks.appendChild(checkRow("bad", "Container", "not found"));
        }
      }
      for (const h of health.http || []) {
        const hostLabel = h.url.replace(/^https?:\/\//, "");
        const right = h.ok ? `${h.status_code} · ${h.latency_ms}ms` : (h.status_code ? `${h.status_code}` : "unreachable");
        checks.appendChild(checkRow(
          h.ok ? "ok" : "bad",
          el("a", { href: h.url, target: "_blank", rel: "noopener noreferrer", title: h.error || h.url }, hostLabel),
          right,
          h.error,
        ));
      }
      if (checks.childElementCount === 0) {
        checks.appendChild(el("li", { className: "checks-empty dim" }, "No health checks. Add URLs in Edit."));
      }
      row("Checks", checks);
      row("Timeout", `${item.deploy_timeout_minutes} min`);

      const btnLabel = isDeploying
        ? "Deploying…"
        : isBehind ? `Publish ${sync.behind} update${sync.behind === 1 ? "" : "s"}` : "Redeploy";
      const deployBtn = el("button", {
        className: isBehind ? "btn btn-primary" : "btn",
        type: "button",
        disabled: busy || blockedByGit ? "disabled" : null,
        title: blockedByGit ? `Resolve ${sync.state.replace("_", " ")} on server first` : "",
        onClick: () => triggerDeploy(cfg),
      }, btnLabel);
      const checkBtn = el("button", {
        className: "btn",
        type: "button",
        title: "Check for new commits",
        onClick: () => triggerSync(cfg.id),
      }, "Check");
      const editBtn = el("button", {
        className: "btn",
        type: "button",
        title: "Edit project settings",
        onClick: () => openEditProject(cfg),
      }, "Edit");
      const envBtn = cfg.type === "compose" && el("button", {
        className: "btn",
        type: "button",
        title: "Edit env variables",
        onClick: () => openEnv(cfg),
      }, "Env");
      row("", el("div", { className: "app-actions" }, deployBtn, checkBtn, editBtn, envBtn));

      app.appendChild(info);
      list.appendChild(app);
    }
  }

  function renderHistory(st) {
    const body = $("history-body");
    body.replaceChildren();

    const meta = $("cleanup-meta");
    if (st.last_cleanup) {
      meta.textContent = `Last prune ${formatRelTime(st.last_cleanup.ran_at)} · ${st.last_cleanup.summary || (st.last_cleanup.success ? "ok" : "failed")}`;
    } else if (st.cleanup_config && st.cleanup_config.after_deploy) {
      meta.textContent = `Auto-prune on · keeps ${st.cleanup_config.builder_keep_storage} build cache`;
    } else {
      meta.textContent = "";
    }

    const rows = st.history || [];
    if (rows.length === 0) {
      body.appendChild(el("tr", {}, el("td", { colspan: "6", className: "empty" }, "No deploys yet. Publish a service to see it here.")));
      return;
    }

    for (const r of rows.slice(0, 20)) {
      const revCell = el("td", { className: "mono" });
      if (r.old_sha && r.new_sha && r.old_sha !== r.new_sha) {
        revCell.append(el("span", { className: "dim" }, r.old_sha), el("span", { className: "dim arrow" }, "→"), r.new_sha);
      } else {
        revCell.append(r.new_sha || r.old_sha || "—");
      }
      const statusCls = r.status === "succeeded" ? "ok" : r.status === "running" ? "run" : "bad";
      body.appendChild(el("tr", {},
        el("td", {}, r.app_name),
        revCell,
        el("td", {}, status(statusCls, r.status)),
        el("td", { className: "dim" }, r.status === "running" ? "…" : formatDuration(r.duration_ms)),
        el("td", { className: "dim", title: r.started_at }, formatRelTime(r.started_at)),
        el("td", { className: "actions-cell" }, el("button", {
          className: "btn-link",
          type: "button",
          onClick: () => openDeployDrawer(r.id, r.app_name),
        }, "Logs")),
      ));
    }
  }

  function render() {
    if (!state) return;
    $("last-updated").textContent = `Updated ${formatRelTime(state.server_time)}`;
    renderTelemetry(state.sysinfo);
    renderBanners(state);
    renderApps(state);
    renderHistory(state);
  }

  async function loadState() {
    try {
      state = await apiGet("/api/state");
      render();
    } catch (err) {
      showToast(`Refresh failed: ${err.message}`);
    }
  }

  async function triggerSync(appID) {
    const btn = $("btn-sync-all");
    btn.disabled = true;
    try {
      const url = appID ? `/api/sync?app=${encodeURIComponent(appID)}` : "/api/sync";
      state = await apiMutate("POST", url);
      render();
      showToast(appID ? `Checked ${appID}` : "Checked all repositories");
    } catch (err) {
      showToast(`Sync error: ${err.message}`);
    } finally {
      btn.disabled = false;
    }
  }

  async function triggerDeploy(cfg) {
    try {
      const summary = await apiMutate("POST", `/api/apps/${encodeURIComponent(cfg.id)}/deploy`);
      showToast(`Deploying ${cfg.name}…`);
      openDeployDrawer(summary.id, cfg.name);
      loadState();
    } catch (err) {
      showToast(`Deploy blocked: ${err.message}`);
    }
  }

  async function triggerCleanup() {
    const btn = $("btn-cleanup");
    btn.disabled = true;
    try {
      const data = await apiMutate("POST", "/api/cleanup");
      if (data.state) {
        state = data.state;
        render();
      }
      const res = data.result || {};
      showToast(res.success ? `Cleanup done: ${res.summary}` : `Cleanup error: ${res.error}`);
    } catch (err) {
      showToast(`Cleanup failed: ${err.message}`);
    } finally {
      btn.disabled = false;
    }
  }

  // --- Server Directory Explorer (Command-palette modal) ---

  function closeAllModals() {
    if (!closeEnv()) return;
    explorerOpen = false;
    projectModalOpen = false;
    $("explorer-modal").classList.add("hidden");
    $("project-modal").classList.add("hidden");
    $("modal-backdrop").classList.add("hidden");
  }

  function openExplorer(initialPath) {
    projectModalOpen = false;
    $("project-modal").classList.add("hidden");
    explorerOpen = true;
    $("modal-backdrop").classList.remove("hidden");
    $("explorer-modal").classList.remove("hidden");
    const target = initialPath || (explorerData ? explorerData.display_path : "~/");
    $("exp-path").value = target;
    fetchExplorerDir(target, true);
    setTimeout(() => {
      const inp = $("exp-path");
      inp.focus();
      inp.setSelectionRange(inp.value.length, inp.value.length);
    }, 0);
  }

  async function fetchExplorerDir(rawPath, syncInputValue) {
    const seq = ++explorerReqSeq;
    const hidden = $("exp-hidden").checked ? "1" : "0";
    try {
      const data = await apiGet(`/api/fs/list?path=${encodeURIComponent(rawPath)}&hidden=${hidden}`);
      if (seq !== explorerReqSeq) return;
      explorerData = data;
      explorerIndex = 0;
      $("exp-error").classList.add("hidden");
      if (syncInputValue) {
        const display = data.filter ? `${data.display_path}${data.filter}` : data.display_path;
        $("exp-path").value = display;
      }
      renderExplorerList();
    } catch (err) {
      if (seq !== explorerReqSeq) return;
      const errEl = $("exp-error");
      errEl.textContent = err.message;
      errEl.classList.remove("hidden");
    }
  }

  function renderExplorerList() {
    const list = $("exp-list");
    list.replaceChildren();
    const badge = $("exp-current-badge");
    badge.textContent = "";

    if (!explorerData) return;

    if (explorerData.is_git || explorerData.has_compose) {
      const tags = [];
      if (explorerData.is_git) tags.push("git");
      if (explorerData.has_compose) tags.push("compose");
      badge.textContent = `This folder: ${tags.join(" · ")} · Ctrl+Enter adds it`;
    }

    const entries = explorerData.entries || [];
    if (entries.length === 0) {
      list.appendChild(el("div", { className: "empty" },
        explorerData.is_git
          ? "No subdirectories — press Ctrl+Enter or click Add to select this repo."
          : "No subdirectories found here."));
      return;
    }

    if (explorerIndex >= entries.length) explorerIndex = entries.length - 1;
    if (explorerIndex < 0) explorerIndex = 0;

    entries.forEach((entry, idx) => {
      const isActive = idx === explorerIndex;
      const tags = [];
      if (entry.is_git) tags.push("git");
      if (entry.has_compose) tags.push("compose");
      const right = el("span", { className: "exp-row-right" },
        tags.length ? el("span", { className: "muted" }, tags.join(" · ")) : null);
      right.appendChild(el("button", {
        className: "btn btn-sm btn-primary exp-pick-btn",
        type: "button",
        title: `Add ${entry.name}`,
        onClick: (e) => {
          e.stopPropagation();
          selectExplorerPath(entry.path);
        },
      }, "Add"));

      const row = el("div", {
        className: isActive ? "exp-row active" : "exp-row",
        role: "option",
        "aria-selected": isActive ? "true" : "false",
        onMouseEnter: () => {
          if (explorerIndex !== idx) {
            explorerIndex = idx;
            updateExplorerHighlight();
          }
        },
        onClick: () => {
          // Clicking opens the directory; the inline Add button or Ctrl+Enter selects it.
          fetchExplorerDir(entry.path, true);
          $("exp-path").focus();
        },
      },
        el("span", { className: "exp-name" }, entry.name),
        right,
      );
      list.appendChild(row);
    });
    scrollActiveExplorerRow();
  }

  function updateExplorerHighlight() {
    const rows = $("exp-list").querySelectorAll(".exp-row");
    rows.forEach((row, i) => {
      const active = i === explorerIndex;
      row.classList.toggle("active", active);
      row.setAttribute("aria-selected", active ? "true" : "false");
    });
    scrollActiveExplorerRow();
  }

  function scrollActiveExplorerRow() {
    const active = $("exp-list").querySelector(".exp-row.active");
    if (active) active.scrollIntoView({ block: "nearest" });
  }

  function explorerGoUp() {
    if (!explorerData || !explorerData.parent) return;
    fetchExplorerDir(explorerData.parent, true);
    $("exp-path").focus();
  }

  function resolveExplorerAddTarget() {
    if (!explorerData) return $("exp-path").value.trim();
    const entries = explorerData.entries || [];
    // If the currently opened folder is itself a git/compose project and user isn't filtering a subfolder, add it directly.
    if ((explorerData.is_git || explorerData.has_compose) && !explorerData.filter) {
      return explorerData.path;
    }
    if (entries.length > 0 && entries[explorerIndex]) {
      return entries[explorerIndex].path;
    }
    return explorerData.path;
  }

  async function selectExplorerPath(chosenPath) {
    if (!chosenPath) return;
    try {
      const info = await apiGet(`/api/fs/inspect?path=${encodeURIComponent(chosenPath)}`);
      openCreateProjectFromInspect(info);
    } catch (err) {
      const errEl = $("exp-error");
      errEl.textContent = err.message;
      errEl.classList.remove("hidden");
    }
  }

  // --- Configure / Edit Project Modal ---

  function syncProjectTypeFields() {
    const isCompose = $("pf-type").value === "compose";
    $("pf-compose-fields").classList.toggle("hidden", !isCompose);
    $("pf-static-fields").classList.toggle("hidden", isCompose);
  }

  function populateServiceSuggestions(services) {
    const dl = $("pf-service-list");
    dl.replaceChildren();
    for (const svc of services || []) {
      dl.appendChild(el("option", { value: svc }));
    }
  }

  function openCreateProjectFromInspect(info) {
    explorerOpen = false;
    $("explorer-modal").classList.add("hidden");
    projectModalOpen = true;
    editingAppID = null;

    $("modal-backdrop").classList.remove("hidden");
    $("project-modal").classList.remove("hidden");
    $("proj-modal-title").textContent = "Add project";
    $("proj-modal-sub").textContent = info.display_path || info.path;
    $("pf-error").classList.add("hidden");
    $("pf-delete").classList.add("hidden");
    $("pf-save").textContent = "Add project";

    $("pf-path").value = info.path;
    $("pf-name").value = info.suggested_name || "";
    $("pf-id").value = info.suggested_id || "";
    $("pf-id").disabled = false;
    $("pf-type").value = info.suggested_type || "static";
    $("pf-branch").value = info.branch || "main";
    $("pf-service").value = (info.compose_services && info.compose_services[0]) || "";
    $("pf-pull-base").checked = false;
    $("pf-build-cmd").value = "";
    $("pf-deploy-timeout").value = "";
    $("pf-health-urls").value = "";
    populateServiceSuggestions(info.compose_services || []);

    const strip = $("pf-detected");
    strip.replaceChildren();
    const found = [];
    if (info.is_git) {
      found.push(status("ok", `Git · ${info.branch}`));
      if (info.remote_url) found.push(el("span", { className: "mono" }, info.remote_url));
    } else {
      found.push(status("warn", "No .git folder detected"));
    }
    if (info.has_compose) found.push(el("span", { className: "mono" }, info.compose_file));
    strip.append(...found);
    strip.classList.remove("hidden");

    syncProjectTypeFields();
    setTimeout(() => $("pf-health-urls").focus(), 0);
  }

  function openEditProject(cfg) {
    explorerOpen = false;
    $("explorer-modal").classList.add("hidden");
    projectModalOpen = true;
    editingAppID = cfg.id;

    $("modal-backdrop").classList.remove("hidden");
    $("project-modal").classList.remove("hidden");
    $("proj-modal-title").textContent = `Edit ${cfg.name}`;
    $("proj-modal-sub").textContent = cfg.path;
    $("pf-error").classList.add("hidden");
    $("pf-delete").classList.remove("hidden");
    $("pf-save").textContent = "Save changes";

    $("pf-path").value = cfg.path;
    $("pf-name").value = cfg.name;
    $("pf-id").value = cfg.id;
    $("pf-id").disabled = true;
    $("pf-type").value = cfg.type;
    $("pf-branch").value = cfg.branch || "main";
    $("pf-service").value = cfg.compose_service || "";
    $("pf-pull-base").checked = Boolean(cfg.pull_base_images);
    $("pf-build-cmd").value = cfg.build_cmd || "";
    $("pf-deploy-timeout").value = cfg.deploy_timeout_minutes || "";
    $("pf-health-urls").value = (cfg.health_urls || []).join("\n");
    $("pf-detected").classList.add("hidden");
    populateServiceSuggestions([]);

    syncProjectTypeFields();
    // Refresh compose service suggestions in background for convenience.
    apiGet(`/api/fs/inspect?path=${encodeURIComponent(cfg.path)}`)
      .then((info) => populateServiceSuggestions(info.compose_services || []))
      .catch(() => {});
  }

  async function handleProjectSubmit(e) {
    e.preventDefault();
    const errEl = $("pf-error");
    errEl.classList.add("hidden");

    const urls = $("pf-health-urls").value
      .split(/[\n,]+/)
      .map((s) => s.trim())
      .filter(Boolean);

    const payload = {
      id: $("pf-id").value.trim(),
      name: $("pf-name").value.trim(),
      type: $("pf-type").value,
      path: $("pf-path").value.trim(),
      branch: $("pf-branch").value.trim() || "main",
      compose_service: $("pf-type").value === "compose" ? $("pf-service").value.trim() : "",
      pull_base_images: $("pf-type").value === "compose" ? $("pf-pull-base").checked : false,
      build_cmd: $("pf-type").value === "static" ? $("pf-build-cmd").value.trim() : "",
      deploy_timeout_minutes: Number($("pf-deploy-timeout").value),
      health_urls: urls,
    };

    const saveBtn = $("pf-save");
    saveBtn.disabled = true;
    try {
      if (editingAppID) {
        state = await apiMutate("PUT", `/api/apps/${encodeURIComponent(editingAppID)}`, payload);
        showToast(`Updated ${payload.name}`);
      } else {
        state = await apiMutate("POST", "/api/apps", payload);
        showToast(`Added ${payload.name}`);
      }
      render();
      closeAllModals();
    } catch (err) {
      errEl.textContent = err.message;
      errEl.classList.remove("hidden");
    } finally {
      saveBtn.disabled = false;
    }
  }

  async function handleProjectDelete() {
    if (!editingAppID) return;
    const ok = window.confirm(
      `Remove "${editingAppID}" from Berth?\n\nYour files, Git repo, and Docker containers on the server will NOT be touched.`
    );
    if (!ok) return;
    try {
      state = await apiMutate("DELETE", `/api/apps/${encodeURIComponent(editingAppID)}`);
      render();
      closeAllModals();
      showToast(`Removed ${editingAppID} from Berth`);
    } catch (err) {
      const errEl = $("pf-error");
      errEl.textContent = err.message;
      errEl.classList.remove("hidden");
    }
  }

  // --- Env Variables Window ---

  const ENV_LINE = /^(\s*(?:export\s+)?[^\s=:#"']+)(\s*[=:])(.*)$/;

  // paintEnv draws the line numbers and the shaded text behind the text box.
  function paintEnv(badLine) {
    const numbers = [], lines = [];
    $("env-text").value.split("\n").forEach((text, i) => {
      const bad = i + 1 === badLine ? " bad" : "";
      const m = text.match(ENV_LINE);
      const parts = text.trimStart().startsWith("#")
        ? [el("span", { className: "env-dim" }, text)]
        : m ? [el("span", { className: "env-name" }, m[1]), el("span", { className: "env-dim" }, m[2]), m[3]] : [text];
      numbers.push(el("div", { className: `env-number${bad}` }, String(i + 1)));
      lines.push(el("div", { className: `env-line${bad}` }, ...parts));
    });
    $("env-numbers").replaceChildren(...numbers);
    $("env-paint").replaceChildren(...lines);
  }

  function scrollEnv() {
    const { scrollLeft: x, scrollTop: y } = $("env-text");
    $("env-numbers").style.transform = `translateY(${-y}px)`;
    $("env-paint").style.transform = `translate(${-x}px, ${-y}px)`;
  }

  function setEnvStatus(cls, text) {
    // A screen reader reads each change, so do not repeat the same text.
    if ($("env-status").textContent === text) return;
    $("env-status").replaceChildren(...(text ? [status(cls, el("span", {}, text))] : []));
  }

  // An error can start with "line 3:". Then that line gets a mark.
  function setEnvError(text) {
    setEnvStatus("bad", text[0].toUpperCase() + text.slice(1));
    const line = Number((text.match(/^line (\d+):/) || [])[1]);
    paintEnv(line);
    if (!line) return;
    const box = $("env-text");
    const row = $("env-numbers").offsetHeight / $("env-numbers").childElementCount;
    const top = (line - 1) * row;
    if (top < box.scrollTop || top + 2 * row > box.scrollTop + box.clientHeight) box.scrollTop = top - 2 * row;
    scrollEnv();
  }

  // The textarea keeps its first text in defaultValue, so that shows a change.
  const envChanged = () => $("env-text").value !== $("env-text").defaultValue;

  function updateEnvButtons() {
    const changed = envChanged();
    $("env-save").disabled = !changed || !env || env.saving;
    $("env-save").classList.toggle("btn-primary", changed);
    $("env-redeploy").classList.toggle("hidden", changed || !env || !env.saved);
  }

  function showEnvState() {
    if (envChanged()) return setEnvStatus("warn", "Unsaved changes");
    if (env.saved) return setEnvStatus("ok", env.saved);
    if (!env.exists) return setEnvStatus("idle", "This project has no .env file. Berth makes it when you save.");
    const n = $("env-text").value.split("\n").filter((l) => ENV_LINE.test(l) && !l.trimStart().startsWith("#")).length;
    setEnvStatus("idle", `${n} variable${n === 1 ? "" : "s"}`);
  }

  function setEnvText(text) {
    $("env-text").defaultValue = text;
    $("env-text").value = text;
    paintEnv();
    scrollEnv();
  }

  async function openEnv(cfg) {
    const opened = { cfg, revision: "", exists: false, saved: "", saving: false };
    env = opened;
    setEnvText("");
    $("env-title").textContent = `${cfg.name} env variables`;
    $("env-sub").textContent = `${cfg.path}/.env`;
    setEnvStatus("idle", "Loading…");
    $("env-text").disabled = true;
    updateEnvButtons();
    $("modal-backdrop").classList.remove("hidden");
    $("env-modal").classList.remove("hidden");
    document.querySelector(".shell").inert = true; // Tab must not reach the page behind.
    $("env-close").focus();
    try {
      const file = await apiMutate("GET", `/api/apps/${encodeURIComponent(cfg.id)}/env`);
      if (env !== opened) return; // The user closed this window.
      env.revision = file.revision;
      env.exists = file.exists;
      setEnvText(file.text);
      showEnvState();
      $("env-text").disabled = false;
      $("env-text").setSelectionRange(0, 0); // Before focus, which scrolls to the cursor.
      $("env-text").focus();
    } catch (err) {
      if (env !== opened) return;
      setEnvError(err.message);
    }
  }

  // closeEnv removes the text from the page. It returns false if the user wants to stay.
  function closeEnv() {
    if (!env) return true;
    if (env.saving) return false;
    if (envChanged() && !window.confirm("Close without saving your changes?")) return false;
    clearEnv();
    return true;
  }

  function clearEnv() {
    env = null;
    setEnvText("");
    $("env-text").readOnly = false;
    $("env-modal").classList.add("hidden");
    document.querySelector(".shell").inert = false;
  }

  async function saveEnv(e) {
    e.preventDefault();
    if (!env || env.saving || !envChanged()) return;
    const text = $("env-text").value;
    const opened = env;
    opened.saving = true;
    $("env-text").readOnly = true; // A disabled text box would lose the cursor.
    setEnvStatus("run", "Saving…");
    updateEnvButtons();
    try {
      const res = await apiMutate("PUT", `/api/apps/${encodeURIComponent(opened.cfg.id)}/env`, { text, revision: opened.revision });
      if (env !== opened) return;
      env.revision = res.revision;
      env.exists = true;
      $("env-text").defaultValue = text; // Keeps the scroll position.
      const app = ((state && state.apps) || []).find((a) => a.config.id === env.cfg.id);
      const behind = (app && app.sync && app.sync.behind) || 0;
      env.saved = "Saved. Redeploy to use the new values"
        + (behind ? ` and publish ${behind} new commit${behind === 1 ? "" : "s"}.` : ".");
      paintEnv();
      showEnvState();
    } catch (err) {
      if (env !== opened) return;
      setEnvError(err.message);
    }
    env.saving = false;
    $("env-text").readOnly = false;
    updateEnvButtons();
    if (!$("env-modal").contains(document.activeElement) || document.activeElement === $("env-save")) $("env-text").focus({ preventScroll: true });
  }

  // --- Live Deploy Log Drawer ---

  function closeStream() {
    if (activeStream) {
      activeStream.close();
      activeStream = null;
    }
  }

  function appendTerminalLine(text) {
    drawerLogLines.push(text);
    const term = $("drawer-logs");
    const span = document.createElement("span");
    let cls = "log-line";
    if (text.startsWith("==>")) cls += " log-step";
    else if (text.startsWith("$ ")) cls += " log-cmd";
    else if (text.includes("ERROR") || text.includes("FAIL")) cls += " log-err";
    else if (text.includes("WARNING")) cls += " log-warn";
    else if (text.includes("OK ") || text.includes("SUCCEEDED")) cls += " log-ok";
    span.className = cls;
    span.textContent = text + "\n";
    term.appendChild(span);
    term.scrollTop = term.scrollHeight;
  }

  function setDrawerMeta(meta) {
    const word = meta.status || "running";
    const cls = word === "succeeded" ? "ok" : word === "failed" ? "bad" : "run";
    $("drawer-status").replaceWith(Object.assign(status(cls, word), { id: "drawer-status" }));
    const parts = [meta.id];
    if (meta.old_sha && meta.new_sha) parts.push(`${meta.old_sha} → ${meta.new_sha}`);
    if (meta.duration_ms) parts.push(formatDuration(meta.duration_ms));
    if (meta.error) parts.push(meta.error);
    $("drawer-meta").textContent = parts.join(" · ");
  }

  function openDeployDrawer(id, title) {
    closeStream();
    currentDrawerID = id;
    drawerLogLines = [];
    $("drawer-title").textContent = title || "Deploy logs";
    $("drawer-logs").replaceChildren();
    $("drawer-meta").textContent = id;
    $("drawer-status").replaceWith(Object.assign(status("idle", "connecting…"), { id: "drawer-status" }));
    $("drawer-backdrop").classList.remove("hidden");
    $("log-drawer").classList.remove("hidden");

    connectStream(id, 0);
  }

  function connectStream(id, retries) {
    const es = new EventSource(`/api/deploys/${encodeURIComponent(id)}/stream`);
    activeStream = es;

    es.addEventListener("meta", (e) => {
      retries = 0;
      // The server sends all logs again after a reconnect.
      drawerLogLines = [];
      $("drawer-logs").replaceChildren();
      try { setDrawerMeta(JSON.parse(e.data)); } catch {}
    });
    es.addEventListener("log", (e) => {
      try {
        const line = JSON.parse(e.data);
        appendTerminalLine(line.text);
      } catch {}
    });
    es.addEventListener("done", (e) => {
      try { setDrawerMeta(JSON.parse(e.data)); } catch {}
      closeStream();
      loadState();
    });
    es.onerror = () => {
      if (es.readyState !== EventSource.CLOSED) return;
      // The proxy returns an error while Berth restarts, so try for one minute.
      if (retries >= 30) {
        closeStream();
        $("drawer-status").replaceWith(Object.assign(status("bad", "disconnected"), { id: "drawer-status" }));
        loadState();
        return;
      }
      setTimeout(() => {
        if (activeStream === es) connectStream(id, retries + 1);
      }, 2000);
    };
  }

  function closeDrawer() {
    closeStream();
    currentDrawerID = null;
    $("drawer-backdrop").classList.add("hidden");
    $("log-drawer").classList.add("hidden");
  }

  // --- Wire Events ---

  $("btn-add-project").addEventListener("click", () => openExplorer("~/"));
  $("btn-sync-all").addEventListener("click", () => triggerSync(""));
  $("btn-cleanup").addEventListener("click", triggerCleanup);
  $("btn-close-drawer").addEventListener("click", closeDrawer);
  $("drawer-backdrop").addEventListener("click", closeDrawer);
  $("modal-backdrop").addEventListener("click", closeAllModals);

  $("exp-back").addEventListener("click", explorerGoUp);
  $("exp-add").addEventListener("click", () => selectExplorerPath(resolveExplorerAddTarget()));
  $("exp-hidden").addEventListener("change", () => fetchExplorerDir($("exp-path").value, false));
  document.querySelectorAll(".jump-chip").forEach((chip) => {
    chip.addEventListener("click", () => {
      fetchExplorerDir(chip.dataset.jump, true);
      $("exp-path").focus();
    });
  });

  $("exp-path").addEventListener("input", () => {
    clearTimeout(explorerFetchTimer);
    explorerFetchTimer = setTimeout(() => {
      fetchExplorerDir($("exp-path").value, false);
    }, 90);
  });

  $("exp-path").addEventListener("keydown", (e) => {
    const entries = (explorerData && explorerData.entries) || [];
    if (e.key === "ArrowDown") {
      e.preventDefault();
      if (entries.length > 0) {
        explorerIndex = (explorerIndex + 1) % entries.length;
        updateExplorerHighlight();
      }
      return;
    }
    if (e.key === "ArrowUp") {
      e.preventDefault();
      if (entries.length > 0) {
        explorerIndex = (explorerIndex - 1 + entries.length) % entries.length;
        updateExplorerHighlight();
      }
      return;
    }
    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      selectExplorerPath(resolveExplorerAddTarget());
      return;
    }
    if (e.key === "Enter") {
      e.preventDefault();
      if (entries.length > 0 && entries[explorerIndex]) {
        fetchExplorerDir(entries[explorerIndex].path, true);
      } else {
        fetchExplorerDir($("exp-path").value, true);
      }
      return;
    }
    if (e.key === "Backspace") {
      const inp = $("exp-path");
      // When cursor is at the end of a clean directory path (no filter text), Backspace moves up one folder.
      if (
        explorerData &&
        explorerData.parent &&
        !explorerData.filter &&
        inp.selectionStart === inp.value.length &&
        inp.selectionEnd === inp.value.length &&
        (inp.value === explorerData.display_path || inp.value === explorerData.path)
      ) {
        e.preventDefault();
        explorerGoUp();
      }
    }
  });

  $("pf-type").addEventListener("change", syncProjectTypeFields);
  $("pf-browse").addEventListener("click", () => openExplorer($("pf-path").value || "~/"));
  $("pf-cancel").addEventListener("click", closeAllModals);
  $("pf-delete").addEventListener("click", handleProjectDelete);
  $("project-form").addEventListener("submit", handleProjectSubmit);

  $("env-modal").addEventListener("submit", saveEnv);
  $("env-modal").addEventListener("keydown", (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "s") saveEnv(e);
  });
  $("env-text").addEventListener("scroll", scrollEnv);
  $("env-text").addEventListener("input", () => {
    paintEnv();
    showEnvState();
    updateEnvButtons();
  });
  $("env-close").addEventListener("click", closeAllModals);
  $("env-redeploy").addEventListener("click", () => {
    const { cfg } = env;
    closeAllModals();
    triggerDeploy(cfg);
  });
  window.addEventListener("beforeunload", (e) => {
    if (env && envChanged()) e.preventDefault();
  });
  // The browser can keep a page that the user leaves, for its Back button.
  window.addEventListener("pagehide", () => {
    if (!env) return;
    clearEnv();
    $("modal-backdrop").classList.add("hidden");
  });

  $("btn-copy-logs").addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(drawerLogLines.join("\n"));
      showToast("Logs copied to clipboard");
    } catch {
      showToast("Could not copy logs");
    }
  });

  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      if (explorerOpen || projectModalOpen || env) closeAllModals();
      else if (currentDrawerID) closeDrawer();
    }
  });

  loadState();
  setInterval(loadState, 15000);
})();
