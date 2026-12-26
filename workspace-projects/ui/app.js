(function () {
  "use strict";

  var Suite = window.FDBaseSuite;
  var client = Suite.createClient("workspace-projects");
  var el = Suite.el;
  var clearNode = Suite.clearNode;

  var state = {
    projects: [],
    selectedId: "",
    activeProject: null,
    activeTab: "memory",
    memories: [],
    links: [],
    members: [],
    contextPack: null,
    showRawContext: false,
    lastSpaceSlug: ""
  };

  function $(id) { return document.getElementById(id); }

  function setStatus(msg, kind) {
    client.renderStatus($("status-banner"), msg, kind);
  }

  function applyI18n() {
    $("app-title").textContent = client.t("Projects", "协作项目");
    $("btn-new-project").textContent = client.t("New Project", "新建项目");
    $("lbl-projects").textContent = client.t("Projects", "项目列表");
    $("lbl-create-proj").textContent = client.t("Create Project", "新建项目");
    $("btn-cancel-proj").textContent = client.t("Close", "关闭");
    $("lbl-proj-name").textContent = client.t("Name", "项目名称");
    $("lbl-proj-vis").textContent = client.t("Visibility", "可见性");
    $("lbl-proj-brief").textContent = client.t("Project Brief (Markdown)", "项目简介（Markdown）");
    $("btn-submit-proj").textContent = client.t("Create Project", "创建项目");
    $("btn-edit-project").textContent = client.t("Edit", "编辑");
    $("btn-delete-project").textContent = client.t("Delete", "删除");
    $("btn-save-project").textContent = client.t("Save Changes", "保存更改");
    $("btn-cancel-edit").textContent = client.t("Cancel", "取消");
    $("lbl-memory").textContent = client.t("Governed Memory & Approvals", "受控记忆与审批");
    $("btn-propose-mem").textContent = client.t("Propose Memory", "提交记忆提案");
    $("lbl-links").textContent = client.t("Linked Resources", "关联资源");
    $("btn-add-link").textContent = client.t("Add Link", "添加关联");
    $("lbl-members").textContent = client.t("Members", "项目成员");
    $("btn-add-member").textContent = client.t("Add Member", "添加成员");
    $("lbl-context").textContent = client.t("AI Context Pack", "AI 上下文包");
    $("btn-refresh-context").textContent = client.t("Rebuild Pack", "重新组装");
    $("btn-toggle-raw-context").textContent = state.showRawContext
      ? client.t("Structured View", "结构化视图")
      : client.t("Technical Details", "技术详情");
    var ctx = client.getContext();
    $("space-badge").textContent = ctx.spaceSlug ? ("/" + ctx.spaceSlug) : "";
  }

  function renderProjectList() {
    var list = $("project-list");
    clearNode(list);
    $("project-count").textContent = String(state.projects.length);
    if (!state.projects.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No projects yet", "暂无项目") }));
      return;
    }
    state.projects.forEach(function (proj) {
      var active = proj.id === state.selectedId;
      list.appendChild(el("button", {
        type: "button",
        class: "tone-list-item" + (active ? " is-active" : ""),
        "aria-current": active ? "true" : "false",
        onClick: function () { selectProject(proj.id); }
      }, [
        el("div", { class: "tone-item-row" }, [
          el("span", { class: "tone-item-title", text: proj.name }),
          el("span", { class: "tone-badge" + (proj.visibility === "private" ? " tone-badge-warning" : ""), text: proj.visibility || "space" })
        ]),
        el("span", { class: "tone-item-meta", text: "v" + (proj.memory_version || 0) + " · " + (proj.status || "active") })
      ]));
    });
  }

  function showMemoryDiff(memoryId) {
    client.api("GET", "/projects/" + encodeURIComponent(state.selectedId) + "/memory/" + encodeURIComponent(memoryId) + "/diff")
      .then(function (res) {
        var diff = res.body || {};
        $("memory-diff-title").textContent = client.t("Memory Diff", "记忆版本差异") + " (v" + (diff.from_version || 0) + " -> v" + (diff.to_version || 1) + ")";
        $("memory-diff-output").textContent = diff.unified_diff || JSON.stringify(diff, null, 2);
        $("memory-diff-panel").classList.remove("tone-hidden");
      })
      .catch(function (err) { setStatus(err, "error"); });
  }

  function renderMemories() {
    var list = $("memory-list");
    clearNode(list);
    $("memory-count").textContent = String(state.memories.length);
    if (!state.memories.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No project memories matching filter", "暂无符合条件的记忆记录") }));
      return;
    }
    state.memories.forEach(function (mem) {
      var statusCls = mem.status === "active"
        ? " tone-badge-success"
        : mem.status === "proposed"
          ? " tone-badge-warning"
          : mem.status === "rejected"
            ? " tone-badge-danger"
            : "";
      var badges = [
        el("span", { class: "tone-badge" + statusCls, text: mem.status }),
        el("span", { class: "tone-badge", text: mem.kind || "fact" }),
        el("span", { class: "tone-badge", text: mem.authority || "agent" }),
        el("span", { class: "tone-badge", text: "v" + (mem.version || 1) })
      ];
      if (mem.stale) {
        badges.push(el("span", { class: "tone-badge tone-badge-danger", text: client.t("outdated", "已过期") }));
      }
      if (mem.expires_at) {
        badges.push(el("span", { class: "tone-badge tone-badge-info", text: client.t("expires ", "到期 ") + String(mem.expires_at).slice(0, 10) }));
      }

      var actions = [];
      if (mem.status === "proposed") {
        actions.push(el("button", {
          type: "button",
          class: "tone-btn tone-btn-primary tone-btn-sm",
          text: client.t("Approve", "批准"),
          onClick: function () {
            client.api("POST", "/projects/" + encodeURIComponent(state.selectedId) + "/memory/" + encodeURIComponent(mem.id) + "/approve")
              .then(function () {
                setStatus(client.t("Memory approved", "记忆已批准生效"), "success");
                selectProject(state.selectedId);
              })
              .catch(function (err) { setStatus(err, "error"); });
          }
        }));
        actions.push(el("button", {
          type: "button",
          class: "tone-btn tone-btn-danger tone-btn-sm",
          text: client.t("Reject", "驳回"),
          onClick: function () {
            client.api("POST", "/projects/" + encodeURIComponent(state.selectedId) + "/memory/" + encodeURIComponent(mem.id) + "/reject")
              .then(function () {
                setStatus(client.t("Memory rejected", "记忆提案已驳回"), "success");
                selectProject(state.selectedId);
              })
              .catch(function (err) { setStatus(err, "error"); });
          }
        }));
      }
      if (mem.status === "active") {
        actions.push(el("button", {
          type: "button",
          class: "tone-btn tone-btn-sm",
          text: client.t("Supersede", "更新取代"),
          onClick: function () {
            $("mem-supersedes").value = mem.id;
            $("mem-kind").value = mem.kind || "decision";
            $("mem-title").value = mem.title || "";
            $("mem-content").value = mem.content_md || "";
            $("mem-title").focus();
          }
        }));
        actions.push(el("button", {
          type: "button",
          class: "tone-btn tone-btn-sm",
          text: mem.expires_at ? client.t("Clear Expiry", "清除过期") : client.t("+30d Expiry", "+30天过期"),
          onClick: function () {
            var nextExp = mem.expires_at ? null : new Date(Date.now() + 30 * 86400000).toISOString();
            client.api("PATCH", "/projects/" + encodeURIComponent(state.selectedId) + "/memory/" + encodeURIComponent(mem.id), {
              body: { expires_at: nextExp }
            }).then(function () {
              setStatus(client.t("Memory expiry updated", "记忆过期时间已更新"), "success");
              selectProject(state.selectedId);
            }).catch(function (err) { setStatus(err, "error"); });
          }
        }));
      }
      if (mem.status === "active" || mem.status === "proposed") {
        actions.push(el("button", {
          type: "button",
          class: "tone-btn tone-btn-sm",
          text: client.t("Archive", "归档"),
          onClick: function () {
            client.api("POST", "/projects/" + encodeURIComponent(state.selectedId) + "/memory/" + encodeURIComponent(mem.id) + "/archive")
              .then(function () {
                setStatus(client.t("Memory archived", "记忆已归档"), "success");
                selectProject(state.selectedId);
              })
              .catch(function (err) { setStatus(err, "error"); });
          }
        }));
      }
      if (mem.supersedes_id) {
        actions.push(el("button", {
          type: "button",
          class: "tone-btn tone-btn-sm",
          text: client.t("Diff", "对比"),
          onClick: function () { showMemoryDiff(mem.id); }
        }));
      }

      var metaLine = [];
      if (mem.proposed_by) metaLine.push(client.t("Proposed by ", "提案人：") + mem.proposed_by);
      if (mem.approved_by) metaLine.push(client.t("Approved by ", "审批人：") + mem.approved_by);
      if (mem.stale && mem.stale_reason) metaLine.push(client.t("Outdated: ", "过期原因：") + mem.stale_reason);

      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("div", { class: "tone-inline" }, [
            el("span", { class: "tone-item-title", text: mem.title })
          ].concat(badges)),
          el("span", { class: "tone-item-meta", text: mem.content_md || "" }),
          metaLine.length ? el("span", { class: "tone-item-meta", text: metaLine.join(" · ") }) : null
        ]),
        el("div", { class: "tone-inline" }, actions)
      ]));
    });
  }

  function renderLinks() {
    var list = $("link-list");
    clearNode(list);
    $("link-count").textContent = String(state.links.length);
    if (!state.links.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No linked resources", "暂无关联资源") }));
      return;
    }
    state.links.forEach(function (link) {
      var isFdb = typeof link.target_uri === "string" && link.target_uri.indexOf("fdb://") === 0;
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: link.note || link.target_uri }),
          el("span", { class: "tone-item-meta", text: (link.relation || "source") + (link.note ? " · " + link.target_uri : "") })
        ]),
        el("div", { class: "tone-inline" }, [
          link.pinned ? el("span", { class: "tone-badge tone-badge-info", text: client.t("pinned", "置顶") }) : null,
          el("button", {
            type: "button",
            class: "tone-btn tone-btn-sm",
            text: link.pinned ? client.t("Unpin", "取消置顶") : client.t("Pin", "置顶"),
            onClick: function () {
              client.api("PATCH", "/projects/" + encodeURIComponent(state.selectedId) + "/links/" + encodeURIComponent(link.id), {
                body: { pinned: !link.pinned }
              }).then(function () {
                setStatus(client.t("Link updated", "关联已更新"), "success");
                selectProject(state.selectedId);
              }).catch(function (err) { setStatus(err, "error"); });
            }
          }),
          isFdb ? el("button", {
            type: "button",
            class: "tone-btn tone-btn-sm",
            text: client.t("Open", "打开"),
            onClick: function () {
              client.openResourceDrawer(link.target_uri, link.note || link.relation)
                .catch(function () { client.navigateUri(link.target_uri).catch(function () {}); });
            }
          }) : null,
          el("button", {
            type: "button",
            class: "tone-btn tone-btn-danger tone-btn-sm",
            text: client.t("Remove", "移除"),
            onClick: function () {
              client.api("DELETE", "/projects/" + encodeURIComponent(state.selectedId) + "/links/" + encodeURIComponent(link.id))
                .then(function () {
                  setStatus(client.t("Link removed", "已移除资源关联"), "success");
                  selectProject(state.selectedId);
                })
                .catch(function (err) { setStatus(err, "error"); });
            }
          })
        ])
      ]));
    });
  }

  function renderMembers() {
    var list = $("member-list");
    clearNode(list);
    $("member-count").textContent = String(state.members.length);
    if (!state.members.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No explicit members", "暂无项目成员") }));
      return;
    }
    state.members.forEach(function (m) {
      list.appendChild(el("div", { class: "tone-row" }, [
        el("span", { class: "tone-item-title", text: m.display_name || m.user_id }),
        el("div", { class: "tone-inline" }, [
          el("span", { class: "tone-badge", text: m.role || "viewer" }),
          el("button", {
            type: "button",
            class: "tone-btn tone-btn-danger tone-btn-sm",
            text: client.t("Remove", "移除"),
            onClick: function () {
              client.api("DELETE", "/projects/" + encodeURIComponent(state.selectedId) + "/members/" + encodeURIComponent(m.user_id))
                .then(function () {
                  setStatus(client.t("Member removed", "成员已移除"), "success");
                  selectProject(state.selectedId);
                })
                .catch(function (err) { setStatus(err, "error"); });
            }
          })
        ])
      ]));
    });
  }

  function renderContextPack() {
    var pack = state.contextPack;
    var sectionsEl = $("context-sections");
    var rawEl = $("context-output");
    var metaEl = $("context-manifest-meta");
    clearNode(sectionsEl);

    if (!pack) {
      metaEl.textContent = client.t("No context pack loaded", "暂无上下文包");
      rawEl.textContent = "";
      return;
    }
    var m = pack.manifest || {};
    var usedTok = pack.total_tokens || pack.used_tokens || 0;
    var budgetTok = pack.budget_tokens || 32000;
    var memVer = m.memory_version || pack.memory_version || 0;
    metaEl.textContent = client.t(
      "Memory v" + memVer + " · " + usedTok + " / " + budgetTok + " tokens used",
      "记忆版本 v" + memVer + " · 已用 " + usedTok + " / " + budgetTok + " tokens"
    );
    metaEl.title = m.pack_hash ? String(m.pack_hash) : "";

    rawEl.textContent = JSON.stringify(pack, null, 2);
    rawEl.classList.toggle("tone-hidden", !state.showRawContext);
    sectionsEl.classList.toggle("tone-hidden", state.showRawContext);

    var secs = pack.sections || [];
    secs.forEach(function (sec) {
      var itemNodes = (sec.items || []).map(function (it) {
        var freshCls = it.freshness === "fresh" ? " tone-badge-success" : it.freshness === "stale" ? " tone-badge-danger" : "";
        return el("div", { class: "tone-row" }, [
          el("div", { class: "tone-row-main" }, [
            el("div", { class: "tone-inline" }, [
              el("span", { class: "tone-item-title", text: it.title }),
              el("span", { class: "tone-badge", text: it.authority || "agent" }),
              el("span", { class: "tone-badge" + freshCls, text: it.freshness || "unknown" }),
              it.pinned ? el("span", { class: "tone-badge tone-badge-info", text: client.t("pinned", "置顶") }) : null,
              it.compressed ? el("span", { class: "tone-badge tone-badge-warning", text: client.t("condensed", "已压缩") }) : null
            ]),
            el("span", { class: "tone-item-meta", text: it.content || "" }),
            it.citation ? el("span", { class: "tone-item-meta", text: it.citation }) : null
          ])
        ]);
      });
      if (!itemNodes.length) {
        itemNodes.push(el("div", { class: "tone-item-meta", text: client.t("Empty section", "该分段暂无条目") }));
      }
      sectionsEl.appendChild(el("div", { class: "tone-panel" }, [
        el("div", { class: "tone-panel-header" }, [
          el("span", { class: "tone-item-title", text: sec.title || sec.key }),
          el("span", { class: "tone-badge", text: (sec.tokens || 0) + "/" + (sec.allocated_tokens || 0) + " tok" })
        ])
      ].concat(itemNodes)));
    });
  }

  function switchTab(tab) {
    state.activeTab = tab;
    ["memory", "links", "members", "context"].forEach(function (name) {
      var pane = $("tab-" + name);
      if (pane) pane.classList.toggle("tone-hidden", name !== tab);
    });
    var btns = document.querySelectorAll("[data-proj-tab]");
    for (var i = 0; i < btns.length; i++) {
      btns[i].setAttribute("aria-selected", btns[i].getAttribute("data-proj-tab") === tab ? "true" : "false");
    }
  }

  function renderDetail() {
    var proj = state.activeProject;
    if (!proj) {
      $("project-empty").classList.remove("tone-hidden");
      $("project-detail").classList.add("tone-hidden");
      return;
    }
    $("project-empty").classList.add("tone-hidden");
    $("project-detail").classList.remove("tone-hidden");
    $("detail-name").textContent = proj.name;
    $("detail-meta").textContent = (proj.visibility || "space") + " · " + (proj.status || "active") + " · v" + (proj.memory_version || 0);
    $("detail-brief").textContent = proj.brief_md || "";
    renderMemories();
    renderLinks();
    renderMembers();
    renderContextPack();
    switchTab(state.activeTab);
  }

  function loadMemoriesOnly() {
    if (!state.selectedId) return;
    var query = {};
    var st = $("mem-filter-status").value;
    var kd = $("mem-filter-kind").value;
    var q = $("mem-filter-query").value.trim();
    if (st) query.status = st;
    if (kd) query.kind = kd;
    if (q) query.q = q;
    client.api("GET", "/projects/" + encodeURIComponent(state.selectedId) + "/memory", { query: query })
      .then(function (res) {
        state.memories = (res.body && res.body.memories) || [];
        renderMemories();
      })
      .catch(function (err) { setStatus(err, "error"); });
  }

  function rebuildContextPack() {
    if (!state.selectedId) return;
    var budget = parseInt($("ctx-budget").value, 10) || 32000;
    var query = $("ctx-query").value.trim();
    client.api("POST", "/projects/" + encodeURIComponent(state.selectedId) + "/context-pack", {
      body: { query: query, budget_tokens: budget }
    }).then(function (res) {
      state.contextPack = res.body;
      renderContextPack();
    }).catch(function (err) { setStatus(err, "error"); });
  }

  function selectProject(id) {
    state.selectedId = id;
    $("project-edit-form").classList.add("tone-hidden");
    $("memory-diff-panel").classList.add("tone-hidden");
    renderProjectList();
    var base = "/projects/" + encodeURIComponent(id);
    var budget = parseInt($("ctx-budget").value, 10) || 32000;
    Promise.all([
      client.api("GET", base),
      client.api("GET", base + "/memory"),
      client.api("GET", base + "/links"),
      client.api("GET", base + "/members"),
      client.api("POST", base + "/context-pack", { body: { budget_tokens: budget } })
    ]).then(function (results) {
      state.activeProject = results[0].body;
      state.memories = (results[1].body && results[1].body.memories) || [];
      state.links = (results[2].body && results[2].body.links) || [];
      state.members = (results[3].body && results[3].body.members) || [];
      state.contextPack = results[4].body;
      renderDetail();
    }).catch(function (err) { setStatus(err, "error"); });
  }

  function loadProjects(preferredTargetId) {
    var spaceSlug = client.getContext().spaceSlug || "";
    return client.api("GET", "/projects", { query: spaceSlug ? { space_slug: spaceSlug } : undefined })
      .then(function (res) {
        state.projects = (res.body && res.body.projects) || [];
        renderProjectList();
        var targetId = preferredTargetId || state.selectedId;
        if (targetId) {
          var exists = state.projects.some(function (p) { return p.id === targetId; });
          if (exists) {
            selectProject(targetId);
            return;
          }
          state.selectedId = "";
          state.activeProject = null;
        }
        if (state.projects.length > 0) {
          selectProject(state.projects[0].id);
        } else {
          renderDetail();
        }
      })
      .catch(function (err) { setStatus(err, "error"); });
  }

  function applyRouteContext(ctx, forceReload) {
    ctx = ctx || client.getContext();
    $("space-badge").textContent = ctx.spaceSlug ? ("/" + ctx.spaceSlug) : "";

    var validTabs = { memory: true, links: true, members: true, context: true };
    if (ctx.routeSubTarget && validTabs[ctx.routeSubTarget]) {
      switchTab(ctx.routeSubTarget);
    }

    var spaceChanged = (ctx.spaceSlug || "") !== state.lastSpaceSlug;
    state.lastSpaceSlug = ctx.spaceSlug || "";
    if (forceReload || spaceChanged) {
      state.selectedId = "";
      state.activeProject = null;
      return loadProjects(ctx.routeTargetId || "");
    }
    if (ctx.routeTargetId && ctx.routeTargetId !== state.selectedId) {
      var exists = state.projects.some(function (p) { return p.id === ctx.routeTargetId; });
      if (exists) {
        selectProject(ctx.routeTargetId);
      } else {
        loadProjects(ctx.routeTargetId);
      }
    }
  }

  function wireUI() {
    $("btn-new-project").addEventListener("click", function () {
      $("project-form").classList.toggle("tone-hidden");
    });
    $("btn-cancel-proj").addEventListener("click", function () {
      $("project-form").classList.add("tone-hidden");
    });
    $("project-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var name = $("proj-name").value.trim();
      if (!name) return;
      client.api("POST", "/projects", {
        body: {
          space_slug: client.getContext().spaceSlug || "default",
          name: name,
          visibility: $("proj-vis").value,
          brief_md: $("proj-brief").value.trim()
        }
      }).then(function (res) {
        $("proj-name").value = "";
        $("proj-brief").value = "";
        $("project-form").classList.add("tone-hidden");
        setStatus(client.t("Project created", "项目已创建"), "success");
        if (res.body && res.body.id) state.selectedId = res.body.id;
        loadProjects();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-edit-project").addEventListener("click", function () {
      var p = state.activeProject;
      if (!p) return;
      $("edit-proj-name").value = p.name || "";
      $("edit-proj-status").value = p.status || "active";
      $("edit-proj-vis").value = p.visibility || "space";
      $("edit-proj-brief").value = p.brief_md || "";
      $("project-edit-form").classList.toggle("tone-hidden");
    });
    $("btn-cancel-edit").addEventListener("click", function () {
      $("project-edit-form").classList.add("tone-hidden");
    });
    $("project-edit-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) return;
      client.api("PATCH", "/projects/" + encodeURIComponent(state.selectedId), {
        body: {
          name: $("edit-proj-name").value.trim(),
          status: $("edit-proj-status").value,
          visibility: $("edit-proj-vis").value,
          brief_md: $("edit-proj-brief").value.trim()
        }
      }).then(function () {
        $("project-edit-form").classList.add("tone-hidden");
        setStatus(client.t("Project updated", "项目已更新"), "success");
        loadProjects();
      }).catch(function (err) { setStatus(err, "error"); });
    });
    $("btn-delete-project").addEventListener("click", function () {
      if (!state.selectedId) return;
      client.api("DELETE", "/projects/" + encodeURIComponent(state.selectedId))
        .then(function () {
          state.selectedId = "";
          state.activeProject = null;
          setStatus(client.t("Project deleted", "项目已删除"), "success");
          loadProjects();
        })
        .catch(function (err) { setStatus(err, "error"); });
    });

    var tabs = document.querySelectorAll("[data-proj-tab]");
    for (var i = 0; i < tabs.length; i++) {
      tabs[i].addEventListener("click", function (ev) {
        switchTab(ev.currentTarget.getAttribute("data-proj-tab"));
      });
    }

    $("memory-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) return;
      var title = $("mem-title").value.trim();
      var content = $("mem-content").value.trim();
      if (!title || !content) return;
      var sourcesRaw = $("mem-sources").value.trim();
      var sourceLinks = sourcesRaw
        ? sourcesRaw.split(",").map(function (s) { return s.trim(); }).filter(Boolean)
        : [];
      var payload = {
        kind: $("mem-kind").value,
        authority: $("mem-authority").value,
        title: title,
        content_md: content,
        source_links: sourceLinks
      };
      var sup = $("mem-supersedes").value.trim();
      if (sup) payload.supersedes_id = sup;
      var exp = $("mem-expires").value.trim();
      if (exp) payload.expires_at = exp;

      client.api("POST", "/projects/" + encodeURIComponent(state.selectedId) + "/memory", {
        body: payload
      }).then(function () {
        $("mem-title").value = "";
        $("mem-content").value = "";
        $("mem-sources").value = "";
        $("mem-supersedes").value = "";
        $("mem-expires").value = "";
        setStatus(client.t("Memory proposed (awaiting approval)", "已提交记忆提案，等待审批"), "success");
        selectProject(state.selectedId);
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("mem-filter-status").addEventListener("change", loadMemoriesOnly);
    $("mem-filter-kind").addEventListener("change", loadMemoriesOnly);
    $("mem-filter-query").addEventListener("input", loadMemoriesOnly);
    $("btn-close-diff").addEventListener("click", function () {
      $("memory-diff-panel").classList.add("tone-hidden");
    });

    $("link-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) return;
      var uri = $("link-uri").value.trim();
      if (!uri) return;
      client.api("POST", "/projects/" + encodeURIComponent(state.selectedId) + "/links", {
        body: { target_uri: uri, relation: $("link-rel").value || "source", note: $("link-note").value.trim(), pinned: true }
      }).then(function () {
        $("link-uri").value = "";
        $("link-note").value = "";
        setStatus(client.t("Resource linked", "已添加资源关联"), "success");
        selectProject(state.selectedId);
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("member-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) return;
      var uid = $("member-uid").value.trim();
      if (!uid) return;
      client.api("POST", "/projects/" + encodeURIComponent(state.selectedId) + "/members", {
        body: { user_id: uid, role: $("member-role").value }
      }).then(function () {
        $("member-uid").value = "";
        setStatus(client.t("Member saved", "成员已保存"), "success");
        selectProject(state.selectedId);
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-refresh-context").addEventListener("click", rebuildContextPack);
    $("btn-toggle-raw-context").addEventListener("click", function () {
      state.showRawContext = !state.showRawContext;
      applyI18n();
      renderContextPack();
    });

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape") {
        $("project-form").classList.add("tone-hidden");
        $("project-edit-form").classList.add("tone-hidden");
        $("memory-diff-panel").classList.add("tone-hidden");
      }
    });
  }

  wireUI();
  applyI18n();
  setStatus(client.t("Connecting...", "正在连接..."));

  client.onLocaleChange(function () {
    applyI18n();
    renderProjectList();
    renderDetail();
  });

  client.onRouteChange(function (ctx) {
    applyRouteContext(ctx, false);
  });

  client.onReady(function (ctx) {
    applyI18n();
    setStatus("");
    applyRouteContext(ctx || client.getContext(), true);
  });
})();
