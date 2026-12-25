(function () {
  "use strict";

  var Suite = window.FDBaseSuite;
  var client = Suite.createClient("workspace-meetings");
  var el = Suite.el;
  var clearNode = Suite.clearNode;

  var state = {
    meetings: [],
    selectedId: "",
    activeMeeting: null,
    activeNoteTab: "enhanced",
    attachments: [],
    localObjectUrl: ""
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
    $("app-title").textContent = client.t("Meetings", "协作会议");
    $("btn-new-meeting").textContent = client.t("New Meeting", "新建会议");
    $("lbl-meetings").textContent = client.t("Meetings", "会议列表");
    $("lbl-create-meeting").textContent = client.t("Create Meeting", "新建会议");
    $("btn-cancel-meeting").textContent = client.t("Close", "关闭");
    $("lbl-mt-title").textContent = client.t("Title", "会议标题");
    $("lbl-mt-source").textContent = client.t("Source", "来源");
    $("lbl-mt-notes").textContent = client.t("Initial Notes (Markdown)", "初始纪要（Markdown）");
    $("btn-submit-meeting").textContent = client.t("Create", "创建");
    $("btn-save-notes").textContent = client.t("Save Notes", "保存纪要");
    $("lbl-actions").textContent = client.t("Action Items", "行动项");
    $("btn-add-action").textContent = client.t("Add", "添加");
    $("lbl-audio").textContent = client.t("Audio & Attachments (Scoped Ticket)", "音频附件与签名播放");
    $("btn-ticket-upload").textContent = client.t("Issue Upload Ticket", "签发上传票据");
    $("btn-ticket-download").textContent = client.t("Issue Playback Ticket", "签发播放票据");
    var ctx = client.getContext();
    $("space-badge").textContent = ctx.spaceSlug ? ("/" + ctx.spaceSlug) : "";
  }

  function renderMeetingList() {
    var list = $("meeting-list");
    clearNode(list);
    $("meeting-count").textContent = String(state.meetings.length);
    if (!state.meetings.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No meetings yet", "暂无会议记录") }));
      return;
    }
    state.meetings.forEach(function (mt) {
      var active = mt.id === state.selectedId;
      list.appendChild(el("button", {
        type: "button",
        class: "tone-list-item" + (active ? " is-active" : ""),
        "aria-current": active ? "true" : "false",
        onClick: function () { selectMeeting(mt.id); }
      }, [
        el("div", { class: "tone-item-row" }, [
          el("span", { class: "tone-item-title", text: mt.title }),
          el("span", { class: "tone-badge", text: mt.status || "ready" })
        ]),
        el("span", { class: "tone-item-meta", text: (mt.source || "upload") + " · " + ((mt.action_items && mt.action_items.length) || 0) + " items" })
      ]));
    });
  }

  function syncNoteEditor() {
    var mt = state.activeMeeting;
    if (!mt) return;
    if (state.activeNoteTab === "enhanced") $("note-editor").value = mt.enhanced_md || "";
    else if (state.activeNoteTab === "notes") $("note-editor").value = mt.user_notes_md || "";
    else $("note-editor").value = mt.transcript_md || "";
  }

  function renderActionItems() {
    var mt = state.activeMeeting;
    var list = $("action-list");
    clearNode(list);
    var items = (mt && mt.action_items) || [];
    var doneCount = items.filter(function (i) { return Boolean(i.done); }).length;
    $("action-progress").textContent = doneCount + "/" + items.length;
    if (!items.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No action items", "暂无行动项") }));
      return;
    }
    items.forEach(function (item, idx) {
      var chk = el("input", {
        type: "checkbox",
        checked: Boolean(item.done),
        "aria-label": item.title,
        onChange: function () {
          var next = items.map(function (it, i) {
            return i === idx ? Object.assign({}, it, { done: chk.checked }) : it;
          });
          saveActionItems(next);
        }
      });
      list.appendChild(el("label", { class: "tone-check-row" }, [
        chk,
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title" + (item.done ? " tone-check-done" : ""), text: item.title }),
          item.owner ? el("span", { class: "tone-item-meta", text: item.owner }) : null
        ])
      ]));
    });
  }

  function renderAttachments() {
    var list = $("attachment-list");
    clearNode(list);
    if (!state.attachments.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No audio or file attachments", "暂无音频或附件") }));
      return;
    }
    state.attachments.forEach(function (att) {
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: att.filename }),
          el("span", { class: "tone-item-meta", text: (att.mime_type || "audio/mpeg") + " · " + (att.size_bytes || 0) + " B" })
        ]),
        el("span", { class: "tone-badge", text: att.kind || "audio" })
      ]));
    });
  }

  function renderDetail() {
    var mt = state.activeMeeting;
    if (!mt) {
      $("meeting-empty").classList.remove("tone-hidden");
      $("meeting-detail").classList.add("tone-hidden");
      return;
    }
    $("meeting-empty").classList.add("tone-hidden");
    $("meeting-detail").classList.remove("tone-hidden");
    $("detail-title").textContent = mt.title;
    $("detail-meta").textContent = (mt.source || "upload") + " · " + (mt.status || "ready");
    syncNoteEditor();
    renderActionItems();
    renderAttachments();
  }

  function saveActionItems(items) {
    if (!state.selectedId) return;
    client.api("PUT", "/meetings/" + encodeURIComponent(state.selectedId) + "/action-items", {
      body: { action_items: items }
    }).then(function (res) {
      state.activeMeeting = res.body;
      renderActionItems();
      setStatus(client.t("Action items updated", "行动项已更新"), "success");
    }).catch(function (err) { setStatus(err.message, "error"); });
  }

  function selectMeeting(id) {
    state.selectedId = id;
    renderMeetingList();
    $("ticket-preview").classList.add("tone-hidden");
    Promise.all([
      client.api("GET", "/meetings/" + encodeURIComponent(id)),
      client.api("GET", "/meetings/" + encodeURIComponent(id) + "/attachments")
    ]).then(function (results) {
      state.activeMeeting = results[0].body;
      state.attachments = (results[1].body && results[1].body.attachments) || [];
      renderDetail();
    }).catch(function (err) { setStatus(err.message, "error"); });
  }

  function loadMeetings() {
    var spaceSlug = client.getContext().spaceSlug || "";
    client.api("GET", "/meetings", { query: spaceSlug ? { space_slug: spaceSlug } : undefined })
      .then(function (res) {
        state.meetings = (res.body && res.body.meetings) || [];
        renderMeetingList();
        if (!state.selectedId && state.meetings.length > 0) {
          selectMeeting(state.meetings[0].id);
        } else {
          renderDetail();
        }
      })
      .catch(function (err) { setStatus(err.message, "error"); });
  }

  function issueTicket(operation, mimeType) {
    if (!state.selectedId) return Promise.resolve(null);
    return client.api("POST", "/meetings/" + encodeURIComponent(state.selectedId) + "/audio/ticket", {
      body: { operation: operation, mime_type: mimeType || "audio/mpeg" }
    }).then(function (res) {
      var data = res.body || {};
      $("ticket-preview").textContent = JSON.stringify({
        contract: data.contract,
        operation: data.claims && data.claims.operation,
        stream_url: data.attachment && data.attachment.stream_url,
        expires_at: data.claims && data.claims.expires_at
      }, null, 2);
      $("ticket-preview").classList.remove("tone-hidden");
      if (operation === "audio_download" && data.attachment && data.attachment.stream_url && !state.localObjectUrl) {
        $("audio-player").src = data.attachment.stream_url;
      }
      setStatus(client.t("Issued scoped audio ticket (" + operation + ")", "已签发音频流票据（" + operation + "）"), "success");
      return data;
    }).catch(function (err) { setStatus(err.message, "error"); return null; });
  }

  function wireUI() {
    $("btn-new-meeting").addEventListener("click", function () {
      $("meeting-form").classList.toggle("tone-hidden");
    });
    $("btn-cancel-meeting").addEventListener("click", function () {
      $("meeting-form").classList.add("tone-hidden");
    });
    $("meeting-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var title = $("mt-title").value.trim();
      if (!title) return;
      client.api("POST", "/meetings", {
        body: {
          space_slug: client.getContext().spaceSlug || "default",
          title: title,
          source: $("mt-source").value,
          user_notes_md: $("mt-notes").value
        }
      }).then(function (res) {
        $("mt-title").value = "";
        $("mt-notes").value = "";
        $("meeting-form").classList.add("tone-hidden");
        setStatus(client.t("Meeting created", "已创建会议"), "success");
        if (res.body && res.body.id) state.selectedId = res.body.id;
        loadMeetings();
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    var noteTabs = document.querySelectorAll("[data-note-tab]");
    for (var i = 0; i < noteTabs.length; i++) {
      noteTabs[i].addEventListener("click", function (ev) {
        var tab = ev.currentTarget.getAttribute("data-note-tab");
        if (state.activeMeeting) {
          if (state.activeNoteTab === "enhanced") state.activeMeeting.enhanced_md = $("note-editor").value;
          else if (state.activeNoteTab === "notes") state.activeMeeting.user_notes_md = $("note-editor").value;
          else state.activeMeeting.transcript_md = $("note-editor").value;
        }
        state.activeNoteTab = tab;
        for (var j = 0; j < noteTabs.length; j++) {
          noteTabs[j].setAttribute("aria-selected", noteTabs[j] === ev.currentTarget ? "true" : "false");
        }
        syncNoteEditor();
      });
    }

    $("btn-save-notes").addEventListener("click", function () {
      var mt = state.activeMeeting;
      if (!mt) return;
      var payload = {
        enhanced_md: mt.enhanced_md || "",
        user_notes_md: mt.user_notes_md || "",
        transcript_md: mt.transcript_md || ""
      };
      if (state.activeNoteTab === "enhanced") payload.enhanced_md = $("note-editor").value;
      else if (state.activeNoteTab === "notes") payload.user_notes_md = $("note-editor").value;
      else payload.transcript_md = $("note-editor").value;

      client.api("PATCH", "/meetings/" + encodeURIComponent(mt.id) + "/notes", { body: payload })
        .then(function (res) {
          state.activeMeeting = res.body;
          setStatus(client.t("Meeting notes saved", "会议纪要已保存"), "success");
        })
        .catch(function (err) { setStatus(err.message, "error"); });
    });

    $("action-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var mt = state.activeMeeting;
      var title = $("action-title").value.trim();
      if (!mt || !title) return;
      var next = ((mt.action_items || []).slice());
      next.push({ title: title, owner: $("action-owner").value.trim(), done: false });
      $("action-title").value = "";
      $("action-owner").value = "";
      saveActionItems(next);
    });

    $("btn-ticket-upload").addEventListener("click", function () { issueTicket("audio_upload"); });
    $("btn-ticket-download").addEventListener("click", function () { issueTicket("audio_download"); });

    $("audio-file").addEventListener("change", function (ev) {
      var file = ev.target.files && ev.target.files[0];
      if (!file || !state.selectedId) return;
      if (state.localObjectUrl) URL.revokeObjectURL(state.localObjectUrl);
      state.localObjectUrl = URL.createObjectURL(file);
      $("audio-player").src = state.localObjectUrl;
      issueTicket("audio_upload", file.type || "audio/mpeg").then(function () {
        return client.api("POST", "/meetings/" + encodeURIComponent(state.selectedId) + "/attachments", {
          body: {
            filename: file.name,
            mime_type: file.type || "audio/mpeg",
            size_bytes: file.size,
            kind: "audio"
          }
        });
      }).then(function () {
        selectMeeting(state.selectedId);
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape") $("meeting-form").classList.add("tone-hidden");
    });
  }

  wireUI();
  applyI18n();
  setStatus(client.t("Waiting for FDBase Shell bridge...", "正在连接 FDBase 主壳桥接通道..."));

  client.onReady(function () {
    applyI18n();
    setStatus("");
    loadMeetings();
  });
})();
