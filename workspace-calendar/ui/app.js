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
    events: []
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
    $("app-title").textContent = client.t("Calendar", "协作日历");
    $("tab-week").textContent = client.t("Week", "周视图");
    $("tab-month").textContent = client.t("Month", "月视图");
    $("btn-export-ics").textContent = client.t("Export .ics", "导出 .ics");
    $("btn-new-event").textContent = client.t("New Event", "新建日程");
    $("lbl-calendars").textContent = client.t("Calendars", "日历列表");
    $("lbl-cal-name").textContent = client.t("Name", "日历名称");
    $("lbl-cal-tz").textContent = client.t("Timezone", "时区");
    $("btn-save-cal").textContent = client.t("Create", "创建");
    $("btn-cancel-cal").textContent = client.t("Cancel", "取消");
    $("lbl-create-event").textContent = client.t("Create Event", "新建日程");
    $("btn-cancel-event").textContent = client.t("Close", "关闭");
    $("lbl-ev-title").textContent = client.t("Title", "标题");
    $("lbl-ev-loc").textContent = client.t("Location", "地点");
    $("lbl-ev-start").textContent = client.t("Start", "开始时间");
    $("lbl-ev-end").textContent = client.t("End", "结束时间");
    $("lbl-ev-desc").textContent = client.t("Description", "备注");
    $("btn-submit-event").textContent = client.t("Save Event", "保存日程");
    $("btn-today").textContent = client.t("Today", "今天");
    $("lbl-events").textContent = client.t("Events", "日程列表");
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

  function renderCalendars() {
    var list = $("calendar-list");
    clearNode(list);
    if (!state.calendars.length) {
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No calendars yet", "暂无日历") }));
      return;
    }
    state.calendars.forEach(function (cal) {
      var active = cal.id === state.selectedCalendarId;
      var btn = el("button", {
        type: "button",
        class: "tone-list-item" + (active ? " is-active" : ""),
        "aria-current": active ? "true" : "false",
        onClick: function () {
          state.selectedCalendarId = cal.id;
          renderCalendars();
          loadEvents();
        }
      }, [
        el("div", { class: "tone-item-row" }, [
          el("span", { class: "tone-item-title", text: cal.name }),
          el("span", { class: "tone-badge", text: cal.timezone || "UTC" })
        ]),
        el("span", { class: "tone-item-meta", text: cal.visibility || "shared" })
      ]);
      list.appendChild(btn);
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
      list.appendChild(el("div", { class: "tone-empty", text: client.t("No events in this calendar", "当前日历暂无日程") }));
      return;
    }
    state.events.forEach(function (ev) {
      var startStr = ev.start_utc ? new Date(ev.start_utc).toLocaleString() : "";
      var endStr = ev.end_utc ? new Date(ev.end_utc).toLocaleTimeString() : "";
      var row = el("div", { class: "tone-row" }, [
        el("div", { class: "tone-row-main" }, [
          el("span", { class: "tone-item-title", text: ev.title }),
          el("span", { class: "tone-item-meta", text: startStr + (endStr ? " – " + endStr : "") + (ev.location ? " · " + ev.location : "") }),
          ev.description ? el("span", { class: "tone-item-meta", text: ev.description }) : null
        ]),
        el("button", {
          type: "button",
          class: "tone-btn tone-btn-sm tone-btn-danger",
          text: client.t("Delete", "删除"),
          onClick: function () {
            client.api("DELETE", "/events/" + encodeURIComponent(ev.id))
              .then(function () {
                setStatus(client.t("Event deleted", "已删除日程"), "success");
                loadEvents();
              })
              .catch(function (err) { setStatus(err.message, "error"); });
          }
        })
      ]);
      list.appendChild(row);
    });
  }

  function loadCalendars() {
    var spaceSlug = client.getContext().spaceSlug || "";
    return client.api("GET", "/calendars", { query: spaceSlug ? { space_slug: spaceSlug } : undefined })
      .then(function (res) {
        state.calendars = (res.body && res.body.calendars) || [];
        if (!state.selectedCalendarId && state.calendars.length > 0) {
          state.selectedCalendarId = state.calendars[0].id;
        }
        renderCalendars();
        return loadEvents();
      })
      .catch(function (err) { setStatus(err.message, "error"); });
  }

  function loadEvents() {
    var query = {};
    var spaceSlug = client.getContext().spaceSlug || "";
    if (spaceSlug) query.space_slug = spaceSlug;
    if (state.selectedCalendarId) query.calendar_id = state.selectedCalendarId;
    return client.api("GET", "/events", { query: query })
      .then(function (res) {
        state.events = (res.body && res.body.events) || [];
        renderScheduleGrid();
        renderEvents();
      })
      .catch(function (err) { setStatus(err.message, "error"); });
  }

  function wireUI() {
    $("tab-week").addEventListener("click", function () {
      state.view = "week";
      $("tab-week").setAttribute("aria-selected", "true");
      $("tab-month").setAttribute("aria-selected", "false");
      renderScheduleGrid();
    });
    $("tab-month").addEventListener("click", function () {
      state.view = "month";
      $("tab-week").setAttribute("aria-selected", "false");
      $("tab-month").setAttribute("aria-selected", "true");
      renderScheduleGrid();
    });
    $("btn-prev").addEventListener("click", function () {
      if (state.view === "week") state.anchor.setDate(state.anchor.getDate() - 7);
      else state.anchor.setMonth(state.anchor.getMonth() - 1);
      renderScheduleGrid();
    });
    $("btn-next").addEventListener("click", function () {
      if (state.view === "week") state.anchor.setDate(state.anchor.getDate() + 7);
      else state.anchor.setMonth(state.anchor.getMonth() + 1);
      renderScheduleGrid();
    });
    $("btn-today").addEventListener("click", function () {
      state.anchor = new Date();
      renderScheduleGrid();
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
          timezone: $("cal-tz").value.trim() || "UTC"
        }
      }).then(function (res) {
        $("cal-name").value = "";
        $("cal-form").classList.add("tone-hidden");
        if (res.body && res.body.id) state.selectedCalendarId = res.body.id;
        setStatus(client.t("Calendar created", "已创建日历"), "success");
        loadCalendars();
      }).catch(function (err) { setStatus(err.message, "error"); });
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
          space_slug: client.getContext().spaceSlug || "default",
          title: title,
          location: $("ev-location").value.trim(),
          description: $("ev-desc").value.trim(),
          start_utc: new Date($("ev-start").value).toISOString(),
          end_utc: new Date($("ev-end").value).toISOString()
        }
      }).then(function () {
        $("ev-title").value = "";
        $("ev-location").value = "";
        $("ev-desc").value = "";
        $("event-form").classList.add("tone-hidden");
        setStatus(client.t("Event created", "已创建日程"), "success");
        loadEvents();
      }).catch(function (err) { setStatus(err.message, "error"); });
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
          setStatus(client.t("Exported RFC 5545 .ics calendar", "已生成 RFC 5545 .ics 文件"), "success");
        })
        .catch(function (err) { setStatus(err.message, "error"); });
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
      }
    });
  }

  wireUI();
  applyI18n();
  renderScheduleGrid();
  setStatus(client.t("Waiting for FDBase Shell bridge...", "正在连接 FDBase 主壳桥接通道..."));

  client.onReady(function () {
    applyI18n();
    setStatus("");
    loadCalendars();
  });
})();
