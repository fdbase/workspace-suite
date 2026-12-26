(function () {
  "use strict";

  var Suite = window.FDBaseSuite;
  var client = Suite.createClient("workspace-hub-chat");
  var el = Suite.el;
  var clearNode = Suite.clearNode;

  var state = {
    groups: [],
    conversations: [],
    agents: [],
    selectedId: "",
    activeConv: null,
    participants: [],
    unreadCount: 0,
    totalUnread: 0,
    visibilityScope: null,
    messages: [],
    pinnedOnly: false,
    threadRootId: 0,
    threadReplies: [],
    lastEventId: 0,
    pollTimer: null
  };

  function $(id) { return document.getElementById(id); }

  function setStatus(msg, kind) {
    client.renderStatus($("status-banner"), msg, kind);
  }

  function renderRunOutput(summaryText, rawObj) {
    var box = $("agent-run-output");
    if (!box) return;
    clearNode(box);
    box.appendChild(el("div", { class: "tone-item-meta", text: summaryText }));
    if (rawObj !== undefined && rawObj !== null) {
      box.appendChild(el("details", { class: "tone-details" }, [
        el("summary", { text: client.t("Technical details", "查看技术详情") }),
        el("pre", { class: "tone-code-block", text: JSON.stringify(rawObj, null, 2) })
      ]));
    }
    box.classList.remove("tone-hidden");
  }

  function formatMsgTime(ts) {
    if (!ts) return "";
    try {
      return new Date(ts).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    } catch (_e) {
      return "";
    }
  }

  function applyI18n() {
    $("app-title").textContent = client.t("Hub Chat", "协作频道");
    $("btn-search").textContent = client.t("Search", "搜索");
    $("btn-import").textContent = client.t("Import", "导入");
    $("btn-mark-read").textContent = client.t("Mark Read", "全部已读");
    $("btn-new-conv").textContent = client.t("New Channel / Room", "新建频道 / 协作室");
    $("lbl-groups").textContent = client.t("Groups", "频道分组");
    $("lbl-convs").textContent = client.t("Channels & DMs", "频道与私聊");
    $("lbl-agents-sidebar").textContent = client.t("Agent Profiles", "智能体角色");
    $("lbl-create-conv").textContent = client.t("Create Channel or Room", "新建频道、私聊或协作室");
    $("btn-cancel-conv").textContent = client.t("Close", "关闭");
    $("lbl-conv-title").textContent = client.t("Title", "名称");
    $("lbl-conv-kind").textContent = client.t("Kind", "类型");
    $("lbl-conv-vis").textContent = client.t("Visibility", "可见性");
    $("lbl-conv-mode").textContent = client.t("Room Mode", "协作模式");
    $("lbl-conv-policy").textContent = client.t("Posting Policy", "发言策略");
    $("lbl-conv-group").textContent = client.t("Group", "分组");
    $("btn-submit-conv").textContent = client.t("Create", "创建");
    $("btn-send-msg").textContent = client.t("Send", "发送");
    $("lbl-agent-run").textContent = client.t("Multi-Agent Collaboration", "多智能体协作台");
    $("btn-trigger-agent").textContent = client.t("Ask Agent", "单智能体回复");
    $("btn-room-turn").textContent = client.t("Run Collaboration", "执行多智能体协作");
    $("btn-promote-kb").textContent = client.t("Promote KB", "沉淀知识库");
    $("btn-compact").textContent = client.t("Compact", "压缩摘要");
    $("btn-stop-room").textContent = client.t("Stop", "急停");
    $("btn-toggle-parts").textContent = client.t("Participants", "成员");
    $("btn-load-earlier").textContent = client.t("Load Earlier", "加载更早");
    $("btn-filter-pinned").textContent = state.pinnedOnly ? client.t("Show All", "显示全部") : client.t("Pinned Only", "仅看置顶");
    var ctx = client.getContext();
    $("space-badge").textContent = ctx.spaceSlug ? ("/" + ctx.spaceSlug) : "";
    $("live-sync-badge").textContent = state.selectedId
      ? client.t("Live", "实时同步")
      : client.t("Idle", "未连接");
  }

  function renderGroups() {
    var list = $("group-list");
    var sel = $("conv-group");
    clearNode(list);
    clearNode(sel);
    sel.appendChild(el("option", { value: "", text: client.t("(No Group)", "（无分组）") }));
    state.groups.forEach(function (g) {
      sel.appendChild(el("option", { value: g.id, text: g.name }));
      list.appendChild(el("div", { class: "tone-item-row" }, [
        el("span", { class: "tone-item-meta", text: g.name }),
        el("span", { class: "tone-badge", text: g.slug })
      ]));
    });
  }

  function renderConversations() {
    var list = $("conv-list");
    clearNode(list);
    $("conv-count").textContent = String(state.conversations.length);
    $("total-unread-badge").textContent = state.totalUnread + " " + client.t("unread", "未读");
    if (!state.conversations.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No channels or DMs yet", "暂无频道或私聊") }));
      return;
    }
    state.conversations.forEach(function (conv) {
      var active = conv.id === state.selectedId;
      var prefix = conv.kind === "dm" ? "@ " : "# ";
      var msgCount = conv.last_seq || 0;
      list.appendChild(el("button", {
        type: "button",
        class: "tone-list-item" + (active ? " is-active" : ""),
        "aria-current": active ? "true" : "false",
        onClick: function () { selectConversation(conv.id); }
      }, [
        el("div", { class: "tone-item-row" }, [
          el("span", { class: "tone-item-title", text: (conv.pinned ? "* " : "") + prefix + conv.title }),
          el("span", { class: "tone-badge", text: msgCount + " " + client.t("msgs", "条") })
        ]),
        el("span", {
          class: "tone-item-meta",
          text: (conv.kind || "channel") + " · " + (conv.mode || "direct") + " · " + (conv.visibility || "private")
        })
      ]));
    });
  }

  function renderAgents() {
    var sel = $("agent-select");
    var list = $("agent-list");
    clearNode(sel);
    clearNode(list);
    $("agent-count").textContent = state.agents.length + " " + client.t("agents", "个智能体");
    if (!state.agents.length) {
      sel.appendChild(el("option", { value: "", text: client.t("Default Agent", "默认智能体") }));
      list.appendChild(el("div", { class: "tone-item-meta", text: client.t("No agent profiles yet", "暂无智能体配置") }));
      return;
    }
    state.agents.forEach(function (ag) {
      sel.appendChild(el("option", { value: ag.slug, text: ag.name + " (@" + ag.slug + ")" }));
      list.appendChild(el("div", { class: "tone-item-row" }, [
        el("span", { class: "tone-item-title", text: "@" + ag.slug }),
        el("span", { class: "tone-badge tone-badge-ai", text: ag.engine || "default" })
      ]));
    });
  }

  function renderParticipants() {
    var list = $("participants-list");
    clearNode(list);
    if (!state.participants.length) {
      list.appendChild(el("div", { class: "tone-item-meta", text: client.t("No participants recorded", "暂无成员记录") }));
      return;
    }
    state.participants.forEach(function (p) {
      list.appendChild(el("div", { class: "tone-item-row" }, [
        el("span", { class: "tone-item-meta", text: (p.display_name || p.subject_id) + " (" + (p.subject_type || "user") + ")" }),
        el("span", { class: "tone-badge", text: (p.role || "member") + " · " + (p.status || "active") })
      ]));
    });
  }

  function toggleReaction(msgId, emoji) {
    if (!state.selectedId) return;
    client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/messages/" + msgId + "/reactions", {
      body: { emoji: emoji }
    }).then(function () {
      refreshMessages();
    }).catch(function (err) { setStatus(err, "error"); });
  }

  function togglePin(msg) {
    if (!state.selectedId) return;
    client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/messages/" + msg.id + "/pin", {
      body: { pinned: !msg.pinned }
    }).then(function () {
      refreshMessages();
    }).catch(function (err) { setStatus(err, "error"); });
  }

  function retractMessage(msgId) {
    if (!state.selectedId) return;
    client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/messages/" + msgId + "/retract", {})
      .then(function () {
        setStatus(client.t("Message retracted", "消息已撤回"), "success");
        refreshMessages();
      }).catch(function (err) { setStatus(err, "error"); });
  }

  function openThread(rootId) {
    state.threadRootId = rootId;
    $("thread-panel").classList.remove("tone-hidden");
    $("thread-title").textContent = client.t("Thread Replies", "话题讨论");
    client.api("GET", "/conversations/" + encodeURIComponent(state.selectedId) + "/threads/" + rootId)
      .then(function (res) {
        var body = res.body || {};
        state.threadReplies = body.replies || [];
        renderThread(body.root || null);
      }).catch(function (err) { setStatus(err, "error"); });
  }

  function renderThread(rootMsg) {
    var list = $("thread-list");
    clearNode(list);
    if (rootMsg) {
      var rootMeta = [client.t("Original", "原消息"), rootMsg.sender_name || rootMsg.sender_id || rootMsg.sender_type || "user"];
      var rootTime = formatMsgTime(rootMsg.created_at);
      if (rootTime) rootMeta.push(rootTime);
      list.appendChild(el("div", { class: "tone-msg-bubble" }, [
        el("div", { class: "tone-item-meta", text: rootMeta.join(" · ") }),
        el("div", { text: rootMsg.content_md || "" })
      ]));
    }
    if (!state.threadReplies.length) {
      list.appendChild(el("div", { class: "tone-item-meta", text: client.t("No replies yet", "暂无回复") }));
      return;
    }
    state.threadReplies.forEach(function (r) {
      var replyMeta = [r.sender_name || r.sender_id || r.sender_type || "user"];
      var rTime = formatMsgTime(r.created_at);
      if (rTime) replyMeta.push(rTime);
      list.appendChild(el("div", { class: "tone-msg-bubble" }, [
        el("div", { class: "tone-item-meta", text: replyMeta.join(" · ") }),
        el("div", { text: r.content_md || "" })
      ]));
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
      var metaParts = [];
      var mTime = formatMsgTime(m.created_at);
      if (mTime) metaParts.push(mTime);
      if (m.status && m.status !== "complete") metaParts.push(m.status);
      if (m.edited_at) metaParts.push(client.t("edited", "已编辑"));
      if (m.pinned) metaParts.push(client.t("pinned", "已置顶"));

      var reactionBar = el("div", { class: "tone-inline" });
      var existingReactions = m.reactions || {};
      ["+1", "ok", "fire"].forEach(function (emoji) {
        var cnt = (existingReactions[emoji] || []).length;
        reactionBar.appendChild(el("button", {
          type: "button",
          class: "tone-btn tone-btn-sm",
          text: emoji + (cnt > 0 ? (" " + cnt) : ""),
          onClick: function () { toggleReaction(m.id, emoji); }
        }));
      });
      reactionBar.appendChild(el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: client.t("Thread", "回复") + (m.reply_count ? (" (" + m.reply_count + ")") : ""),
        onClick: function () { openThread(m.id); }
      }));
      reactionBar.appendChild(el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: m.pinned ? client.t("Unpin", "取消置顶") : client.t("Pin", "置顶"),
        onClick: function () { togglePin(m); }
      }));
      if (m.status !== "redacted") {
        reactionBar.appendChild(el("button", {
          type: "button",
          class: "tone-btn tone-btn-sm",
          text: client.t("Retract", "撤回"),
          onClick: function () { retractMessage(m.id); }
        }));
      }

      list.appendChild(el("div", { class: "tone-msg-bubble" + (isAgent ? " is-agent" : "") }, [
        el("div", { class: "tone-item-row" }, [
          el("span", { class: "tone-item-title", text: (isAgent ? "@" : "") + (m.sender_name || m.sender_id || m.sender_type || "user") }),
          metaParts.length ? el("span", { class: "tone-item-meta", text: metaParts.join(" · ") }) : null
        ]),
        el("div", { text: m.content_md || "" }),
        reactionBar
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
    $("mode-badge").textContent = conv.mode || "direct";
    $("policy-badge").textContent = conv.posting_policy || "everyone";
    $("unread-badge").textContent = state.unreadCount + " " + client.t("unread", "未读");
    var guardText = "";
    if (state.visibilityScope) {
      var principals = state.visibilityScope.effective_principals || [];
      guardText = principals.length
        ? client.t("Visible to " + principals.length + " member(s)", "当前对 " + principals.length + " 位成员可见")
        : client.t("Workspace visibility policy active", "已启用空间可见性保护");
    }
    $("detail-guard").textContent = guardText;
    if (conv.mode && conv.mode !== "direct") {
      $("room-mode-select").value = conv.mode;
    }
    renderParticipants();
    renderMessages();
  }

  function refreshMessages(extraQuery) {
    if (!state.selectedId) return Promise.resolve();
    var q = extraQuery || {};
    if (state.pinnedOnly) q.pinned_only = "true";
    return client.api("GET", "/conversations/" + encodeURIComponent(state.selectedId) + "/messages", { query: q })
      .then(function (res) {
        state.messages = (res.body && res.body.messages) || [];
        renderMessages();
      });
  }

  function startEventPoll() {
    if (state.pollTimer) {
      clearInterval(state.pollTimer);
      state.pollTimer = null;
    }
    if (!state.selectedId) {
      $("live-sync-badge").textContent = client.t("Idle", "未连接");
      return;
    }
    $("live-sync-badge").textContent = client.t("Live", "实时同步");
    state.pollTimer = setInterval(function () {
      if (!state.selectedId || !client.isConnected()) return;
      client.api("GET", "/conversations/" + encodeURIComponent(state.selectedId) + "/events", {
        query: { format: "json", last_event_id: String(state.lastEventId || 0) }
      }).then(function (res) {
        var body = res.body || {};
        if (body.last_event_id && body.last_event_id > state.lastEventId) {
          state.lastEventId = body.last_event_id;
          $("live-sync-badge").textContent = client.t("Live", "实时同步");
        }
        if (body.events && body.events.length > 0) {
          refreshMessages();
        }
      }).catch(function () {
        // transient poll error ignored until next tick
      });
    }, 4000);
  }

  function selectConversation(id) {
    state.selectedId = id;
    state.lastEventId = 0;
    state.threadRootId = 0;
    $("thread-panel").classList.add("tone-hidden");
    $("agent-run-output").classList.add("tone-hidden");
    renderConversations();
    var base = "/conversations/" + encodeURIComponent(id);
    Promise.all([
      client.api("GET", base),
      client.api("GET", base + "/messages", { query: state.pinnedOnly ? { pinned_only: "true" } : undefined })
    ]).then(function (results) {
      var info = results[0].body || {};
      state.activeConv = info.conversation || null;
      state.unreadCount = info.unread_count || 0;
      state.participants = info.participants || [];
      state.visibilityScope = info.visibility_scope || null;
      state.messages = (results[1].body && results[1].body.messages) || [];
      renderDetail();
      startEventPoll();
    }).catch(function (err) { setStatus(err, "error"); });
  }

  function loadAll() {
    var spaceSlug = client.getContext().spaceSlug || "";
    var query = spaceSlug ? { space_slug: spaceSlug } : undefined;
    Promise.all([
      client.api("GET", "/conversations", { query: query }),
      client.api("GET", "/agents", { query: query }),
      client.api("GET", "/groups", { query: query }).catch(function () { return { body: { groups: [] } }; }),
      client.api("GET", "/conversations/unread-summary", { query: query }).catch(function () { return { body: { total_unread: 0 } }; })
    ]).then(function (results) {
      state.conversations = (results[0].body && results[0].body.conversations) || [];
      state.agents = (results[1].body && results[1].body.agents) || [];
      state.groups = (results[2].body && results[2].body.groups) || [];
      state.totalUnread = (results[3].body && results[3].body.total_unread) || 0;
      renderGroups();
      renderConversations();
      renderAgents();
      if (!state.selectedId && state.conversations.length > 0) {
        selectConversation(state.conversations[0].id);
      } else if (state.selectedId) {
        selectConversation(state.selectedId);
      } else {
        renderDetail();
      }
    }).catch(function (err) { setStatus(err, "error"); });
  }

  function applyDeepLink(ctx) {
    if (!ctx) return;
    if (ctx.routeTargetId && ctx.routeTargetId !== state.selectedId) {
      selectConversation(ctx.routeTargetId);
    }
    if (ctx.routeSubTarget) {
      var subNum = parseInt(ctx.routeSubTarget, 10);
      if (subNum > 0 && state.selectedId) {
        openThread(subNum);
      }
    }
  }

  function wireUI() {
    $("btn-new-conv").addEventListener("click", function () {
      $("conv-form").classList.toggle("tone-hidden");
    });
    $("btn-cancel-conv").addEventListener("click", function () {
      $("conv-form").classList.add("tone-hidden");
    });
    $("btn-import").addEventListener("click", function () {
      $("import-form").classList.toggle("tone-hidden");
    });
    $("btn-cancel-import").addEventListener("click", function () {
      $("import-form").classList.add("tone-hidden");
    });
    $("btn-new-group").addEventListener("click", function () {
      $("group-form").classList.toggle("tone-hidden");
    });
    $("btn-new-agent").addEventListener("click", function () {
      $("agent-profile-form").classList.toggle("tone-hidden");
    });
    $("btn-toggle-parts").addEventListener("click", function () {
      $("participants-panel").classList.toggle("tone-hidden");
    });
    $("btn-close-thread").addEventListener("click", function () {
      $("thread-panel").classList.add("tone-hidden");
      state.threadRootId = 0;
    });
    $("btn-close-search").addEventListener("click", function () {
      $("search-results-panel").classList.add("tone-hidden");
    });

    $("group-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var name = $("group-name").value.trim();
      if (!name) return;
      client.api("POST", "/groups", {
        body: { space_slug: client.getContext().spaceSlug || "default", name: name }
      }).then(function () {
        $("group-name").value = "";
        $("group-form").classList.add("tone-hidden");
        setStatus(client.t("Group created", "已创建分组"), "success");
        loadAll();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("agent-profile-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var slug = $("agent-prof-slug").value.trim();
      var name = $("agent-prof-name").value.trim();
      if (!slug || !name) return;
      client.api("POST", "/agents", {
        body: {
          space_slug: client.getContext().spaceSlug || "default",
          slug: slug,
          name: name,
          persona_md: $("agent-prof-persona").value.trim()
        }
      }).then(function () {
        $("agent-prof-slug").value = "";
        $("agent-prof-name").value = "";
        $("agent-prof-persona").value = "";
        $("agent-profile-form").classList.add("tone-hidden");
        setStatus(client.t("Agent profile saved", "已保存智能体配置"), "success");
        loadAll();
      }).catch(function (err) { setStatus(err, "error"); });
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
          visibility: $("conv-vis").value,
          mode: $("conv-mode").value,
          posting_policy: $("conv-policy").value,
          group_id: $("conv-group").value || ""
        }
      }).then(function (res) {
        $("conv-title").value = "";
        $("conv-form").classList.add("tone-hidden");
        setStatus(client.t("Conversation created", "已创建会话"), "success");
        if (res.body && res.body.id) state.selectedId = res.body.id;
        loadAll();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("import-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var content = $("import-content").value.trim();
      if (!content) return;
      client.api("POST", "/conversations/import", {
        body: {
          space_slug: client.getContext().spaceSlug || "default",
          title: $("import-title").value.trim() || "Imported History",
          format: $("import-format").value,
          content: content
        }
      }).then(function (res) {
        $("import-content").value = "";
        $("import-form").classList.add("tone-hidden");
        setStatus(client.t("Imported messages: ", "已导入消息数：") + ((res.body && res.body.imported) || 0), "success");
        if (res.body && res.body.conversation && res.body.conversation.id) {
          state.selectedId = res.body.conversation.id;
        }
        loadAll();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("search-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var q = $("search-input").value.trim();
      if (!q) return;
      client.api("GET", "/search", {
        query: { q: q, space_slug: client.getContext().spaceSlug || "" }
      }).then(function (res) {
        var hits = (res.body && res.body.hits) || [];
        var list = $("search-results-list");
        clearNode(list);
        $("search-results-panel").classList.remove("tone-hidden");
        if (!hits.length) {
          list.appendChild(el("div", { class: "tone-item-meta", text: client.t("No matches found", "无匹配结果") }));
          return;
        }
        hits.forEach(function (h) {
          var id = (h.uri || "").split("/").pop();
          list.appendChild(el("button", {
            type: "button",
            class: "tone-list-item",
            onClick: function () {
              $("search-results-panel").classList.add("tone-hidden");
              if (id) selectConversation(id);
            }
          }, [
            el("span", { class: "tone-item-title", text: h.title || h.uri }),
            el("span", { class: "tone-item-meta", text: h.snippet || h.space_slug || "" })
          ]));
        });
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("msg-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) return;
      var text = $("msg-input").value.trim();
      if (!text) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/messages", {
        body: { content_md: text }
      }).then(function () {
        $("msg-input").value = "";
        selectConversation(state.selectedId);
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("thread-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId || !state.threadRootId) return;
      var text = $("thread-input").value.trim();
      if (!text) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/messages", {
        body: { content_md: text, parent_message_id: state.threadRootId }
      }).then(function () {
        $("thread-input").value = "";
        openThread(state.threadRootId);
        refreshMessages();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("participant-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) return;
      var subId = $("part-subject-id").value.trim();
      if (!subId) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/participants", {
        body: { subject_type: "user", subject_id: subId, role: $("part-role").value }
      }).then(function () {
        $("part-subject-id").value = "";
        setStatus(client.t("Participant added", "已添加成员"), "success");
        selectConversation(state.selectedId);
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-mark-read").addEventListener("click", function () {
      if (!state.selectedId || !state.activeConv) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/read", {
        body: { last_read_seq: state.activeConv.last_seq || 0 }
      }).then(function (res) {
        state.unreadCount = (res.body && res.body.unread_count) || 0;
        renderDetail();
        setStatus(client.t("Marked conversation read", "已标记为已读"), "success");
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-filter-pinned").addEventListener("click", function () {
      state.pinnedOnly = !state.pinnedOnly;
      applyI18n();
      refreshMessages();
    });

    $("btn-load-earlier").addEventListener("click", function () {
      if (!state.selectedId || !state.messages.length) return;
      var firstSeq = state.messages[0].seq || 0;
      if (firstSeq <= 1) return;
      client.api("GET", "/conversations/" + encodeURIComponent(state.selectedId) + "/messages", {
        query: { before_seq: String(firstSeq), limit: "50" }
      }).then(function (res) {
        var older = (res.body && res.body.messages) || [];
        if (older.length) {
          state.messages = older.concat(state.messages);
          renderMessages();
        }
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-promote-kb").addEventListener("click", function () {
      if (!state.selectedId) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/promote-kb", { body: {} })
        .then(function (res) {
          var body = res.body || {};
          renderRunOutput(
            body.document_md ? client.t("Knowledge document generated.", "知识库文档已生成。") : client.t("Promoted to knowledge base.", "已沉淀至知识库。"),
            body
          );
          setStatus(client.t("Promoted to KB document", "已沉淀为知识库文档"), "success");
        }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-compact").addEventListener("click", function () {
      if (!state.selectedId) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/compact", { body: { keep_recent: 10 } })
        .then(function (res) {
          var body = res.body || {};
          renderRunOutput(
            client.t("Conversation context compacted.", "已完成会话上下文压缩。"),
            body
          );
          setStatus(client.t("Conversation compacted", "已完成上下文压缩"), "success");
        }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-stop-room").addEventListener("click", function () {
      if (!state.selectedId) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/room-stop", { body: { reason: "ui_emergency_stop" } })
        .then(function (res) {
          renderRunOutput(
            client.t("Collaboration stopped.", "已停止当前协作室运行。"),
            res.body || {}
          );
          setStatus(client.t("Emergency stop executed", "已触发协作室急停"), "success");
        }).catch(function (err) { setStatus(err, "error"); });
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
        var body = res.body || {};
        renderRunOutput(
          body.summary || client.t("Agent run completed.", "智能体回复已完成。"),
          body
        );
        setStatus(client.t("Agent run triggered", "已触发智能体回复"), "success");
        selectConversation(state.selectedId);
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-room-turn").addEventListener("click", function () {
      if (!state.selectedId) return;
      var prompt = $("agent-prompt").value.trim();
      if (!prompt) return;
      client.api("POST", "/conversations/" + encodeURIComponent(state.selectedId) + "/room-turn", {
        body: {
          content: prompt,
          mode: $("room-mode-select").value,
          rounds: parseInt($("room-rounds-select").value, 10) || 1
        }
      }).then(function (res) {
        $("agent-prompt").value = "";
        var body = res.body || {};
        renderRunOutput(
          body.summary || client.t("Multi-agent collaboration round completed.", "多智能体协作回合已完成。"),
          body
        );
        setStatus(client.t("Multi-agent room turn completed", "多智能体协作回合完成"), "success");
        selectConversation(state.selectedId);
      }).catch(function (err) { setStatus(err, "error"); });
    });

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape") {
        $("conv-form").classList.add("tone-hidden");
        $("import-form").classList.add("tone-hidden");
        $("group-form").classList.add("tone-hidden");
        $("agent-profile-form").classList.add("tone-hidden");
        $("search-results-panel").classList.add("tone-hidden");
      }
    });
  }

  wireUI();
  applyI18n();
  setStatus(client.t("Connecting to workspace...", "正在连接工作台..."));

  client.onLocaleChange(function () {
    applyI18n();
    renderGroups();
    renderConversations();
    renderAgents();
    renderDetail();
  });

  client.onRouteChange(function (ctx, prev) {
    applyI18n();
    if (!prev || ctx.spaceSlug !== prev.spaceSlug) {
      state.selectedId = ctx.routeTargetId || "";
      state.activeConv = null;
      loadAll();
      return;
    }
    applyDeepLink(ctx);
  });

  client.onReady(function (ctx) {
    applyI18n();
    setStatus("");
    if (ctx && ctx.routeTargetId) {
      state.selectedId = ctx.routeTargetId;
    }
    loadAll();
  });
})();
