(function () {
  "use strict";

  var Suite = window.FDBaseSuite;
  var client = Suite.createClient("workspace-hub-chat");
  var el = Suite.el;
  var clearNode = Suite.clearNode;

  var state = {
    conversations: [],
    agents: [],
    selectedId: "",
    activeConv: null,
    unreadCount: 0,
    visibilityScope: null,
    messages: []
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
    $("app-title").textContent = client.t("Hub Chat", "协作频道");
    $("btn-mark-read").textContent = client.t("Mark Read", "全部已读");
    $("btn-new-conv").textContent = client.t("New Channel / DM", "新建频道 / 私聊");
    $("lbl-convs").textContent = client.t("Channels & DMs", "频道与私聊");
    $("lbl-create-conv").textContent = client.t("Create Channel or DM", "新建频道或私聊");
    $("btn-cancel-conv").textContent = client.t("Close", "关闭");
    $("lbl-conv-title").textContent = client.t("Title", "名称");
    $("lbl-conv-kind").textContent = client.t("Kind", "类型");
    $("lbl-conv-vis").textContent = client.t("Visibility", "可见性");
    $("btn-submit-conv").textContent = client.t("Create", "创建");
    $("btn-send-msg").textContent = client.t("Send", "发送");
    $("lbl-agent-run").textContent = client.t("Headless Agent Orchestration", "多 Agent 编排触发");
    $("btn-trigger-agent").textContent = client.t("Trigger Agent", "触发 Agent");
    var ctx = client.getContext();
    $("space-badge").textContent = ctx.spaceSlug ? ("/" + ctx.spaceSlug) : "";
  }

  function renderConversations() {
    var list = $("conv-list");
    clearNode(list);
    $("conv-count").textContent = String(state.conversations.length);
    if (!state.conversations.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No channels or DMs yet", "暂无频道或私聊") }));
      return;
    }
    state.conversations.forEach(function (conv) {
      var active = conv.id === state.selectedId;
      var prefix = conv.kind === "dm" ? "@ " : "# ";
      list.appendChild(el("button", {
        type: "button",
        class: "tone-list-item" + (active ? " is-active" : ""),
        "aria-current": active ? "true" : "false",
        onClick: function () { selectConversation(conv.id); }
      }, [
        el("div", { class: "tone-item-row" }, [
          el("span", { class: "tone-item-title", text: prefix + conv.title }),
          el("span", { class: "tone-badge", text: "seq " + (conv.last_seq || 0) })
        ]),
        el("span", { class: "tone-item-meta", text: (conv.kind || "channel") + " · " + (conv.visibility || "private") })
      ]));
    });
  }

  function renderAgents() {
    var sel = $("agent-select");
    clearNode(sel);
    $("agent-count").textContent = state.agents.length + " " + client.t("agents", "个 Agent");
    if (!state.agents.length) {
      sel.appendChild(el("option", { value: "", text: client.t("Default Agent (pi)", "默认 Agent (pi)") }));
      return;
    }
    state.agents.forEach(function (ag) {
      sel.appendChild(el("option", { value: ag.slug, text: ag.name + " (" + ag.slug + ")" }));
    });
  }

  function renderMessages() {
    var list = $("message-list");
    clearNode(list);
    if (!state.messages.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No messages in this conversation", "暂无消息") }));
      return;
    }
    state.messages.forEach(function (m) {
      var isAgent = m.sender_type === "agent";
      list.appendChild(el("div", { class: "tone-msg-bubble" + (isAgent ? " is-agent" : "") }, [
        el("div", { class: "tone-item-row" }, [
          el("span", { class: "tone-item-title", text: (isAgent ? "@agent:" : "") + (m.sender_id || m.sender_type || "user") }),
          el("span", { class: "tone-item-meta", text: "#" + m.seq + " · " + (m.status || "complete") })
        ]),
        el("div", { text: m.content_md || "" })
      ]));
    });
  }

  function renderDetail() {
    var conv = state.activeConv;
    if (!conv) {
      $("conv-empty").classList.remove("tone-hidden");
      $("conv-detail").classList.add("tone-hidden");
      return;
    }
    $("conv-empty").classList.add("tone-hidden");
    $("conv-detail").classList.remove("tone-hidden");
    $("detail-title").textContent = conv.title;
    $("vis-badge").textContent = conv.visibility || "private";
    $("unread-badge").textContent = state.unreadCount + " " + client.t("unread", "未读");
    var guard = state.visibilityScope ? (state.visibilityScope.guard_policy + " [" + (state.visibilityScope.effective_principals || []).join(", ") + "]") : "";
    $("detail-guard").textContent = guard;
    renderMessages();
  }

  function selectConversation(id) {
    state.selectedId = id;
    renderConversations();
    $("agent-run-output").classList.add("tone-hidden");
    var base = "/conversations/" + encodeURIComponent(id);
    Promise.all([
      client.api("GET", base),
      client.api("GET", base + "/messages")
    ]).then(function (results) {
      var info = results[0].body || {};
      state.activeConv = info.conversation || null;
      state.unreadCount = info.unread_count || 0;
      state.visibilityScope = info.visibility_scope || null;
      state.messages = (results[1].body && results[1].body.messages) || [];
      renderDetail();
    }).catch(function (err) { setStatus(err.message, "error"); });
  }

  function loadAll() {
    var spaceSlug = client.getContext().spaceSlug || "";
    var query = spaceSlug ? { space_slug: spaceSlug } : undefined;
    Promise.all([
      client.api("GET", "/conversations", { query: query }),
      client.api("GET", "/agents", { query: query })
    ]).then(function (results) {
      state.conversations = (results[0].body && results[0].body.conversations) || [];
      state.agents = (results[1].body && results[1].body.agents) || [];
      renderConversations();
      renderAgents();
      if (!state.selectedId && state.conversations.length > 0) {
        selectConversation(state.conversations[0].id);
      } else {
        renderDetail();
      }
    }).catch(function (err) { setStatus(err.message, "error"); });
  }

  function wireUI() {
    $("btn-new-conv").addEventListener("click", function () {
      $("conv-form").classList.toggle("tone-hidden");
    });
    $("btn-cancel-conv").addEventListener("click", function () {
      $("conv-form").classList.add("tone-hidden");
    });
    $("conv-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var title = $("conv-title").value.trim();
      if (!title) return;
      client.api("POST", "/conversations", {
        body: {
          space_slug: client.getContext().spaceSlug || "default",
          title: title,
          kind: $("conv-kind").value,
          visibility: $("conv-vis").value
        }
      }).then(function (res) {
        $("conv-title").value = "";
        $("conv-form").classList.add("tone-hidden");
        setStatus(client.t("Conversation created", "已创建会话"), "success");
        if (res.body && res.body.id) state.selectedId = res.body.id;
        loadAll();
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("msg-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) return;
      var text = $("msg-input").value.trim();
      if (!text) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/messages", {
        body: { sender_type: "user", content_md: text }
      }).then(function () {
        $("msg-input").value = "";
        selectConversation(state.selectedId);
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("btn-mark-read").addEventListener("click", function () {
      if (!state.selectedId || !state.activeConv) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/read", {
        body: { last_read_seq: state.activeConv.last_seq || 0 }
      }).then(function (res) {
        state.unreadCount = (res.body && res.body.unread_count) || 0;
        renderDetail();
        setStatus(client.t("Marked conversation read", "已标记为已读"), "success");
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("agent-run-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) return;
      var prompt = $("agent-prompt").value.trim();
      if (!prompt) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/trigger-run", {
        body: { agent_slug: $("agent-select").value || "", prompt: prompt }
      }).then(function (res) {
        $("agent-prompt").value = "";
        $("agent-run-output").textContent = JSON.stringify(res.body, null, 2);
        $("agent-run-output").classList.remove("tone-hidden");
        setStatus(client.t("Agent run triggered", "已触发 Agent 编排运行"), "success");
        selectConversation(state.selectedId);
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape") $("conv-form").classList.add("tone-hidden");
    });
  }

  wireUI();
  applyI18n();
  setStatus(client.t("Waiting for FDBase Shell bridge...", "正在连接 FDBase 主壳桥接通道..."));

  client.onReady(function () {
    applyI18n();
    setStatus("");
    loadAll();
  });
})();
