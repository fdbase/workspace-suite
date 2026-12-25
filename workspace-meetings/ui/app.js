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
    $("tab-workbench").textContent = client.t("Workbench", "会议工作台");
    $("tab-voiceprints").textContent = client.t("Voiceprints & Glossary", "声纹与热词");
    $("tab-capture").textContent = client.t("Capture & Promote", "采集与晋升");
    $("tab-honest").textContent = client.t("Honest Search & Proposals", "诚实检索与动作提案");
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
    $("lbl-audio").textContent = client.t("Audio & Attachments (Host Scoped Ticket)", "音频与附件（宿主签名 VFS 票据）");
    $("btn-ticket-upload").textContent = client.t("Issue Upload Ticket", "申请上传票据");
    $("btn-ticket-download").textContent = client.t("Issue Playback Ticket", "申请播放票据");
    $("btn-transcribe").textContent = client.t("Transcribe Audio", "触发 ASR 转写");
    $("lbl-vp-policy").textContent = client.t("Voiceprint Governance Policy (ADR-0011)", "声纹治理策略（ADR-0011）");
    $("btn-save-vp-policy").textContent = client.t("Update Policy", "保存策略");
    $("lbl-vp-library").textContent = client.t("Speaker Voiceprints (Multi-Prototype & Erasure)", "发言人声纹库（多原型 & 被遗忘权硬删）");
    $("btn-enroll-vp").textContent = client.t("Enroll Voiceprint", "注册声纹");
    $("lbl-glossary").textContent = client.t("ASR Glossary & Hotwords", "ASR 专属热词与纠错词库");
    $("btn-add-glossary").textContent = client.t("Add Term", "添加词条");
    $("lbl-evolution").textContent = client.t("Evolution Candidates Review Queue", "纠错演进候选审批队列");
    $("lbl-capture-sessions").textContent = client.t("Cross-Device Capture Sessions & 3-Layer Dedup", "跨设备采集会话与三层音频去重");
    $("btn-create-capture").textContent = client.t("Start Capture Session", "新建采集会话");
    $("btn-add-segment").textContent = client.t("Register Segment", "登记音频分段");
    $("lbl-promote").textContent = client.t("Explicit Cross-Space Promotion Gate", "显式跨空间晋升门禁");
    $("btn-promote-meeting").textContent = client.t("Promote Meeting", "晋升至目标空间");
    $("lbl-honest-search").textContent = client.t("7-State Honest Transcript Search", "诚实 7 态逐字稿检索");
    $("btn-run-honest-search").textContent = client.t("Run Honest Search", "执行诚实检索");
    $("lbl-proposals").textContent = client.t("HITL Ontology Action Proposals", "HITL 本体动作提案审批");
    $("btn-create-proposal").textContent = client.t("Create Proposal", "发起动作提案");
    var ctx = client.getContext();
    $("space-badge").textContent = ctx.spaceSlug ? ("/" + ctx.spaceSlug) : "";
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
          ? ("ASR: " + (st.model || "ready"))
          : client.t("ASR: unconfigured", "ASR: 未配置");
      })
      .catch(function () {
        $("asr-status-badge").textContent = "ASR: --";
      });
  }

  function loadVoiceprintPolicy() {
    return client.api("GET", "/voiceprints/policy")
      .then(function (res) {
        var policy = (res.body && res.body.policy) || "disabled";
        state.vpPolicy = policy;
        $("vp-policy-badge").textContent = policy;
        $("vp-policy-topbar-badge").textContent = "VP: " + policy;
        $("vp-policy-select").value = policy;
        return policy;
      })
      .catch(function () {
        $("vp-policy-topbar-badge").textContent = "VP: disabled";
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

  function syncPromoteLabel() {
    var mt = state.activeMeeting;
    $("promote-source-label").textContent = mt
      ? (client.t("Active meeting: ", "当前会议：") + mt.title + " (" + mt.id.slice(0, 8) + ")")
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
            el("span", { class: "tone-item-meta", text: pct + "% · " + (sp.turns || 0) + " turns · " + (sp.word_count || 0) + " words" })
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

  // --- ADR-0011 Step 1 Renderers: Voiceprints, Glossary, Evolution ---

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
        text: client.t("Erase", "硬删"),
        onClick: function () {
          client.api("DELETE", "/voiceprints/" + encodeURIComponent(vp.id))
            .then(function () {
              setStatus(client.t("Voiceprint permanently erased", "声纹与原型已永久硬删"), "success");
              loadVoiceprintsAndGlossary();
            }).catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      var aliasText = (vp.aliases && vp.aliases.length) ? (" · aliases: " + vp.aliases.join(", ")) : "";
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: vp.display_name }),
          el("span", { class: "tone-item-meta", text: (vp.role || "contact") + " · " + (vp.prototype_count || 0) + "/12 prototypes · dim=" + (vp.centroid_dim || 0) + " · " + (vp.consent_source || "explicit_enroll") + aliasText })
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
            .catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      var label = term.kind === "correction"
        ? (term.wrong_pattern + " -> " + term.right_text)
        : (term.term || term.right_text);
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: label }),
          el("span", { class: "tone-item-meta", text: term.kind + " · " + (term.match_mode || "literal") + " · hits=" + (term.hits || 0) })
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
          }).catch(function (err) { setStatus(err.message, "error"); });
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
          }).catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: cand.wrong_text + " -> " + cand.right_text }),
          el("span", { class: "tone-item-meta", text: "status=" + cand.status + " · occurrences=" + (cand.occurrences || 1) })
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
      .catch(function (err) { setStatus(err.message, "error"); });
  }

  // --- ADR-0011 Step 2 Renderers: Capture Sessions & Promotion ---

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
        text: client.t("Use ID", "填入 ID"),
        onClick: function () { $("seg-session-id").value = cs.id; }
      });
      var finBtn = el("button", {
        type: "button",
        class: "tone-btn tone-btn-primary tone-btn-sm",
        text: client.t("Finalize", "结束并去重"),
        onClick: function () {
          client.api("POST", "/capture-sessions/" + encodeURIComponent(cs.id) + "/finalize", { body: {} })
            .then(function (res) {
              $("capture-finalize-preview").textContent = JSON.stringify(res.body, null, 2);
              $("capture-finalize-preview").classList.remove("tone-hidden");
              setStatus(client.t("Capture session finalized", "采集会话已完成去重裁决"), "success");
              loadCaptureSessions();
              loadMeetings();
            }).catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      var meta = [
        cs.source_type,
        cs.channel_layout,
        "status=" + cs.status,
        cs.is_primary ? "PRIMARY" : "secondary"
      ];
      if (cs.meeting_id) meta.push("meeting=" + cs.meeting_id.slice(0, 8));
      if (cs.dedup_group_id) meta.push("group=" + cs.dedup_group_id.slice(0, 8));
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: (cs.device_id || "device") + " (" + cs.id.slice(0, 8) + ")" }),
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
      .catch(function (err) { setStatus(err.message, "error"); });
  }

  // --- ADR-0011 Step 3 Renderers: Honest Search & HITL Action Proposals ---

  function renderHonestSearchResult(res) {
    var badge = $("honest-status-badge");
    badge.textContent = res.status || "not_found";
    badge.className = "tone-badge " + (res.status === "found" ? "tone-badge-success" : res.status === "truncated" ? "tone-badge-warning" : "tone-badge-info");
    $("honest-message").textContent = (res.message || "") + " (hits=" + (res.total_hits || 0) + (res.truncated ? ", truncated" : "") + ")";

    var gapsBox = $("honest-gaps");
    clearNode(gapsBox);
    (res.missing_intervals || []).forEach(function (gap) {
      gapsBox.appendChild(el("div", { class: "tone-row" }, [
        el("span", { class: "tone-badge tone-badge-warning", text: "GAP: " + (gap.reason || "no_recording") }),
        el("span", { class: "tone-item-meta tone-mono", text: String(gap.start_utc_ms) + " .. " + String(gap.end_utc_ms) })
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
          el("span", { class: "tone-item-title", text: (hit.meeting_title || hit.meeting_id) + " [" + (hit.timestamp || (hit.start_ms + "ms")) + "] " + (hit.speaker || "") }),
          el("span", { class: "tone-item-meta", text: hit.text || "" }),
          el("span", { class: "tone-item-meta tone-mono", text: hit.evidence_uri || "" })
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
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No action proposals for active meeting", "当前会议暂无本体动作提案") }));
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
          }).catch(function (err) { setStatus(err.message, "error"); });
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
          }).catch(function (err) { setStatus(err.message, "error"); });
        }
      });
      var controls = [el("span", { class: "tone-badge", text: prop.status + " · " + (prop.risk_level || "L2") })];
      if (canDecide) {
        controls.push(approveBtn);
        controls.push(rejectBtn);
      }
      list.appendChild(el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: prop.title + " (" + prop.action_uri + ")" }),
          el("span", { class: "tone-item-meta", text: (prop.summary || "") + " · 15s clip: " + prop.playback_start_ms + "ms-" + prop.playback_end_ms + "ms" }),
          el("span", { class: "tone-item-meta tone-mono", text: prop.evidence_uri || "" })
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
      .catch(function (err) { setStatus(err.message, "error"); });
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
    $("detail-meta").textContent = (mt.source || "upload") + " · " + (mt.status || "ready") + " (" + (mt.progress_pct || 0) + "%) · " + (mt.retention_policy || "keep");
    $("enhance-template").value = mt.template_key || "general";
    if (!$("audio-rel-path").value) {
      $("audio-rel-path").placeholder = "meetings/" + mt.id + "/" + (mt.audio_filename || "audio.wav");
    }
    if (!$("prop-evidence-uri").value) {
      var slug = mt.space_slug || client.getContext().spaceSlug || "default";
      $("prop-evidence-uri").placeholder = "fdb://" + slug + "/ext:workspace-meetings/meeting/" + mt.id + "#t=0-15000";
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

    $("btn-evolve-diff").addEventListener("click", function () {
      var mt = state.activeMeeting;
      if (!mt) return;
      client.api("POST", "/meetings/" + encodeURIComponent(mt.id) + "/evolve-diff", { body: {} })
        .then(function (res) {
          var q = (res.body && res.body.queued_count) || 0;
          setStatus(client.t("Extracted " + q + " glossary evolution candidate(s)", "已提取 " + q + " 条纠错演进候选"), "success");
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

    // --- Step 1 UI handlers ---
    $("btn-save-vp-policy").addEventListener("click", function () {
      client.api("PUT", "/voiceprints/policy", {
        body: { policy: $("vp-policy-select").value }
      }).then(function () {
        setStatus(client.t("Voiceprint policy updated", "声纹策略已更新"), "success");
        loadVoiceprintsAndGlossary();
      }).catch(function (err) { setStatus(err.message, "error"); });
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
        } catch (err) {
          setStatus(client.t("Invalid JSON array for embedding", "声纹向量 JSON 数组格式错误"), "error");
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
      }).catch(function (err) { setStatus(err.message, "error"); });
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
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    // --- Step 2 UI handlers ---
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
      }).catch(function (err) { setStatus(err.message, "error"); });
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
        setStatus(dup ? client.t("Segment deduplicated (L1 exact hit)", "分段已 L1 精确去重命中") : client.t("Segment registered", "分段已登记"), "success");
        loadCaptureSessions();
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("promote-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) {
        setStatus(client.t("Select a meeting first", "请先在左侧选择要晋升的会议"), "error");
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
        $("promote-preview").textContent = JSON.stringify(res.body, null, 2);
        $("promote-preview").classList.remove("tone-hidden");
        setStatus(client.t("Meeting promoted to /" + targetSlug, "会议已显式晋升至 /" + targetSlug), "success");
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    // --- Step 3 UI handlers ---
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
      }).catch(function (err) { setStatus(err.message, "error"); });
    });

    $("btn-refresh-proposals").addEventListener("click", function () { loadActionProposals(); });

    $("proposal-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedId) {
        setStatus(client.t("Select a meeting first", "请先选择会议"), "error");
        return;
      }
      var payloadObj = {};
      var rawPayload = $("prop-payload").value.trim();
      if (rawPayload) {
        try {
          payloadObj = JSON.parse(rawPayload);
        } catch (err) {
          setStatus(client.t("Invalid JSON payload", "Payload JSON 格式错误"), "error");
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
        setStatus(client.t("Action proposal created", "本体动作提案已创建"), "success");
        loadActionProposals();
      }).catch(function (err) { setStatus(err.message, "error"); });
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
    loadVoiceprintPolicy();
    loadMeetings();
  });
})();
