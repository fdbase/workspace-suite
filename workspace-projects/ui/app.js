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
    contextPack: null
  };

  function $(id) { return document.getElementById(id); }

  function setStatus(msg, kind) {
    var box = $("status-banner");
    if (!msg) {
      box.className = "tone-banner tone-hidden";
      box.textContent = "";
      return;
    }
    box.className = "tone-banner" + (kind === "error" ? " is-error" : kind === "success" ? " is-success" : "");
    box.textContent = msg;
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
    $("lbl-memory").textContent = client.t("Governed Memory & Approvals", "受控记忆与审批");
    $("btn-propose-mem").textContent = client.t("Propose Memory", "提交记忆提案");
    $("lbl-links").textContent = client.t("Polymorphic Resource Links", "多态资源关联");
    $("btn-add-link").textContent = client.t("Add Link", "添加关联");
    $("lbl-members").textContent = client.t("Members", "项目成员");
    $("btn-add-member").textContent = client.t("Add Member", "添加成员");
    $("lbl-context").textContent = client.t("Token-Budgeted AI Context Pack", "AI 上下文包预览");
    $("btn-refresh-context").textContent = client.t("Refresh", "刷新");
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

  function renderMemories() {
    var list = $("memory-list");
    clearNode(list);
    $("memory-count").textContent = String(state.memories.length);
    if (!state.memories.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No project memories yet", "暂无受控记忆记录") }));
      return;
    }
    state.memories.forEach(function (mem) {
      var statusCls = mem.status === "active" ? " tone-badge-success" : mem.status === "proposed" ? " tone-badge-warning" : "";
      var badges = [
        el("span", { class: "tone-badge" + statusCls, text: mem.status }),
        el("span", { class: "tone-badge", text: mem.kind || "fact" })
      ];
      if (mem.stale) {
        badges.push(el("span", { class: "tone-badge tone-badge-danger", text: client.t("stale", "已过期") }));
      }
      var rightControl = mem.status === "proposed"
        ? el("button", {
            type: "button",
            class: "tone-btn tone-btn-primary tone-btn-sm",
            text: client.t("Approve", "批准生效"),
            onClick: function () {
              client.api("POST", "/projects/" + encodeURIComponent(state.selectedId) + "/memory/" + encodeURIComponent(mem.id) + "/approve")
                .then(function () {
                  setStatus(client.t("Memory approved", "记忆已批准生效"), "success");
                  selectProject(state.selectedId);
                })
                .catch(function (err) { setStatus(err.message, "error"); });
            }
          })
        : el("span", { class: "tone-item-meta", text: "v" + (mem.version || 1) });

      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("div", { class: "tone-inline" }, [
            el("span", { class: "tone-item-title", text: mem.title })
          ].concat(badges)),
          el("span", { class: "tone-item-meta", text: mem.content_md || "" })
        ]),
        rightControl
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
          el("span", { class: "tone-item-title tone-mono", text: link.target_uri }),
          el("span", { class: "tone-item-meta", text: (link.relation || "reference") + (link.note ? " · " + link.note : "") })
        ]),
        el("div", { class: "tone-inline" }, [
          link.pinned ? el("span", { class: "tone-badge tone-badge-info", text: client.t("pinned", "置顶") }) : null,
          isFdb ? el("button", {
            type: "button",
            class: "tone-btn tone-btn-sm",
            text: client.t("Open", "打开"),
            onClick: function () {
              client.openResourceDrawer(link.target_uri, link.note || link.relation)
                .catch(function () { client.navigateUri(link.target_uri).catch(function () {}); });
            }
          }) : null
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
        el("span", { class: "tone-item-title tone-mono", text: m.user_id }),
        el("span", { class: "tone-badge", text: m.role || "viewer" })
      ]));
    });
  }

  function renderContextPack() {
    $("context-output").textContent = state.contextPack
      ? JSON.stringify(state.contextPack, null, 2)
      : client.t("No context pack loaded", "暂无上下文包");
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
    $("detail-meta").textContent = (proj.visibility || "space") + " · memory v" + (proj.memory_version || 0);
    $("detail-brief").textContent = proj.brief_md || "";
    renderMemories();
    renderLinks();
    renderMembers();
    renderContextPack();
    switchTab(state.activeTab);
  }

  function selectProject(id) {
    state.selectedId = id;
    renderProjectList();
    var base = "/projects/" + encodeURIComponent(id);
    Promise.all([
      client.api("GET", base),
      client.api("GET", base + "/memory"),
      client.api("GET", base + "/links"),
      client.api("GET", base + "/members"),
      client.api("GET", base + "/context-pack", { query: { budget_tokens: 32000 } })
    ]).then(function (results) {
      state.activeProject = results[0].body;
      state.memories = (results[1].body && results[1].body.memories) || [];
      state.links = (results[2].body && results[2].body.links) || [];
      state.members = (results[3].body && results[3].body.members) || [];
      state.contextPack = results[4].body;
      renderDetail();
    }).catch(function (err) { setStatus(err.message, "error"); });
  }

  function loadProjects() {
    var spaceSlug = client.getContext().spaceSlug || "";
    client.api("GET", "/projects", { query: spaceSlug ? { space_slug: spaceSlug } : undefined })
      .then(function (res) {
        state.projects = (res.body && res.body.projects) || [];
        renderProjectList();
        if (!state.selectedId && state.projects.length > 0) {
          selectProject(state.projects[0].id);
        } else {
          renderDetail();
        }
      })
      .catch(function (err) { setStatus(err.message, "error"); });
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
      }).catch(function (err) { setStatus(err.message, "error"); });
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
      client.api("POST", "/projects/" + encodeURIComponent(state.selectedId) + "/memory", {
        body: { kind: $("mem-kind").value, title: title, content_md: content }
      }).then(function () {
        $("mem-title").value = "";
        $("mem-content").value = "";
        setStatus(client.t("Memory proposed (awaiting approval)", "已提交记忆提案，等待审批"), "success");
        selectProject(state.selectedId);
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("link-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) return;
      var uri = $("link-uri").value.trim();
      if (!uri) return;
      client.api("POST", "/projects/" + encodeURIComponent(state.selectedId) + "/links", {
        body: { target_uri: uri, relation: $("link-rel").value.trim() || "reference", note: $("link-note").value.trim(), pinned: true }
      }).then(function () {
        $("link-uri").value = "";
        $("link-note").value = "";
        setStatus(client.t("Resource linked", "已添加资源关联"), "success");
        selectProject(state.selectedId);
      }).catch(function (err) { setStatus(err.message, "error"); });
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
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("btn-refresh-context").addEventListener("click", function () {
      if (state.selectedId) selectProject(state.selectedId);
    });

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape") $("project-form").classList.add("tone-hidden");
    });
  }

  wireUI();
  applyI18n();
  setStatus(client.t("Waiting for FDBase Shell bridge...", "正在连接 FDBase 主壳桥接通道..."));

  client.onReady(function () {
    applyI18n();
    setStatus("");
    loadProjects();
  });
})();
