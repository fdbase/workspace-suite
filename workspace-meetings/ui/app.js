(function () {
  "use strict";

  var Suite = window.FDBaseSuite;
  var client = Suite.createClient("workspace-meetings");
  var el = Suite.el;
  var clearNode = Suite.clearNode;

  var state = {
    meetings: [],
    rules: [],
    selectedId: "",
    activeMeeting: null,
    activeNoteTab: "enhanced",
    attachments: [],
    localObjectUrl: "",
    searchQuery: ""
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
    $("btn-toggle-rules").textContent = client.t("Rules & Recipes", "模板与 Recipe");
    $("lbl-meetings").textContent = client.t("Meetings", "会议列表");
    $("lbl-rules").textContent = client.t("Templates & Recipes", "场景模板与跨会 Recipe");
    $("btn-run-recipe").textContent = client.t("Run Recipe", "运行 Recipe");
    $("btn-close-rules").textContent = client.t("Close", "关闭");
    $("btn-create-rule").textContent = client.t("Save Rule", "保存规则");
    $("lbl-create-meeting").textContent = client.t("Create Meeting", "新建会议");
    $("btn-cancel-meeting").textContent = client.t("Close", "关闭");
    $("lbl-mt-title").textContent = client.t("Title", "会议标题");
    $("lbl-mt-source").textContent = client.t("Source", "来源");
    $("lbl-mt-notes").textContent = client.t("Initial Notes (Markdown)", "初始纪要（Markdown）");
    $("lbl-mt-consent").textContent = client.t("Recording consent acknowledged", "已确认录音合规告知");
    $("lbl-mt-enhance").textContent = client.t("Auto-enhance on create", "创建后自动增强纪要");
    $("btn-submit-meeting").textContent = client.t("Create", "创建");
    $("btn-enhance").textContent = client.t("Enhance", "AI 增强纪要");
    $("btn-delete-meeting").textContent = client.t("Delete", "删除");
    $("btn-save-notes").textContent = client.t("Save Notes", "保存纪要");
    $("lbl-chapters").textContent = client.t("Chapters & Keywords", "智能章节与关键词");
    $("lbl-speakers").textContent = client.t("Speakers & Transcript Segments", "发言人与逐字稿精修");
    $("btn-rename-speaker").textContent = client.t("Rename Speaker", "重命名发言人");
    $("lbl-actions").textContent = client.t("Action Items", "行动项");
    $("btn-add-action").textContent = client.t("Add", "添加");
    $("lbl-audio").textContent = client.t("Audio & Attachments (Host Scoped Ticket)", "音频与附件（宿主签名 VFS 票据）");
    $("btn-ticket-upload").textContent = client.t("Issue Upload Ticket", "申请上传票据");
    $("btn-ticket-download").textContent = client.t("Issue Playback Ticket", "申请播放票据");
    $("btn-transcribe").textContent = client.t("Transcribe Audio", "触发 ASR 转写");
    var ctx = client.getContext();
    $("space-badge").textContent = ctx.spaceSlug ? ("/" + ctx.spaceSlug) : "";
  }

  function loadASRStatus() {
    client.api("GET", "/asr/status")
      .then(function (res) {
        var st = res.body || {};
        $("asr-status-badge").textContent = st.configured
          ? ("ASR: " + (st.model || "ready"))
          : client.t("ASR: unconfigured", "ASR: 未配置");
      })
      .catch(function () {
        $("asr-status-badge").textContent = "ASR: --";
      });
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
        el("span", { class: "tone-item-meta", text: (mt.source || "upload") + " · " + (mt.template_key || "general") + " · " + ((mt.action_items && mt.action_items.length) || 0) + " items" })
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

  function renderChaptersAndKeywords() {
    var mt = state.activeMeeting;
    var chapList = $("chapter-list");
    var kwList = $("keyword-list");
    clearNode(chapList);
    clearNode(kwList);
    var chapters = (mt && mt.chapters) || [];
    var keywords = (mt && mt.keywords) || [];
    $("chapter-count").textContent = String(chapters.length);
    if (!chapters.length) {
      chapList.appendChild(el("div", { class: "tone-empty", text: client.t("No chapters yet", "暂无智能章节") }));
    } else {
      chapters.forEach(function (ch) {
        chapList.appendChild(el("div", { class: "tone-row" }, [
          el("div", { class: "tone-row-main" }, [
            el("span", { class: "tone-item-title", text: "[" + (ch.timestamp || "00:00:00") + "] " + ch.title }),
            el("span", { class: "tone-item-meta", text: ch.summary || "" })
          ])
        ]));
      });
    }
    keywords.forEach(function (kw) {
      kwList.appendChild(el("span", { class: "tone-badge", text: kw.term + " (" + kw.count + ")" }));
    });
  }

  function renderSpeakersAndSegments() {
    var mt = state.activeMeeting;
    var spkList = $("speaker-list");
    var segList = $("segment-list");
    clearNode(spkList);
    clearNode(segList);

    var speakers = (mt && mt.speakers) || [];
    $("speaker-count").textContent = String(speakers.length);
    if (!speakers.length) {
      spkList.appendChild(el("div", { class: "tone-empty", text: client.t("No speaker stats", "暂无发言人统计") }));
    } else {
      speakers.forEach(function (sp) {
        var pct = Math.round((sp.ratio || 0) * 100);
        spkList.appendChild(el("div", { class: "tone-row" }, [
          el("div", { class: "tone-row-main" }, [
            el("span", { class: "tone-item-title", text: sp.name }),
            el("span", { class: "tone-item-meta", text: pct + "% · " + (sp.turns || 0) + " turns · " + (sp.word_count || 0) + " words" })
          ]),
          el("button", {
            type: "button",
            class: "tone-btn tone-btn-sm",
            text: client.t("Pick", "选中"),
            onClick: function () { $("spk-from").value = sp.name; $("spk-to").focus(); }
          })
        ]));
      });
    }

    var segs = (mt && mt.segments) || [];
    segs.slice(0, 40).forEach(function (seg) {
      var spk = seg.speaker_name || seg.speaker || "";
      var input = el("input", { class: "tone-input", type: "text", value: seg.text || "" });
      var saveBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: client.t("Save", "保存"),
        onClick: function () {
          var nextText = input.value.trim();
          if (!nextText) return;
          client.api("PATCH", "/meetings/" + encodeURIComponent(mt.id) + "/segments/" + encodeURIComponent(seg.id), {
            body: { text: nextText }
          }).then(function (res) {
            state.activeMeeting = res.body;
            renderDetail();
            setStatus(client.t("Segment updated", "逐字稿片段已更新"), "success");
          }).catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      segList.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-meta", text: "[" + (seg.timestamp || "00:00:00") + "] " + (spk || "Speaker") + (seg.edited ? " (edited)" : "") }),
          input
        ]),
        saveBtn
      ]));
    });
  }

  function renderActionItems() {
    var mt = state.activeMeeting;
    var list = $("action-list");
    clearNode(list);
    var items = (mt && mt.action_items) || [];
    var doneCount = items.filter(function (i) { return Boolean(i.done || i.status === "done"); }).length;
    $("action-progress").textContent = doneCount + "/" + items.length;
    if (!items.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No action items", "暂无行动项") }));
      return;
    }
    items.forEach(function (item) {
      var isDone = Boolean(item.done || item.status === "done");
      var chk = el("input", {
        type: "checkbox",
        checked: isDone,
        "aria-label": item.title,
        onChange: function () {
          client.api("PATCH", "/meetings/" + encodeURIComponent(mt.id) + "/action-items/" + encodeURIComponent(item.id), {
            body: { done: chk.checked }
          }).then(function (res) {
            state.activeMeeting = res.body;
            renderActionItems();
            setStatus(client.t("Action item updated", "行动项已更新"), "success");
          }).catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      var pushBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: client.t("Push", "推送"),
        onClick: function () {
          var targetId = $("push-target-id").value.trim();
          var targetKind = $("push-target-kind").value;
          if (!targetId) {
            setStatus(client.t("Enter a target table or project UUID first", "请先填写目标业务表或项目 UUID"), "error");
            return;
          }
          client.api("POST", "/meetings/" + encodeURIComponent(mt.id) + "/action-items/" + encodeURIComponent(item.id) + "/push", {
            body: { target_kind: targetKind, target_id: targetId }
          }).then(function (res) {
            if (res.body && res.body.meeting) state.activeMeeting = res.body.meeting;
            renderActionItems();
            setStatus(client.t("Action item pushed to " + targetKind, "行动项已推送到 " + targetKind), "success");
          }).catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      var delBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: client.t("Remove", "删除"),
        onClick: function () {
          client.api("DELETE", "/meetings/" + encodeURIComponent(mt.id) + "/action-items/" + encodeURIComponent(item.id))
            .then(function (res) {
              state.activeMeeting = res.body;
              renderActionItems();
              setStatus(client.t("Action item removed", "已删除行动项"), "success");
            }).catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      var metaParts = [];
      if (item.owner) metaParts.push(item.owner);
      if (item.due_date) metaParts.push(item.due_date);
      if (item.priority) metaParts.push(item.priority);
      if (item.pushed_targets && item.pushed_targets.length) metaParts.push("pushed:" + item.pushed_targets.length);
      list.appendChild(el("div", { class: "tone-row" }, [
        el("label", { class: "tone-check-row" }, [
          chk,
          el("div", { class: "tone-row-main" }, [
            el("span", { class: "tone-item-title" + (isDone ? " tone-check-done" : ""), text: item.title }),
            metaParts.length ? el("span", { class: "tone-item-meta", text: metaParts.join(" · ") }) : null
          ])
        ]),
        el("div", { class: "tone-inline" }, [pushBtn, delBtn])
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
      var delBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: client.t("Delete", "删除"),
        onClick: function () {
          client.api("DELETE", "/meetings/" + encodeURIComponent(state.selectedId) + "/attachments/" + encodeURIComponent(att.id))
            .then(function () { selectMeeting(state.selectedId); })
            .catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: att.filename }),
          el("span", { class: "tone-item-meta", text: (att.mime_type || "application/octet-stream") + " · " + (att.size_bytes || 0) + " B · " + (att.parse_status || "ready") + " (" + (att.char_count || 0) + " chars)" })
        ]),
        el("div", { class: "tone-inline" }, [
          el("span", { class: "tone-badge", text: att.kind || "document" }),
          delBtn
        ])
      ]));
    });
  }

  function renderRules() {
    var list = $("rule-list");
    clearNode(list);
    if (!state.rules.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No custom rules yet", "暂无自定义模板或 Recipe") }));
      return;
    }
    state.rules.forEach(function (r) {
      var delBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: client.t("Delete", "删除"),
        onClick: function () {
          client.api("DELETE", "/rules/" + encodeURIComponent(r.id))
            .then(function () { loadRules(); })
            .catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: r.name }),
          el("span", { class: "tone-item-meta", text: r.kind + " · " + (r.prompt_template || "") })
        ]),
        delBtn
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
    $("detail-meta").textContent = (mt.source || "upload") + " · " + (mt.status || "ready") + " (" + (mt.progress_pct || 0) + "%) · " + (mt.retention_policy || "keep");
    $("enhance-template").value = mt.template_key || "general";
    if (!$("audio-rel-path").value) {
      $("audio-rel-path").placeholder = "meetings/" + mt.id + "/" + (mt.audio_filename || "audio.wav");
    }
    syncNoteEditor();
    renderChaptersAndKeywords();
    renderSpeakersAndSegments();
    renderActionItems();
    renderAttachments();
  }

  function selectMeeting(id) {
    state.selectedId = id;
    renderMeetingList();
    $("ticket-preview").classList.add("tone-hidden");
    $("export-preview").classList.add("tone-hidden");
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
    var query = {};
    if (spaceSlug) query.space_slug = spaceSlug;
    if (state.searchQuery) query.q = state.searchQuery;
    client.api("GET", "/meetings", { query: Object.keys(query).length ? query : undefined })
      .then(function (res) {
        state.meetings = (res.body && res.body.meetings) || [];
        renderMeetingList();
        if (!state.selectedId && state.meetings.length > 0) {
          selectMeeting(state.meetings[0].id);
        } else if (state.selectedId) {
          var stillExists = state.meetings.some(function (m) { return m.id === state.selectedId; });
          if (!stillExists) {
            state.selectedId = state.meetings.length ? state.meetings[0].id : "";
            state.activeMeeting = null;
            if (state.selectedId) selectMeeting(state.selectedId);
            else renderDetail();
          } else {
            renderDetail();
          }
        } else {
          renderDetail();
        }
      })
      .catch(function (err) { setStatus(err.message, "error"); });
  }

  function loadRules() {
    var spaceSlug = client.getContext().spaceSlug || "";
    client.api("GET", "/rules", { query: spaceSlug ? { space_slug: spaceSlug } : undefined })
      .then(function (res) {
        state.rules = (res.body && res.body.rules) || [];
        renderRules();
      })
      .catch(function (err) { setStatus(err.message, "error"); });
  }

  function issueTicket(operation, mimeType) {
    if (!state.selectedId) return Promise.resolve(null);
    var relPath = $("audio-rel-path").value.trim();
    var body = { operation: operation, mime_type: mimeType || "audio/mpeg" };
    if (relPath) body.rel_path = relPath;
    return client.api("POST", "/meetings/" + encodeURIComponent(state.selectedId) + "/audio/ticket", {
      body: body
    }).then(function (res) {
      var data = res.body || {};
      $("ticket-preview").textContent = JSON.stringify({
        contract: data.contract,
        operation: data.operation,
        mode: data.mode,
        rel_path: data.rel_path,
        stream_url: data.stream_url || (data.attachment && data.attachment.stream_url),
        expires_at: data.expires_at
      }, null, 2);
      $("ticket-preview").classList.remove("tone-hidden");
      if (operation === "audio_download" && data.stream_url && !state.localObjectUrl) {
        $("audio-player").src = data.stream_url;
      }
      setStatus(client.t("Issued host DECISIONS #26 scoped ticket (" + operation + ")", "已向宿主签发 DECISIONS #26 票据（" + operation + "）"), "success");
      return data;
    }).catch(function (err) { setStatus(err.message, "error"); return null; });
  }

  function runExport(format) {
    if (!state.selectedId) return;
    client.api("GET", "/meetings/" + encodeURIComponent(state.selectedId) + "/export", {
      query: { format: format }
    }).then(function (res) {
      var text = typeof res.body === "string" ? res.body : JSON.stringify(res.body, null, 2);
      $("export-preview").textContent = text;
      $("export-preview").classList.remove("tone-hidden");
      setStatus(client.t("Exported " + format.toUpperCase(), "已导出 " + format.toUpperCase()), "success");
    }).catch(function (err) { setStatus(err.message, "error"); });
  }

  function wireUI() {
    $("btn-new-meeting").addEventListener("click", function () {
      $("meeting-form").classList.toggle("tone-hidden");
    });
    $("btn-cancel-meeting").addEventListener("click", function () {
      $("meeting-form").classList.add("tone-hidden");
    });
    $("btn-toggle-rules").addEventListener("click", function () {
      $("rules-panel").classList.toggle("tone-hidden");
      if (!$("rules-panel").classList.contains("tone-hidden")) loadRules();
    });
    $("btn-close-rules").addEventListener("click", function () {
      $("rules-panel").classList.add("tone-hidden");
    });

    $("meeting-search").addEventListener("input", function (ev) {
      state.searchQuery = ev.target.value.trim();
      loadMeetings();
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
          template_key: $("mt-template").value,
          retention_policy: $("mt-retention").value,
          user_notes_md: $("mt-notes").value,
          transcript_raw: $("mt-transcript").value,
          consent_ack: $("mt-consent").checked,
          auto_enhance: $("mt-auto-enhance").checked
        }
      }).then(function (res) {
        $("mt-title").value = "";
        $("mt-notes").value = "";
        $("mt-transcript").value = "";
        $("meeting-form").classList.add("tone-hidden");
        setStatus(client.t("Meeting created", "已创建会议"), "success");
        if (res.body && res.body.id) state.selectedId = res.body.id;
        loadMeetings();
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("rule-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var name = $("rule-name").value.trim();
      if (!name) return;
      client.api("POST", "/rules", {
        body: {
          space_slug: client.getContext().spaceSlug || "default",
          kind: $("rule-kind").value,
          name: name,
          prompt_template: $("rule-prompt").value,
          enabled: true
        }
      }).then(function () {
        $("rule-name").value = "";
        $("rule-prompt").value = "";
        loadRules();
        setStatus(client.t("Rule saved", "规则已保存"), "success");
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("btn-run-recipe").addEventListener("click", function () {
      var ids = state.meetings.map(function (m) { return m.id; });
      if (!ids.length) return;
      var recipe = state.rules.find(function (r) { return r.kind === "recipe" && r.enabled; });
      client.api("POST", "/recipes/run", {
        body: { recipe_id: recipe ? recipe.id : "", meeting_ids: ids }
      }).then(function (res) {
        $("recipe-output").textContent = (res.body && res.body.summary_md) || JSON.stringify(res.body, null, 2);
        $("recipe-output").classList.remove("tone-hidden");
        setStatus(client.t("Recipe completed", "Recipe 提取完成"), "success");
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
      var payload = {};
      if (state.activeNoteTab === "enhanced") payload.enhanced_md = $("note-editor").value;
      else if (state.activeNoteTab === "notes") payload.user_notes_md = $("note-editor").value;
      else payload.transcript_md = $("note-editor").value;

      client.api("PATCH", "/meetings/" + encodeURIComponent(mt.id) + "/notes", { body: payload })
        .then(function (res) {
          state.activeMeeting = res.body;
          renderDetail();
          setStatus(client.t("Meeting notes saved", "会议纪要已保存"), "success");
        })
        .catch(function (err) { setStatus(err.message, "error"); });
    });

    $("btn-enhance").addEventListener("click", function () {
      var mt = state.activeMeeting;
      if (!mt) return;
      client.api("POST", "/meetings/" + encodeURIComponent(mt.id) + "/enhance", {
        body: { template_key: $("enhance-template").value, include_attachments: true }
      }).then(function (res) {
        state.activeMeeting = res.body;
        state.activeNoteTab = "enhanced";
        renderDetail();
        setStatus(client.t("Meeting notes enhanced", "会议纪要已智能增强"), "success");
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("btn-delete-meeting").addEventListener("click", function () {
      var mt = state.activeMeeting;
      if (!mt) return;
      client.api("DELETE", "/meetings/" + encodeURIComponent(mt.id))
        .then(function () {
          state.selectedId = "";
          state.activeMeeting = null;
          setStatus(client.t("Meeting deleted", "会议已删除"), "success");
          loadMeetings();
        })
        .catch(function (err) { setStatus(err.message, "error"); });
    });

    $("rename-speaker-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var mt = state.activeMeeting;
      var from = $("spk-from").value.trim();
      var to = $("spk-to").value.trim();
      if (!mt || !from || !to) return;
      client.api("POST", "/meetings/" + encodeURIComponent(mt.id) + "/speakers/rename", {
        body: { from: from, to: to }
      }).then(function (res) {
        $("spk-from").value = "";
        $("spk-to").value = "";
        state.activeMeeting = res.body;
        renderDetail();
        setStatus(client.t("Speaker renamed", "发言人已重命名"), "success");
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("action-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var mt = state.activeMeeting;
      var title = $("action-title").value.trim();
      if (!mt || !title) return;
      client.api("POST", "/meetings/" + encodeURIComponent(mt.id) + "/action-items", {
        body: {
          title: title,
          owner: $("action-owner").value.trim(),
          due_date: $("action-due").value.trim()
        }
      }).then(function (res) {
        $("action-title").value = "";
        $("action-owner").value = "";
        $("action-due").value = "";
        state.activeMeeting = res.body;
        renderActionItems();
        setStatus(client.t("Action item added", "行动项已添加"), "success");
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("btn-export-md").addEventListener("click", function () { runExport("md"); });
    $("btn-export-srt").addEventListener("click", function () { runExport("srt"); });
    $("btn-export-vtt").addEventListener("click", function () { runExport("vtt"); });
    $("btn-export-json").addEventListener("click", function () { runExport("json"); });

    $("btn-ticket-upload").addEventListener("click", function () { issueTicket("audio_upload"); });
    $("btn-ticket-download").addEventListener("click", function () { issueTicket("audio_download"); });
    $("btn-transcribe").addEventListener("click", function () {
      if (!state.selectedId) return;
      var relPath = $("audio-rel-path").value.trim();
      if (!relPath) {
        setStatus(client.t("Enter VFS file path to transcribe via host vfs-stream", "请先输入 VFS 音频路径"), "error");
        return;
      }
      client.api("POST", "/meetings/" + encodeURIComponent(state.selectedId) + "/transcribe", {
        body: { rel_path: relPath, consent_ack: true, auto_enhance: true }
      }).then(function (res) {
        state.activeMeeting = res.body;
        renderDetail();
        setStatus(client.t("Transcription finished", "音频转写完成"), "success");
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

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

    $("attachment-file").addEventListener("change", function (ev) {
      var file = ev.target.files && ev.target.files[0];
      if (!file || !state.selectedId) return;
      var reader = new FileReader();
      reader.onload = function () {
        var result = String(reader.result || "");
        var comma = result.indexOf(",");
        var b64 = comma >= 0 ? result.slice(comma + 1) : "";
        client.api("POST", "/meetings/" + encodeURIComponent(state.selectedId) + "/attachments", {
          body: {
            filename: file.name,
            mime_type: file.type || "application/octet-stream",
            size_bytes: file.size,
            content_base64: b64,
            apply_transcript: true
          }
        }).then(function () {
          ev.target.value = "";
          selectMeeting(state.selectedId);
          setStatus(client.t("Attachment uploaded & parsed", "附件已上传并解析"), "success");
        }).catch(function (err) { setStatus(err.message, "error"); });
      };
      reader.readAsDataURL(file);
    });

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape") {
        $("meeting-form").classList.add("tone-hidden");
        $("rules-panel").classList.add("tone-hidden");
      }
    });
  }

  wireUI();
  applyI18n();
  setStatus(client.t("Waiting for FDBase Shell bridge...", "正在连接 FDBase 主壳桥接通道..."));

  client.onReady(function () {
    applyI18n();
    setStatus("");
    loadASRStatus();
    loadMeetings();
  });
})();
