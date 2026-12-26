(function () {
  "use strict";

  var Suite = window.FDBaseSuite;
  var client = Suite.createClient("workspace-meetings");
  var el = Suite.el;
  var clearNode = Suite.clearNode;

  var state = {
    activeView: "workbench",
    meetings: [],
    rules: [],
    selectedId: "",
    activeMeeting: null,
    activeNoteTab: "enhanced",
    attachments: [],
    localObjectUrl: "",
    playbackObjectUrl: "",
    searchQuery: "",
    vpPolicy: "disabled",
    voiceprints: [],
    glossary: [],
    evolutionCandidates: [],
    captureSessions: [],
    proposals: []
  };

  function $(id) { return document.getElementById(id); }

  function setStatus(msg, kind) {
    client.renderStatus($("status-banner"), msg, kind);
  }

  function renderPreviewCard(container, summaryText, rawObj) {
    if (!container) return;
    clearNode(container);
    container.appendChild(el("div", { class: "tone-item-meta", text: summaryText }));
    if (rawObj !== undefined && rawObj !== null) {
      container.appendChild(el("details", { class: "tone-details" }, [
        el("summary", { text: client.t("Technical details", "查看技术详情") }),
        el("pre", { class: "tone-code-block", text: JSON.stringify(rawObj, null, 2) })
      ]));
    }
    container.classList.remove("tone-hidden");
  }

  function policyLabel(policy) {
    if (policy === "personal_only") return client.t("Personal only", "仅个人空间");
    if (policy === "org_opt_in") return client.t("Org opt-in", "组织开启");
    return client.t("Off", "已关闭");
  }

  function applyI18n() {
    $("app-title").textContent = client.t("Meetings", "协作会议");
    $("tab-workbench").textContent = client.t("Workbench", "会议工作台");
    $("tab-voiceprints").textContent = client.t("Voiceprints & Glossary", "声纹与热词");
    $("tab-capture").textContent = client.t("Capture & Promote", "采集与晋升");
    $("tab-honest").textContent = client.t("Transcript Search & Proposals", "逐字稿检索与动作提案");
    $("btn-new-meeting").textContent = client.t("New Meeting", "新建会议");
    $("btn-toggle-rules").textContent = client.t("Rules & Recipes", "模板与规则");
    $("lbl-meetings").textContent = client.t("Meetings", "会议列表");
    $("lbl-rules").textContent = client.t("Templates & Recipes", "场景模板与跨会提取");
    $("btn-run-recipe").textContent = client.t("Run Recipe", "运行跨会提取");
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
    $("btn-evolve-diff").textContent = client.t("Evolve Diff", "提取纠错飞轮");
    $("btn-delete-meeting").textContent = client.t("Delete", "删除");
    $("btn-save-notes").textContent = client.t("Save Notes", "保存纪要");
    $("lbl-chapters").textContent = client.t("Chapters & Keywords", "智能章节与关键词");
    $("lbl-speakers").textContent = client.t("Speakers & Transcript Segments", "发言人与逐字稿精修");
    $("btn-rename-speaker").textContent = client.t("Rename Speaker", "重命名发言人");
    $("lbl-claim-save-vp").textContent = client.t("Save voiceprint", "沉淀声纹");
    $("btn-claim-speaker").textContent = client.t("Claim Speaker", "认领发言人");
    $("lbl-actions").textContent = client.t("Action Items", "行动项");
    $("btn-add-action").textContent = client.t("Add", "添加");
    $("lbl-audio").textContent = client.t("Audio & Attachments", "音频与附件");
    $("btn-ticket-upload").textContent = client.t("Prepare Upload", "准备上传通道");
    $("btn-ticket-download").textContent = client.t("Load Playback", "加载音频播放");
    $("btn-transcribe").textContent = client.t("Transcribe Audio", "开始语音转写");
    $("lbl-vp-policy").textContent = client.t("Voiceprint Governance Policy", "声纹治理策略");
    $("btn-save-vp-policy").textContent = client.t("Update Policy", "保存策略");
    $("lbl-vp-library").textContent = client.t("Speaker Voiceprints", "发言人声纹库");
    $("btn-enroll-vp").textContent = client.t("Enroll Voiceprint", "注册声纹");
    $("lbl-glossary").textContent = client.t("Glossary & Hotwords", "专属热词与纠错词库");
    $("btn-add-glossary").textContent = client.t("Add Term", "添加词条");
    $("lbl-evolution").textContent = client.t("Evolution Candidates Review Queue", "纠错演进候选审批队列");
    $("lbl-capture-sessions").textContent = client.t("Cross-Device Capture Sessions", "跨设备采集会话");
    $("btn-create-capture").textContent = client.t("Start Capture Session", "新建采集会话");
    $("lbl-seg-seq").textContent = client.t("Segment Order", "分段序号");
    $("btn-add-segment").textContent = client.t("Register Segment", "登记音频分段");
    $("lbl-promote").textContent = client.t("Cross-Space Promotion", "跨空间分享晋升");
    $("btn-promote-meeting").textContent = client.t("Promote Meeting", "晋升至目标空间");
    $("lbl-honest-search").textContent = client.t("Transcript Search", "逐字稿证据检索");
    $("btn-run-honest-search").textContent = client.t("Search", "执行检索");
    $("lbl-proposals").textContent = client.t("Action Proposals", "动作提案审批");
    $("btn-create-proposal").textContent = client.t("Create Proposal", "发起动作提案");
    var ctx = client.getContext();
    $("space-badge").textContent = ctx.spaceSlug ? ("/" + ctx.spaceSlug) : "";
    $("vp-policy-badge").textContent = policyLabel(state.vpPolicy);
    $("vp-policy-topbar-badge").textContent = client.t("Voiceprints: ", "声纹：") + policyLabel(state.vpPolicy);
  }

  function switchView(view) {
    state.activeView = view;
    var views = ["workbench", "voiceprints", "capture", "honest"];
    for (var i = 0; i < views.length; i++) {
      var v = views[i];
      var node = $("view-" + v);
      if (node) {
        if (v === view) node.classList.remove("tone-hidden");
        else node.classList.add("tone-hidden");
      }
      var tab = $("tab-" + v);
      if (tab) tab.setAttribute("aria-selected", v === view ? "true" : "false");
    }
    if (view === "voiceprints") {
      loadVoiceprintsAndGlossary();
    } else if (view === "capture") {
      loadCaptureSessions();
      syncPromoteLabel();
    } else if (view === "honest") {
      loadActionProposals();
    }
  }

  function loadASRStatus() {
    client.api("GET", "/asr/status")
      .then(function (res) {
        var st = res.body || {};
        $("asr-status-badge").textContent = st.configured
          ? client.t("Transcription: Ready", "语音转写：就绪")
          : client.t("Transcription: Not configured", "语音转写：未配置");
      })
      .catch(function () {
        $("asr-status-badge").textContent = client.t("Transcription: Unavailable", "语音转写：暂不可用");
      });
  }

  function loadVoiceprintPolicy() {
    return client.api("GET", "/voiceprints/policy")
      .then(function (res) {
        var policy = (res.body && res.body.policy) || "disabled";
        state.vpPolicy = policy;
        $("vp-policy-badge").textContent = policyLabel(policy);
        $("vp-policy-topbar-badge").textContent = client.t("Voiceprints: ", "声纹：") + policyLabel(policy);
        $("vp-policy-select").value = policy;
        return policy;
      })
      .catch(function () {
        state.vpPolicy = "disabled";
        $("vp-policy-topbar-badge").textContent = client.t("Voiceprints: Off", "声纹：已关闭");
        return "disabled";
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
      var count = (mt.action_items && mt.action_items.length) || 0;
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
        el("span", {
          class: "tone-item-meta",
          text: (mt.template_key || "general") + " · " + count + " " + client.t("action items", "项行动")
        })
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

  function syncPromoteLabel() {
    var mt = state.activeMeeting;
    $("promote-source-label").textContent = mt
      ? (client.t("Active meeting: ", "当前会议：") + mt.title)
      : client.t("Active meeting: none (select a meeting on the left)", "当前未选中会议（请在左侧选择）");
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
            el("span", {
              class: "tone-item-meta",
              text: pct + "% · " + (sp.turns || 0) + " " + client.t("turns", "次发言") + " · " + (sp.word_count || 0) + " " + client.t("words", "字")
            })
          ]),
          el("div", { class: "tone-inline" }, [
            el("button", {
              type: "button",
              class: "tone-btn tone-btn-sm",
              text: client.t("Pick", "选中"),
              onClick: function () {
                $("spk-from").value = sp.name;
                $("claim-speaker-id").value = sp.name;
                $("spk-to").focus();
              }
            })
          ])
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
          }).catch(function (err) { setStatus(err, "error"); });
        }
      });
      segList.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-meta", text: "[" + (seg.timestamp || "00:00:00") + "] " + (spk || client.t("Speaker", "发言人")) + (seg.edited ? client.t(" (edited)", "（已编辑）") : "") }),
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
          }).catch(function (err) { setStatus(err, "error"); });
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
            setStatus(client.t("Please specify a target table or project first.", "请先填写目标业务表或项目。"), "error");
            return;
          }
          client.api("POST", "/meetings/" + encodeURIComponent(mt.id) + "/action-items/" + encodeURIComponent(item.id) + "/push", {
            body: { target_kind: targetKind, target_id: targetId }
          }).then(function (res) {
            if (res.body && res.body.meeting) state.activeMeeting = res.body.meeting;
            renderActionItems();
            setStatus(client.t("Action item pushed", "行动项已推送"), "success");
          }).catch(function (err) { setStatus(err, "error"); });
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
            }).catch(function (err) { setStatus(err, "error"); });
        }
      });
      var metaParts = [];
      if (item.owner) metaParts.push(item.owner);
      if (item.due_date) metaParts.push(item.due_date);
      if (item.priority) metaParts.push(item.priority);
      if (item.pushed_targets && item.pushed_targets.length) {
        metaParts.push(client.t("Synced ", "已同步 ") + item.pushed_targets.length);
      }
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

  function formatBytes(bytes) {
    var n = Number(bytes || 0);
    if (n < 1024) return n + " B";
    if (n < 1048576) return (n / 1024).toFixed(1) + " KB";
    return (n / 1048576).toFixed(1) + " MB";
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
            .catch(function (err) { setStatus(err, "error"); });
        }
      });
      var metaParts = [formatBytes(att.size_bytes), att.parse_status || "ready"];
      if (att.char_count) metaParts.push(att.char_count + " " + client.t("chars", "字"));
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: att.filename }),
          el("span", { class: "tone-item-meta", text: metaParts.join(" · ") })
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
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No custom rules yet", "暂无自定义模板或规则") }));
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
            .catch(function (err) { setStatus(err, "error"); });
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

  function renderVoiceprints() {
    var list = $("voiceprint-list");
    clearNode(list);
    $("vp-count").textContent = String(state.voiceprints.length);
    if (!state.voiceprints.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No voiceprints enrolled (or policy is disabled)", "暂无声纹（或策略未开启）") }));
      return;
    }
    state.voiceprints.forEach(function (vp) {
      var delBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-danger tone-btn-sm",
        text: client.t("Erase", "彻底删除"),
        onClick: function () {
          client.api("DELETE", "/voiceprints/" + encodeURIComponent(vp.id))
            .then(function () {
              setStatus(client.t("Voiceprint permanently erased", "声纹数据已彻底删除"), "success");
              loadVoiceprintsAndGlossary();
            }).catch(function (err) { setStatus(err, "error"); });
        }
      });
      var aliasText = (vp.aliases && vp.aliases.length) ? (" · " + vp.aliases.join(", ")) : "";
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: vp.display_name }),
          el("span", {
            class: "tone-item-meta",
            text: (vp.role || "contact") + " · " + (vp.prototype_count || 0) + " " + client.t("samples", "条样本") + aliasText
          })
        ]),
        delBtn
      ]));
    });
  }

  function renderGlossary() {
    var list = $("glossary-list");
    clearNode(list);
    $("glossary-count").textContent = String(state.glossary.length);
    if (!state.glossary.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No glossary terms yet", "暂无热词或纠错词条") }));
      return;
    }
    state.glossary.forEach(function (term) {
      var delBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: client.t("Delete", "删除"),
        onClick: function () {
          client.api("DELETE", "/glossary/" + encodeURIComponent(term.id))
            .then(function () { loadVoiceprintsAndGlossary(); })
            .catch(function (err) { setStatus(err, "error"); });
        }
      });
      var label = term.kind === "correction"
        ? (term.wrong_pattern + " -> " + term.right_text)
        : (term.term || term.right_text);
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: label }),
          el("span", {
            class: "tone-item-meta",
            text: term.kind + " · " + (term.hits || 0) + " " + client.t("matches", "次命中")
          })
        ]),
        delBtn
      ]));
    });
  }

  function renderEvolutionCandidates() {
    var list = $("evolution-list");
    clearNode(list);
    $("evolution-count").textContent = String(state.evolutionCandidates.length);
    if (!state.evolutionCandidates.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No pending evolution candidates", "暂无待审批纠错候选") }));
      return;
    }
    state.evolutionCandidates.forEach(function (cand) {
      var approveBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-primary tone-btn-sm",
        text: client.t("Approve", "采纳"),
        onClick: function () {
          client.api("POST", "/glossary/evolve/apply", {
            body: { candidate_ids: [cand.id], space_slug: client.getContext().spaceSlug || "default" }
          }).then(function () {
            setStatus(client.t("Evolution candidate applied to glossary", "纠错候选已入库词典"), "success");
            loadVoiceprintsAndGlossary();
          }).catch(function (err) { setStatus(err, "error"); });
        }
      });
      var rejectBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: client.t("Reject", "忽略"),
        onClick: function () {
          client.api("POST", "/glossary/evolve/apply", {
            body: { candidate_ids: [cand.id], reject: true }
          }).then(function () {
            setStatus(client.t("Evolution candidate rejected", "已忽略纠错候选"), "success");
            loadVoiceprintsAndGlossary();
          }).catch(function (err) { setStatus(err, "error"); });
        }
      });
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: cand.wrong_text + " -> " + cand.right_text }),
          el("span", {
            class: "tone-item-meta",
            text: (cand.occurrences || 1) + " " + client.t("occurrences", "次出现")
          })
        ]),
        cand.status === "pending" ? el("div", { class: "tone-inline" }, [approveBtn, rejectBtn]) : el("span", { class: "tone-badge", text: cand.status })
      ]));
    });
  }

  function loadVoiceprintsAndGlossary() {
    var spaceSlug = client.getContext().spaceSlug || "";
    loadVoiceprintPolicy().then(function (policy) {
      if (policy === "disabled") {
        state.voiceprints = [];
        renderVoiceprints();
      } else {
        client.api("GET", "/voiceprints")
          .then(function (res) {
            state.voiceprints = (res.body && res.body.items) || [];
            renderVoiceprints();
          })
          .catch(function () {
            state.voiceprints = [];
            renderVoiceprints();
          });
      }
    });
    client.api("GET", "/glossary", { query: spaceSlug ? { space_slug: spaceSlug } : undefined })
      .then(function (res) {
        state.glossary = (res.body && res.body.items) || [];
        state.evolutionCandidates = (res.body && res.body.candidates) || [];
        renderGlossary();
        renderEvolutionCandidates();
      })
      .catch(function (err) { setStatus(err, "error"); });
  }

  function renderCaptureSessions() {
    var list = $("capture-session-list");
    clearNode(list);
    $("capture-count").textContent = String(state.captureSessions.length);
    if (!state.captureSessions.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No capture sessions yet", "暂无跨设备采集会话") }));
      return;
    }
    state.captureSessions.forEach(function (cs) {
      var pickBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: client.t("Select", "选中会话"),
        onClick: function () { $("seg-session-id").value = cs.id; }
      });
      var finBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-primary tone-btn-sm",
        text: client.t("Finalize", "结束并整理"),
        onClick: function () {
          client.api("POST", "/capture-sessions/" + encodeURIComponent(cs.id) + "/finalize", { body: {} })
            .then(function (res) {
              var body = res.body || {};
              var summary = client.t(
                "Capture session finalized (" + (body.status || "completed") + ").",
                "采集会话已完成整理（" + (body.status || "已完成") + "）。"
              );
              renderPreviewCard($("capture-finalize-preview"), summary, body);
              setStatus(client.t("Capture session finalized", "采集会话已完成整理"), "success");
              loadCaptureSessions();
              loadMeetings();
            }).catch(function (err) { setStatus(err, "error"); });
        }
      });
      var meta = [
        cs.source_type || "device",
        cs.status || "active",
        cs.is_primary ? client.t("Primary track", "主音轨") : client.t("Secondary track", "辅助音轨")
      ];
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: cs.title || cs.device_id || client.t("Capture Session", "采集会话") }),
          el("span", { class: "tone-item-meta", text: meta.join(" · ") })
        ]),
        el("div", { class: "tone-inline" }, [pickBtn, finBtn])
      ]));
    });
  }

  function loadCaptureSessions() {
    var spaceSlug = client.getContext().spaceSlug || "";
    client.api("GET", "/capture-sessions", { query: spaceSlug ? { space_slug: spaceSlug } : undefined })
      .then(function (res) {
        state.captureSessions = (res.body && (res.body.capture_sessions || res.body.items)) || [];
        renderCaptureSessions();
      })
      .catch(function (err) { setStatus(err, "error"); });
  }

  function renderHonestSearchResult(res) {
    var badge = $("honest-status-badge");
    badge.textContent = res.status || "not_found";
    badge.className = "tone-badge " + (res.status === "found" ? "tone-badge-success" : res.status === "truncated" ? "tone-badge-warning" : "tone-badge-info");
    var hitCount = res.total_hits || 0;
    $("honest-message").textContent = (res.message || "") + " · " + hitCount + " " + client.t("matches", "条命中") + (res.truncated ? client.t(" (truncated)", "（已截断）") : "");

    var gapsBox = $("honest-gaps");
    clearNode(gapsBox);
    (res.missing_intervals || []).forEach(function (gap) {
      var startLabel = gap.start_utc_ms ? new Date(gap.start_utc_ms).toLocaleString() : "";
      var endLabel = gap.end_utc_ms ? new Date(gap.end_utc_ms).toLocaleString() : "";
      gapsBox.appendChild(el("div", { class: "tone-row" }, [
        el("span", { class: "tone-badge tone-badge-warning", text: client.t("Coverage gap", "录音空缺") }),
        el("span", { class: "tone-item-meta", text: startLabel + " – " + endLabel })
      ]));
    });

    var list = $("honest-results");
    clearNode(list);
    var matches = res.matches || [];
    if (!matches.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No matching transcript segments", "未命中逐字稿证据片段") }));
      return;
    }
    matches.forEach(function (hit) {
      var useEvidenceBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm",
        text: client.t("Propose Action", "引用发起提案"),
        onClick: function () {
          if (hit.meeting_id) state.selectedId = hit.meeting_id;
          $("prop-evidence-uri").value = hit.evidence_uri || "";
          $("prop-summary").value = hit.text || "";
          $("prop-title").focus();
        }
      });
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: (hit.meeting_title || client.t("Meeting", "会议")) + " [" + (hit.timestamp || "00:00:00") + "] " + (hit.speaker || "") }),
          el("span", { class: "tone-item-meta", text: hit.text || "" })
        ]),
        useEvidenceBtn
      ]));
    });
  }

  function renderActionProposals() {
    var list = $("proposal-list");
    clearNode(list);
    $("proposal-count").textContent = String(state.proposals.length);
    if (!state.proposals.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No action proposals for active meeting", "当前会议暂无动作提案") }));
      return;
    }
    state.proposals.forEach(function (prop) {
      var canDecide = prop.status === "draft" || prop.status === "pending_approval";
      var approveBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-primary tone-btn-sm",
        text: client.t("Approve", "批准执行"),
        onClick: function () {
          client.api("POST", "/meetings/" + encodeURIComponent(prop.meeting_id) + "/action-proposals/" + encodeURIComponent(prop.id) + "/decide", {
            body: { decision: "approved" }
          }).then(function () {
            setStatus(client.t("Proposal approved", "提案已批准"), "success");
            loadActionProposals();
          }).catch(function (err) { setStatus(err, "error"); });
        }
      });
      var rejectBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-danger tone-btn-sm",
        text: client.t("Reject", "驳回"),
        onClick: function () {
          client.api("POST", "/meetings/" + encodeURIComponent(prop.meeting_id) + "/action-proposals/" + encodeURIComponent(prop.id) + "/decide", {
            body: { decision: "rejected" }
          }).then(function () {
            setStatus(client.t("Proposal rejected", "提案已驳回"), "success");
            loadActionProposals();
          }).catch(function (err) { setStatus(err, "error"); });
        }
      });
      var controls = [el("span", { class: "tone-badge", text: prop.status + " · " + (prop.risk_level || "medium") })];
      if (canDecide) {
        controls.push(approveBtn);
        controls.push(rejectBtn);
      }
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: prop.title }),
          el("span", { class: "tone-item-meta", text: prop.summary || prop.action_uri || "" })
        ]),
        el("div", { class: "tone-inline" }, controls)
      ]));
    });
  }

  function loadActionProposals() {
    if (!state.selectedId) {
      state.proposals = [];
      renderActionProposals();
      return;
    }
    client.api("GET", "/meetings/" + encodeURIComponent(state.selectedId) + "/action-proposals")
      .then(function (res) {
        state.proposals = (res.body && res.body.items) || [];
        renderActionProposals();
      })
      .catch(function (err) { setStatus(err, "error"); });
  }

  function renderDetail() {
    var mt = state.activeMeeting;
    syncPromoteLabel();
    if (!mt) {
      $("meeting-empty").classList.remove("tone-hidden");
      $("meeting-detail").classList.add("tone-hidden");
      return;
    }
    $("meeting-empty").classList.add("tone-hidden");
    $("meeting-detail").classList.remove("tone-hidden");
    $("detail-title").textContent = mt.title;
    $("detail-meta").textContent = (mt.status || "ready") + " (" + (mt.progress_pct || 0) + "%) · " + (mt.retention_policy || "keep");
    $("enhance-template").value = mt.template_key || "general";
    if (!$("audio-rel-path").value) {
      $("audio-rel-path").placeholder = "meetings/" + (mt.audio_filename || "audio.wav");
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
      if (state.activeView === "honest") loadActionProposals();
    }).catch(function (err) { setStatus(err, "error"); });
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
            selectMeeting(state.selectedId);
          }
        } else {
          renderDetail();
        }
      })
      .catch(function (err) { setStatus(err, "error"); });
  }

  function loadRules() {
    var spaceSlug = client.getContext().spaceSlug || "";
    client.api("GET", "/rules", { query: spaceSlug ? { space_slug: spaceSlug } : undefined })
      .then(function (res) {
        state.rules = (res.body && res.body.rules) || [];
        renderRules();
      })
      .catch(function (err) { setStatus(err, "error"); });
  }

  function issueTicket(operation, mimeType, opts) {
    opts = opts || {};
    if (!state.selectedId) return Promise.resolve(null);
    var relPath = opts.relPath || $("audio-rel-path").value.trim();
    var body = { operation: operation, mime_type: mimeType || "audio/mpeg" };
    if (relPath) body.rel_path = relPath;
    return client.api("POST", "/meetings/" + encodeURIComponent(state.selectedId) + "/audio/ticket", {
      body: body
    }).then(function (res) {
      var data = res.body || {};
      var streamUrl = data.stream_url || (data.attachment && data.attachment.stream_url) || "";
      var summary = operation === "audio_upload"
        ? client.t("Upload channel ready for " + (data.rel_path || "audio"), "上传通道已就绪：" + (data.rel_path || "音频"))
        : client.t("Playback channel ready for " + (data.rel_path || "audio"), "播放通道已就绪：" + (data.rel_path || "音频"));
      renderPreviewCard($("ticket-preview"), summary, {
        operation: data.operation,
        mode: data.mode,
        rel_path: data.rel_path,
        expires_at: data.expires_at
      });
      if (operation === "audio_download" && streamUrl) {
        client.vfsStreamBlob(streamUrl, data.mime_type || mimeType || "audio/mpeg")
          .then(function (media) {
            if (media && media.objectUrl) {
              if (state.playbackObjectUrl) URL.revokeObjectURL(state.playbackObjectUrl);
              state.playbackObjectUrl = media.objectUrl;
              $("audio-player").src = media.objectUrl;
            }
          })
          .catch(function () {
            if (!state.localObjectUrl) {
              $("audio-player").src = streamUrl;
            }
          });
      }
      if (!opts.silent) {
        setStatus(
          operation === "audio_upload"
            ? client.t("Audio upload channel ready", "音频上传通道已就绪")
            : client.t("Audio playback ready", "音频播放通道已就绪"),
          "success"
        );
      }
      return data;
    }).catch(function (err) {
      if (opts.rethrow) throw err;
      setStatus(err, "error");
      return null;
    });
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
    }).catch(function (err) { setStatus(err, "error"); });
  }

  function applyDeepLink(ctx) {
    if (!ctx) return;
    var sub = String(ctx.routeSubTarget || "").trim().toLowerCase();
    if (sub === "voiceprints" || sub === "capture" || sub === "honest" || sub === "workbench") {
      switchView(sub);
    } else if (sub === "enhanced" || sub === "notes" || sub === "transcript") {
      state.activeNoteTab = sub;
      var noteTabs = document.querySelectorAll("[data-note-tab]");
      for (var i = 0; i < noteTabs.length; i++) {
        noteTabs[i].setAttribute("aria-selected", noteTabs[i].getAttribute("data-note-tab") === sub ? "true" : "false");
      }
      syncNoteEditor();
    }
    if (ctx.routeTargetId) {
      selectMeeting(ctx.routeTargetId);
    }
  }

  function wireUI() {
    var viewTabs = document.querySelectorAll("[data-view-tab]");
    for (var t = 0; t < viewTabs.length; t++) {
      viewTabs[t].addEventListener("click", function (ev) {
        switchView(ev.currentTarget.getAttribute("data-view-tab"));
      });
    }

    $("btn-new-meeting").addEventListener("click", function () {
      switchView("workbench");
      $("meeting-form").classList.toggle("tone-hidden");
    });
    $("btn-cancel-meeting").addEventListener("click", function () {
      $("meeting-form").classList.add("tone-hidden");
    });
    $("btn-toggle-rules").addEventListener("click", function () {
      switchView("workbench");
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
      }).catch(function (err) { setStatus(err, "error"); });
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
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-run-recipe").addEventListener("click", function () {
      var ids = state.meetings.map(function (m) { return m.id; });
      if (!ids.length) return;
      var recipe = state.rules.find(function (r) { return r.kind === "recipe" && r.enabled; });
      client.api("POST", "/recipes/run", {
        body: { recipe_id: recipe ? recipe.id : "", meeting_ids: ids }
      }).then(function (res) {
        $("recipe-output").textContent = (res.body && res.body.summary_md) || "";
        $("recipe-output").classList.remove("tone-hidden");
        setStatus(client.t("Recipe completed", "跨会提取已完成"), "success");
      }).catch(function (err) { setStatus(err, "error"); });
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
        .catch(function (err) { setStatus(err, "error"); });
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
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-evolve-diff").addEventListener("click", function () {
      var mt = state.activeMeeting;
      if (!mt) return;
      client.api("POST", "/meetings/" + encodeURIComponent(mt.id) + "/evolve-diff", { body: {} })
        .then(function (res) {
          var q = (res.body && res.body.queued_count) || 0;
          setStatus(client.t("Extracted " + q + " glossary evolution candidate(s)", "已提取 " + q + " 条纠错演进候选"), "success");
        }).catch(function (err) { setStatus(err, "error"); });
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
        .catch(function (err) { setStatus(err, "error"); });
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
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("claim-speaker-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var mt = state.activeMeeting;
      var speakerId = $("claim-speaker-id").value.trim();
      var displayName = $("claim-display-name").value.trim();
      if (!mt || !speakerId || !displayName) return;
      client.api("POST", "/meetings/" + encodeURIComponent(mt.id) + "/speakers/claim", {
        body: {
          speaker_id: speakerId,
          display_name: displayName,
          save_voiceprint: $("claim-save-vp").checked
        }
      }).then(function (res) {
        $("claim-speaker-id").value = "";
        $("claim-display-name").value = "";
        if (res.body && res.body.meeting) state.activeMeeting = res.body.meeting;
        renderDetail();
        setStatus(client.t("Speaker claimed", "发言人已认领"), "success");
      }).catch(function (err) { setStatus(err, "error"); });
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
      }).catch(function (err) { setStatus(err, "error"); });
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
        setStatus(client.t("Please enter the audio file path first.", "请先填写音频文件路径。"), "error");
        return;
      }
      client.api("POST", "/meetings/" + encodeURIComponent(state.selectedId) + "/transcribe", {
        body: { rel_path: relPath, consent_ack: true, auto_enhance: true }
      }).then(function (res) {
        state.activeMeeting = res.body;
        renderDetail();
        setStatus(client.t("Transcription finished", "音频转写完成"), "success");
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("audio-file").addEventListener("change", function (ev) {
      var file = ev.target.files && ev.target.files[0];
      if (!file || !state.selectedId) return;
      if (state.localObjectUrl) URL.revokeObjectURL(state.localObjectUrl);
      state.localObjectUrl = URL.createObjectURL(file);
      $("audio-player").src = state.localObjectUrl;

      var mimeType = file.type || "audio/mpeg";
      var relPath = $("audio-rel-path").value.trim() || ("meetings/" + state.selectedId + "/" + file.name);
      setStatus(client.t("Uploading audio...", "正在上传音频文件..."));

      var issuedTicket = null;
      issueTicket("audio_upload", mimeType, { relPath: relPath, silent: true, rethrow: true })
        .then(function (ticketData) {
          issuedTicket = ticketData || {};
          var uploadUrl = issuedTicket.stream_url ||
            (issuedTicket.attachment && issuedTicket.attachment.stream_url) ||
            issuedTicket.preview_upload_url ||
            "";
          if (!uploadUrl) {
            var missingErr = new Error("Audio upload ticket did not return a stream URL");
            missingErr.code = "VFS_UPLOAD_FAILED";
            throw missingErr;
          }
          return client.vfsStreamUpload(uploadUrl, file, {
            contentType: mimeType,
            filename: file.name
          });
        })
        .then(function (uploadRes) {
          var finalRelPath = (issuedTicket && issuedTicket.rel_path) || relPath;
          if (finalRelPath) {
            $("audio-rel-path").value = finalRelPath;
          }
          var uuidRe = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
          var candidateFileId = (uploadRes && (uploadRes.file_id || (uploadRes.body && (uploadRes.body.file_id || uploadRes.body.id)))) || "";
          var attachmentBody = {
            filename: file.name,
            mime_type: mimeType,
            size_bytes: file.size,
            kind: "audio"
          };
          if (typeof candidateFileId === "string" && uuidRe.test(candidateFileId.trim())) {
            attachmentBody.file_id = candidateFileId.trim();
          }
          return client.api("POST", "/meetings/" + encodeURIComponent(state.selectedId) + "/attachments", {
            body: attachmentBody
          });
        })
        .then(function () {
          ev.target.value = "";
          selectMeeting(state.selectedId);
          setStatus(client.t("Audio uploaded and attached", "音频已上传并关联至会议"), "success");
        })
        .catch(function (err) {
          ev.target.value = "";
          setStatus(err, "error");
        });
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
        }).catch(function (err) { setStatus(err, "error"); });
      };
      reader.readAsDataURL(file);
    });

    $("btn-save-vp-policy").addEventListener("click", function () {
      client.api("PUT", "/voiceprints/policy", {
        body: { policy: $("vp-policy-select").value }
      }).then(function () {
        setStatus(client.t("Voiceprint policy updated", "声纹策略已更新"), "success");
        loadVoiceprintsAndGlossary();
      }).catch(function (err) { setStatus(err, "error"); });
    });
    $("btn-refresh-vp").addEventListener("click", function () { loadVoiceprintsAndGlossary(); });

    $("voiceprint-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var name = $("vp-name").value.trim();
      if (!name) return;
      var vecRaw = $("vp-embedding").value.trim();
      var vec = [];
      if (vecRaw) {
        try {
          vec = JSON.parse(vecRaw);
        } catch (_err) {
          setStatus(client.t("Please enter a valid number array for the voiceprint vector.", "声纹向量格式有误，请输入有效的数字数组。"), "error");
          return;
        }
      }
      var aliasesRaw = $("vp-aliases").value.trim();
      var aliases = aliasesRaw ? aliasesRaw.split(",").map(function (s) { return s.trim(); }).filter(Boolean) : [];
      client.api("POST", "/voiceprints", {
        body: {
          display_name: name,
          role: $("vp-role").value,
          aliases: aliases,
          source_tag: $("vp-source-tag").value.trim() || "default",
          embedding_192d: vec,
          space_slug: client.getContext().spaceSlug || "default"
        }
      }).then(function () {
        $("vp-name").value = "";
        $("vp-aliases").value = "";
        $("vp-embedding").value = "";
        setStatus(client.t("Voiceprint enrolled", "声纹已注册"), "success");
        loadVoiceprintsAndGlossary();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("glossary-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var kind = $("gl-kind").value;
      client.api("POST", "/glossary", {
        body: {
          space_slug: client.getContext().spaceSlug || "default",
          kind: kind,
          term: $("gl-term").value.trim(),
          wrong_pattern: $("gl-wrong").value.trim(),
          right_text: $("gl-right").value.trim(),
          match_mode: $("gl-mode").value
        }
      }).then(function () {
        $("gl-term").value = "";
        $("gl-wrong").value = "";
        $("gl-right").value = "";
        setStatus(client.t("Glossary term added", "词条已添加"), "success");
        loadVoiceprintsAndGlossary();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-refresh-capture").addEventListener("click", function () { loadCaptureSessions(); });

    $("capture-session-form").addEventListener("submit", function (e) {
      e.preventDefault();
      client.api("POST", "/capture-sessions", {
        body: {
          space_slug: client.getContext().spaceSlug || "default",
          title: $("cap-title").value.trim(),
          source_type: $("cap-source").value,
          channel_layout: $("cap-layout").value,
          device_id: $("cap-device").value.trim()
        }
      }).then(function (res) {
        $("cap-title").value = "";
        if (res.body && res.body.id) $("seg-session-id").value = res.body.id;
        setStatus(client.t("Capture session started", "已新建采集会话"), "success");
        loadCaptureSessions();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("capture-segment-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var sid = $("seg-session-id").value.trim();
      var sha = $("seg-sha256").value.trim();
      if (!sid || !sha) return;
      client.api("POST", "/capture-sessions/" + encodeURIComponent(sid) + "/segments", {
        body: {
          seq_no: Number($("seg-seq").value || 0),
          start_ms: Number($("seg-start-ms").value || 0),
          end_ms: Number($("seg-end-ms").value || 30000),
          sha256: sha,
          audio_fingerprint: $("seg-fp").value.trim()
        }
      }).then(function (res) {
        var dup = res.body && res.body.is_duplicate;
        setStatus(dup ? client.t("Duplicate segment skipped", "检测到重复分段，已自动去重") : client.t("Segment registered", "分段已登记"), "success");
        loadCaptureSessions();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("promote-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) {
        setStatus(client.t("Select a meeting first.", "请先在左侧选择要晋升的会议。"), "error");
        return;
      }
      var targetSlug = $("promote-target-space").value.trim();
      if (!targetSlug) return;
      client.api("POST", "/meetings/" + encodeURIComponent(state.selectedId) + "/promote", {
        body: {
          target_space_slug: targetSlug,
          strip_raw_audio: $("promote-strip-audio").checked,
          redact_speakers: $("promote-redact-speakers").checked,
          redact_pii: $("promote-redact-pii").checked,
          include_voiceprint_matches: $("promote-include-vp").checked,
          note: $("promote-note").value.trim()
        }
      }).then(function (res) {
        var summary = client.t("Promoted to /" + targetSlug, "已晋升至 /" + targetSlug);
        renderPreviewCard($("promote-preview"), summary, res.body);
        setStatus(summary, "success");
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("honest-search-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var spaceSlug = client.getContext().spaceSlug || "";
      client.api("POST", "/search/honest", {
        body: {
          space_slug: spaceSlug,
          query: $("honest-query").value.trim(),
          speaker: $("honest-speaker").value.trim(),
          limit: Number($("honest-limit").value || 10),
          include_private_personal: $("honest-include-private").checked
        }
      }).then(function (res) {
        renderHonestSearchResult(res.body || {});
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-refresh-proposals").addEventListener("click", function () { loadActionProposals(); });

    $("proposal-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) {
        setStatus(client.t("Select a meeting first.", "请先选择会议。"), "error");
        return;
      }
      var payloadObj = {};
      var rawPayload = $("prop-payload").value.trim();
      if (rawPayload) {
        try {
          payloadObj = JSON.parse(rawPayload);
        } catch (_err) {
          setStatus(client.t("Please enter valid JSON for the action payload.", "动作参数 JSON 格式有误，请检查后重试。"), "error");
          return;
        }
      }
      client.api("POST", "/meetings/" + encodeURIComponent(state.selectedId) + "/action-proposals", {
        body: {
          title: $("prop-title").value.trim(),
          action_uri: $("prop-action-uri").value.trim(),
          evidence_uri: $("prop-evidence-uri").value.trim(),
          risk_level: $("prop-risk").value,
          summary: $("prop-summary").value.trim(),
          payload: payloadObj,
          draft: $("prop-draft").checked
        }
      }).then(function () {
        $("prop-title").value = "";
        $("prop-summary").value = "";
        setStatus(client.t("Action proposal created", "动作提案已创建"), "success");
        loadActionProposals();
      }).catch(function (err) { setStatus(err, "error"); });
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
  setStatus(client.t("Connecting to workspace...", "正在连接工作台..."));

  client.onLocaleChange(function () {
    applyI18n();
    renderMeetingList();
    renderDetail();
  });

  client.onRouteChange(function (ctx, prev) {
    applyI18n();
    if (!prev || ctx.spaceSlug !== prev.spaceSlug) {
      state.selectedId = ctx.routeTargetId || "";
      state.activeMeeting = null;
      loadMeetings();
      if (state.activeView === "voiceprints") loadVoiceprintsAndGlossary();
      else if (state.activeView === "capture") loadCaptureSessions();
      return;
    }
    applyDeepLink(ctx);
  });

  client.onReady(function (ctx) {
    applyI18n();
    setStatus("");
    loadASRStatus();
    loadVoiceprintPolicy();
    if (ctx && ctx.routeTargetId) {
      state.selectedId = ctx.routeTargetId;
    }
    loadMeetings();
    if (ctx && ctx.routeSubTarget) {
      applyDeepLink(ctx);
    }
  });
})();
