(function () {
  "use strict";

  var Suite = window.FDBaseSuite;
  var client = Suite.createClient("workspace-calendar");
  var el = Suite.el;
  var clearNode = Suite.clearNode;

  var state = {
    view: "week",
    anchor: new Date(),
    calendars: [],
    selectedCalendarId: "",
    events: [],
    lastSpaceSlug: "",
    highlightedEventId: ""
  };

  function $(id) { return document.getElementById(id); }

  function setStatus(msg, kind) {
    client.renderStatus($("status-banner"), msg, kind);
  }

  function applyI18n() {
    $("app-title").textContent = client.t("Calendar", "协作日历");
    $("tab-week").textContent = client.t("Week", "周视图");
    $("tab-month").textContent = client.t("Month", "月视图");
    $("btn-find-slots").textContent = client.t("Find Slots", "智能空档");
    $("btn-import-ics").textContent = client.t("Import .ics", "导入 .ics");
    $("btn-export-ics").textContent = client.t("Export .ics", "导出 .ics");
    $("btn-new-event").textContent = client.t("New Event", "新建日程");
    $("lbl-calendars").textContent = client.t("Calendars", "日历列表");
    $("lbl-cal-name").textContent = client.t("Name", "日历名称");
    $("lbl-cal-tz").textContent = client.t("Timezone", "时区");
    $("lbl-cal-vis").textContent = client.t("Visibility", "可见性");
    $("btn-save-cal").textContent = client.t("Create", "创建");
    $("btn-cancel-cal").textContent = client.t("Cancel", "取消");
    $("lbl-create-event").textContent = client.t("Create Event", "新建日程");
    $("btn-cancel-event").textContent = client.t("Close", "关闭");
    $("lbl-ev-title").textContent = client.t("Title", "标题");
    $("lbl-ev-loc").textContent = client.t("Location", "地点");
    $("lbl-ev-start").textContent = client.t("Start", "开始时间");
    $("lbl-ev-end").textContent = client.t("End", "结束时间");
    $("lbl-ev-rrule").textContent = client.t("Repeat", "重复规则");
    $("lbl-ev-conf").textContent = client.t("Conference URL", "会议链接");
    $("lbl-ev-desc").textContent = client.t("Description", "备注");
    $("btn-submit-event").textContent = client.t("Save Event", "保存日程");
    $("lbl-import-ics").textContent = client.t("Import Calendar (.ics)", "导入日历 (.ics)");
    $("lbl-import-content").textContent = client.t("Calendar file content (.ics)", "日历文件内容 (.ics)");
    $("btn-submit-import").textContent = client.t("Import", "导入");
    $("btn-close-import").textContent = client.t("Close", "关闭");
    $("lbl-slots-title").textContent = client.t("Available Meeting Slots", "可用会议空档");
    $("lbl-slots-dur").textContent = client.t("Duration (min)", "时长（分钟）");
    $("lbl-slots-tz").textContent = client.t("Timezone", "时区");
    $("btn-run-slots").textContent = client.t("Search Slots", "查询空档");
    $("btn-close-slots").textContent = client.t("Close", "关闭");
    $("btn-today").textContent = client.t("Today", "今天");
    $("lbl-events").textContent = client.t("Events", "日程列表");
    $("lbl-ics-title").textContent = client.t("Exported Calendar (.ics)", "导出的日历 (.ics)");
    $("btn-copy-ics").textContent = client.t("Copy", "复制");
    $("btn-close-ics").textContent = client.t("Close", "关闭");
    var ctx = client.getContext();
    $("space-badge").textContent = ctx.spaceSlug ? ("/" + ctx.spaceSlug) : "";
  }

  function isoLocalInput(date) {
    var d = new Date(date.getTime() - date.getTimezoneOffset() * 60000);
    return d.toISOString().slice(0, 16);
  }

  function sameDay(a, b) {
    return a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
  }

  function currentWindowBounds() {
    var anchor = new Date(state.anchor.getFullYear(), state.anchor.getMonth(), state.anchor.getDate());
    var start, end;
    if (state.view === "week") {
      var dow = anchor.getDay();
      start = new Date(anchor);
      start.setDate(anchor.getDate() - dow);
      end = new Date(start);
      end.setDate(start.getDate() + 7);
    } else {
      start = new Date(anchor.getFullYear(), anchor.getMonth(), 1);
      end = new Date(anchor.getFullYear(), anchor.getMonth() + 1, 1);
    }
    return { start: start, end: end };
  }

  function renderCalendars() {
    var list = $("calendar-list");
    clearNode(list);
    if (!state.calendars.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No calendars yet", "暂无日历") }));
      return;
    }
    state.calendars.forEach(function (cal) {
      var active = cal.id === state.selectedCalendarId;
      var item = el("div", { class: "tone-list-item" + (active ? " is-active" : "") }, [
        el("button", {
          type: "button",
          class: "tone-item-row",
          "aria-current": active ? "true" : "false",
          onClick: function () {
            state.selectedCalendarId = cal.id;
            renderCalendars();
            loadEvents();
          }
        }, [
          el("span", { class: "tone-item-title", text: cal.name }),
          el("span", { class: "tone-badge", text: cal.timezone || "UTC" })
        ]),
        el("div", { class: "tone-item-row" }, [
          el("span", {
            class: "tone-item-meta",
            text: (cal.visibility || "shared") + (cal.is_read_only ? client.t(" · read-only", " · 只读") : "")
          }),
          el("button", {
            type: "button",
            class: "tone-btn tone-btn-sm tone-btn-danger",
            text: client.t("Delete", "删除"),
            onClick: function (ev) {
              ev.stopPropagation();
              client.api("DELETE", "/calendars/" + encodeURIComponent(cal.id))
                .then(function () {
                  if (state.selectedCalendarId === cal.id) state.selectedCalendarId = "";
                  setStatus(client.t("Calendar deleted", "已删除日历"), "success");
                  loadCalendars();
                })
                .catch(function (err) { setStatus(err, "error"); });
            }
          })
        ])
      ]);
      list.appendChild(item);
    });
  }

  function renderScheduleGrid() {
    var grid = $("schedule-grid");
    clearNode(grid);
    var anchor = new Date(state.anchor.getFullYear(), state.anchor.getMonth(), state.anchor.getDate());
    var today = new Date();
    var days = [];
    if (state.view === "week") {
      var dow = anchor.getDay();
      var start = new Date(anchor);
      start.setDate(anchor.getDate() - dow);
      for (var i = 0; i < 7; i++) {
        var d = new Date(start);
        d.setDate(start.getDate() + i);
        days.push(d);
      }
      $("period-heading").textContent =
        days[0].toISOString().slice(0, 10) + " — " + days[6].toISOString().slice(0, 10);
    } else {
      var first = new Date(anchor.getFullYear(), anchor.getMonth(), 1);
      var last = new Date(anchor.getFullYear(), anchor.getMonth() + 1, 0);
      for (var day = 1; day <= last.getDate(); day++) {
        days.push(new Date(anchor.getFullYear(), anchor.getMonth(), day));
      }
      $("period-heading").textContent = first.getFullYear() + "-" + String(first.getMonth() + 1).padStart(2, "0");
    }

    days.forEach(function (d) {
      var dayEvents = state.events.filter(function (ev) {
        if (!ev.start_utc) return false;
        return sameDay(new Date(ev.start_utc), d);
      });
      var children = [
        el("div", { class: "tone-calendar-day-num", text: String(d.getDate()).padStart(2, "0") + "/" + String(d.getMonth() + 1).padStart(2, "0") })
      ];
      dayEvents.slice(0, 3).forEach(function (ev) {
        children.push(el("div", { class: "tone-event-chip", text: ev.title }));
      });
      if (dayEvents.length > 3) {
        children.push(el("span", { class: "tone-item-meta", text: "+" + (dayEvents.length - 3) }));
      }
      grid.appendChild(el("div", { class: "tone-calendar-day" + (sameDay(d, today) ? " is-today" : "") }, children));
    });
  }

  function renderEvents() {
    var list = $("event-list");
    clearNode(list);
    $("event-count").textContent = String(state.events.length);
    if (!state.events.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No events in this period", "当前时间段暂无日程") }));
      return;
    }
    state.events.forEach(function (ev) {
      var targetId = ev.event_id || ev.id;
      var startStr = ev.start_utc ? new Date(ev.start_utc).toLocaleString() : "";
      var endStr = ev.end_utc ? new Date(ev.end_utc).toLocaleTimeString() : "";
      var metaParts = [startStr + (endStr ? " – " + endStr : "")];
      if (ev.location) metaParts.push(ev.location);
      if (ev.is_recurring || ev.rrule) metaParts.push(client.t("Recurring", "重复"));

      var actions = [];
      if (ev.is_recurring && ev.recurrence_id) {
        actions.push(el("button", {
          type: "button",
          class: "tone-btn tone-btn-sm",
          text: client.t("Skip Once", "仅删此次"),
          onClick: function () {
            client.api("DELETE", "/events/" + encodeURIComponent(targetId), {
              query: { scope: "single", recurrence_id: ev.recurrence_id }
            }).then(function () {
              setStatus(client.t("Occurrence removed", "已移除该次重复日程"), "success");
              loadEvents();
            }).catch(function (err) { setStatus(err, "error"); });
          }
        }));
      }
      actions.push(el("button", {
        type: "button",
        class: "tone-btn tone-btn-sm tone-btn-danger",
        text: client.t("Delete", "删除"),
        onClick: function () {
          client.api("DELETE", "/events/" + encodeURIComponent(targetId), { query: { scope: "series" } })
            .then(function () {
              setStatus(client.t("Event deleted", "已删除日程"), "success");
              loadEvents();
            })
            .catch(function (err) { setStatus(err, "error"); });
        }
      }));

      var highlighted = state.highlightedEventId && targetId === state.highlightedEventId;
      var row = el("div", { class: "tone-row" + (highlighted ? " is-active" : "") }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: ev.title }),
          el("span", { class: "tone-item-meta", text: metaParts.join(" · ") }),
          ev.description ? el("span", { class: "tone-item-meta", text: ev.description }) : null
        ]),
        el("div", { class: "tone-inline" }, actions)
      ]);
      list.appendChild(row);
    });
  }

  function loadCalendars(preferredTargetId) {
    var spaceSlug = client.getContext().spaceSlug || "";
    return client.api("GET", "/calendars", { query: spaceSlug ? { space_slug: spaceSlug } : undefined })
      .then(function (res) {
        state.calendars = (res.body && (res.body.calendars || res.body.items)) || [];
        if (preferredTargetId) {
          var matchedCal = state.calendars.some(function (c) { return c.id === preferredTargetId; });
          if (matchedCal) {
            state.selectedCalendarId = preferredTargetId;
          } else {
            state.highlightedEventId = preferredTargetId;
          }
        }
        if (state.selectedCalendarId && !state.calendars.some(function (c) { return c.id === state.selectedCalendarId; })) {
          state.selectedCalendarId = "";
        }
        if (!state.selectedCalendarId && state.calendars.length > 0) {
          state.selectedCalendarId = state.calendars[0].id;
        }
        renderCalendars();
        return loadEvents();
      })
      .catch(function (err) { setStatus(err, "error"); });
  }

  function loadEvents() {
    var bounds = currentWindowBounds();
    var query = {
      start: bounds.start.toISOString(),
      end: bounds.end.toISOString()
    };
    var spaceSlug = client.getContext().spaceSlug || "";
    if (spaceSlug) query.space_slug = spaceSlug;
    if (state.selectedCalendarId) query.calendar_id = state.selectedCalendarId;
    return client.api("GET", "/events", { query: query })
      .then(function (res) {
        state.events = (res.body && (res.body.events || res.body.items)) || [];
        renderScheduleGrid();
        renderEvents();
      })
      .catch(function (err) { setStatus(err, "error"); });
  }

  function applyRouteContext(ctx, forceReload) {
    ctx = ctx || client.getContext();
    $("space-badge").textContent = ctx.spaceSlug ? ("/" + ctx.spaceSlug) : "";

    var viewChanged = false;
    if (ctx.routeSubTarget === "month" && state.view !== "month") {
      state.view = "month";
      $("tab-week").setAttribute("aria-selected", "false");
      $("tab-month").setAttribute("aria-selected", "true");
      viewChanged = true;
    } else if (ctx.routeSubTarget === "week" && state.view !== "week") {
      state.view = "week";
      $("tab-week").setAttribute("aria-selected", "true");
      $("tab-month").setAttribute("aria-selected", "false");
      viewChanged = true;
    }

    var spaceChanged = (ctx.spaceSlug || "") !== state.lastSpaceSlug;
    state.lastSpaceSlug = ctx.spaceSlug || "";
    if (forceReload || spaceChanged) {
      state.selectedCalendarId = "";
      state.highlightedEventId = "";
      return loadCalendars(ctx.routeTargetId || "");
    }
    if (ctx.routeTargetId) {
      var matchedCal = state.calendars.some(function (c) { return c.id === ctx.routeTargetId; });
      if (matchedCal && state.selectedCalendarId !== ctx.routeTargetId) {
        state.selectedCalendarId = ctx.routeTargetId;
        renderCalendars();
        return loadEvents();
      }
      state.highlightedEventId = ctx.routeTargetId;
      if (viewChanged) return loadEvents();
      renderEvents();
      return;
    }
    if (viewChanged) {
      return loadEvents();
    }
  }

  function wireUI() {
    $("tab-week").addEventListener("click", function () {
      state.view = "week";
      $("tab-week").setAttribute("aria-selected", "true");
      $("tab-month").setAttribute("aria-selected", "false");
      loadEvents();
    });
    $("tab-month").addEventListener("click", function () {
      state.view = "month";
      $("tab-week").setAttribute("aria-selected", "false");
      $("tab-month").setAttribute("aria-selected", "true");
      loadEvents();
    });
    $("btn-prev").addEventListener("click", function () {
      if (state.view === "week") state.anchor.setDate(state.anchor.getDate() - 7);
      else state.anchor.setMonth(state.anchor.getMonth() - 1);
      loadEvents();
    });
    $("btn-next").addEventListener("click", function () {
      if (state.view === "week") state.anchor.setDate(state.anchor.getDate() + 7);
      else state.anchor.setMonth(state.anchor.getMonth() + 1);
      loadEvents();
    });
    $("btn-today").addEventListener("click", function () {
      state.anchor = new Date();
      loadEvents();
    });
    $("btn-toggle-cal-form").addEventListener("click", function () {
      $("cal-form").classList.toggle("tone-hidden");
    });
    $("btn-cancel-cal").addEventListener("click", function () {
      $("cal-form").classList.add("tone-hidden");
    });
    $("cal-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var name = $("cal-name").value.trim();
      if (!name) return;
      client.api("POST", "/calendars", {
        body: {
          space_slug: client.getContext().spaceSlug || "default",
          name: name,
          timezone: $("cal-tz").value.trim() || "UTC",
          visibility: $("cal-visibility").value || "shared"
        }
      }).then(function (res) {
        $("cal-name").value = "";
        $("cal-form").classList.add("tone-hidden");
        if (res.body && res.body.id) state.selectedCalendarId = res.body.id;
        setStatus(client.t("Calendar created", "已创建日历"), "success");
        loadCalendars();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-new-event").addEventListener("click", function () {
      var now = new Date();
      now.setMinutes(0, 0, 0);
      var end = new Date(now.getTime() + 3600000);
      if (!$("ev-start").value) $("ev-start").value = isoLocalInput(now);
      if (!$("ev-end").value) $("ev-end").value = isoLocalInput(end);
      $("event-form").classList.toggle("tone-hidden");
    });
    $("btn-cancel-event").addEventListener("click", function () {
      $("event-form").classList.add("tone-hidden");
    });
    $("event-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedCalendarId) {
        setStatus(client.t("Create or select a calendar first", "请先创建或选择一个日历"), "error");
        return;
      }
      var title = $("ev-title").value.trim();
      if (!title) return;
      client.api("POST", "/events", {
        body: {
          calendar_id: state.selectedCalendarId,
          title: title,
          location: $("ev-location").value.trim(),
          conference_url: $("ev-conf").value.trim(),
          description: $("ev-desc").value.trim(),
          rrule: $("ev-rrule").value.trim(),
          start_utc: new Date($("ev-start").value).toISOString(),
          end_utc: new Date($("ev-end").value).toISOString()
        }
      }).then(function () {
        $("ev-title").value = "";
        $("ev-location").value = "";
        $("ev-conf").value = "";
        $("ev-desc").value = "";
        $("ev-rrule").value = "";
        $("event-form").classList.add("tone-hidden");
        setStatus(client.t("Event created", "已创建日程"), "success");
        loadEvents();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-import-ics").addEventListener("click", function () {
      $("import-ics-form").classList.toggle("tone-hidden");
    });
    $("btn-close-import").addEventListener("click", function () {
      $("import-ics-form").classList.add("tone-hidden");
    });
    $("import-ics-form").addEventListener("submit", function (e) {
      e.preventDefault();
      if (!state.selectedCalendarId) {
        setStatus(client.t("Select a calendar to import into", "请先选择要导入的日历"), "error");
        return;
      }
      var raw = $("ics-import-input").value.trim();
      if (!raw) return;
      client.api("POST", "/calendars/" + encodeURIComponent(state.selectedCalendarId) + "/import-ics", {
        body: { ics_content: raw }
      }).then(function (res) {
        var r = res.body || {};
        $("ics-import-input").value = "";
        $("import-ics-form").classList.add("tone-hidden");
        setStatus(client.t("Imported " + (r.imported || 0) + " event(s)", "已导入 " + (r.imported || 0) + " 条日程"), "success");
        loadEvents();
      }).catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-find-slots").addEventListener("click", function () {
      $("slots-panel").classList.toggle("tone-hidden");
    });
    $("btn-close-slots").addEventListener("click", function () {
      $("slots-panel").classList.add("tone-hidden");
    });
    $("slots-form").addEventListener("submit", function (e) {
      e.preventDefault();
      var bounds = currentWindowBounds();
      var dur = parseInt($("slots-duration").value, 10) || 30;
      var tz = $("slots-tz").value.trim() || "UTC";
      var body = {
        start: bounds.start.toISOString(),
        end: bounds.end.toISOString(),
        duration_minutes: dur,
        timezone: tz,
        max_results: 8
      };
      if (state.selectedCalendarId) body.calendar_ids = [state.selectedCalendarId];
      client.api("POST", "/find-slots", { body: body })
        .then(function (res) {
          var slots = (res.body && res.body.slots) || [];
          var list = $("slots-list");
          clearNode(list);
          if (!slots.length) {
            list.appendChild(el("div", { class: "tone-empty", text: client.t("No free slots found", "未找到空闲时段") }));
            return;
          }
          slots.forEach(function (sl) {
            list.appendChild(el("div", { class: "tone-row" }, [
              el("span", { class: "tone-item-meta", text: sl.weekday + " · " + sl.start_local + " → " + sl.end_local })
            ]));
          });
        })
        .catch(function (err) { setStatus(err, "error"); });
    });

    $("btn-export-ics").addEventListener("click", function () {
      if (!state.selectedCalendarId) {
        setStatus(client.t("Select a calendar to export", "请选择要导出的日历"), "error");
        return;
      }
      client.api("GET", "/calendars/" + encodeURIComponent(state.selectedCalendarId) + "/export.ics")
        .then(function (res) {
          var text = typeof res.body === "string" ? res.body : JSON.stringify(res.body, null, 2);
          $("ics-output").textContent = text;
          $("ics-panel").classList.remove("tone-hidden");
          setStatus(client.t("Exported .ics calendar", "已生成 .ics 日历文件"), "success");
        })
        .catch(function (err) { setStatus(err, "error"); });
    });
    $("btn-copy-ics").addEventListener("click", function () {
      var text = $("ics-output").textContent || "";
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(function () {
          setStatus(client.t("Copied .ics to clipboard", "已复制 .ics 内容"), "success");
        }).catch(function () {});
      }
    });
    $("btn-close-ics").addEventListener("click", function () {
      $("ics-panel").classList.add("tone-hidden");
    });

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape") {
        $("event-form").classList.add("tone-hidden");
        $("cal-form").classList.add("tone-hidden");
        $("ics-panel").classList.add("tone-hidden");
        $("import-ics-form").classList.add("tone-hidden");
        $("slots-panel").classList.add("tone-hidden");
      }
    });
  }

  wireUI();
  applyI18n();
  renderScheduleGrid();
  setStatus(client.t("Connecting...", "正在连接..."));

  client.onLocaleChange(function () {
    applyI18n();
    renderCalendars();
    renderScheduleGrid();
    renderEvents();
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
