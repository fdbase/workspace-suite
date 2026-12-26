(function (global) {
  "use strict";

  var CHANNEL = "fdbase.shell.rpc";
  var INIT_TYPE = "fdbase:rpc-init";
  var THEME_EVENT = "theme_state_changed";
  var ROUTE_EVENT = "route_state_changed";
  var LOCALE_EVENT = "locale_state_changed";

  var port = null;
  var contextReady = false;
  var nextId = 1;
  var pending = Object.create(null);
  var readyCallbacks = [];
  var contextState = {
    locale: "en",
    spaceSlug: "",
    routeTargetId: "",
    routeSubTarget: "",
    routeQuery: {}
  };
  var themeListeners = [];
  var routeListeners = [];
  var localeListeners = [];
  var contextListeners = [];

  function cloneQuery(q) {
    if (!q || typeof q !== "object") return {};
    var out = {};
    var keys = Object.keys(q);
    for (var i = 0; i < keys.length; i++) {
      var k = keys[i];
      if (q[k] !== undefined && q[k] !== null) {
        out[k] = String(q[k]);
      }
    }
    return out;
  }

  function snapshotContext() {
    return {
      locale: contextState.locale,
      spaceSlug: contextState.spaceSlug,
      routeTargetId: contextState.routeTargetId,
      routeSubTarget: contextState.routeSubTarget,
      routeQuery: cloneQuery(contextState.routeQuery)
    };
  }

  function pickDefined(obj, keys) {
    if (!obj || typeof obj !== "object") return undefined;
    for (var i = 0; i < keys.length; i++) {
      if (Object.prototype.hasOwnProperty.call(obj, keys[i]) && obj[keys[i]] !== undefined && obj[keys[i]] !== null) {
        return obj[keys[i]];
      }
    }
    return undefined;
  }

  function applyLocaleToDocument(locale) {
    var root = document.documentElement;
    if (root && typeof locale === "string" && locale.trim()) {
      root.setAttribute("lang", locale.trim());
    }
  }

  function notifyListeners(list, nextSnap, prevSnap) {
    var copy = list.slice();
    for (var i = 0; i < copy.length; i++) {
      try {
        copy[i](nextSnap, prevSnap);
      } catch (_e) {
        // ignore listener errors
      }
    }
  }

  function applyRouteUpdate(params, emit) {
    if (!params || typeof params !== "object") return;
    var prev = snapshotContext();
    var nextSpace = pickDefined(params, ["spaceSlug", "space_slug"]);
    var nextTarget = pickDefined(params, ["routeTargetId", "route_target_id", "targetId", "target_id"]);
    var nextSub = pickDefined(params, ["routeSubTarget", "route_sub_target", "subTarget", "sub_target"]);
    var nextQuery = pickDefined(params, ["routeQuery", "route_query", "query"]);
    var nextLocale = pickDefined(params, ["locale"]);

    if (nextSpace !== undefined) contextState.spaceSlug = String(nextSpace);
    if (nextTarget !== undefined) contextState.routeTargetId = String(nextTarget);
    if (nextSub !== undefined) contextState.routeSubTarget = String(nextSub);
    if (nextQuery !== undefined && typeof nextQuery === "object") {
      contextState.routeQuery = cloneQuery(nextQuery);
    }
    if (nextLocale !== undefined && String(nextLocale).trim()) {
      contextState.locale = String(nextLocale).trim();
      applyLocaleToDocument(contextState.locale);
    }

    if (emit) {
      var next = snapshotContext();
      notifyListeners(routeListeners, next, prev);
      notifyListeners(contextListeners, next, prev);
    }
  }

  function applyLocaleUpdate(params, emit) {
    var nextLocale = typeof params === "string"
      ? params
      : pickDefined(params, ["locale", "lang", "language"]);
    if (!nextLocale || !String(nextLocale).trim()) return;
    var prev = snapshotContext();
    contextState.locale = String(nextLocale).trim();
    applyLocaleToDocument(contextState.locale);
    if (emit) {
      var next = snapshotContext();
      notifyListeners(localeListeners, next, prev);
      notifyListeners(contextListeners, next, prev);
    }
  }

  function applyTheme(snapshot) {
    if (!snapshot || typeof snapshot !== "object") return;
    var root = document.documentElement;
    if (!root) return;
    if (snapshot.mode === "dark" || snapshot.mode === "light") {
      root.setAttribute("data-theme", snapshot.mode);
    }
    if (snapshot.tokens && typeof snapshot.tokens === "object") {
      var keys = Object.keys(snapshot.tokens);
      for (var i = 0; i < keys.length; i++) {
        var k = keys[i];
        var v = snapshot.tokens[k];
        if (k.indexOf("--tone-") === 0 && typeof v === "string" && v.trim()) {
          root.style.setProperty(k, v.trim());
        }
      }
    }
    for (var j = 0; j < themeListeners.length; j++) {
      try {
        themeListeners[j](snapshot);
      } catch (_e) {
        // ignore listener errors
      }
    }
  }

  function handlePortMessage(event) {
    var msg = event && event.data;
    if (!msg || typeof msg !== "object" || msg.channel !== CHANNEL || msg.version !== 1) {
      return;
    }
    if (msg.event === THEME_EVENT) {
      applyTheme(msg.params);
      return;
    }
    if (msg.event === ROUTE_EVENT) {
      applyRouteUpdate(msg.params, true);
      return;
    }
    if (msg.event === LOCALE_EVENT) {
      applyLocaleUpdate(msg.params, true);
      return;
    }
    if (msg.id !== undefined && pending[msg.id]) {
      var entry = pending[msg.id];
      delete pending[msg.id];
      if (msg.ok) {
        entry.resolve(msg.result);
      } else {
        var detail = msg.errorDetail && msg.errorDetail.message ? msg.errorDetail.message : (msg.error || "RPC_ERROR");
        var err = new Error(detail);
        err.code = (msg.errorDetail && msg.errorDetail.code) || msg.error || "RPC_ERROR";
        if (msg.errorDetail && typeof msg.errorDetail.status === "number") {
          err.status = msg.errorDetail.status;
        }
        entry.reject(err);
      }
    }
  }

  function rpcCall(method, params, transferables) {
    if (!port) {
      var disconnected = new Error("Host bridge is not connected");
      disconnected.code = "BRIDGE_DISCONNECTED";
      return Promise.reject(disconnected);
    }
    var id = nextId++;
    return new Promise(function (resolve, reject) {
      pending[id] = { resolve: resolve, reject: reject };
      var payload = {
        channel: CHANNEL,
        version: 1,
        id: id,
        method: method,
        params: params || {}
      };
      if (transferables && transferables.length > 0) {
        port.postMessage(payload, transferables);
      } else {
        port.postMessage(payload);
      }
    });
  }

  function flushReady() {
    var snap = snapshotContext();
    var list = readyCallbacks.slice();
    readyCallbacks.length = 0;
    for (var i = 0; i < list.length; i++) {
      try {
        list[i](snap);
      } catch (_e) {
        // ignore callback errors
      }
    }
  }

  function bindPort(transferredPort) {
    if (!transferredPort || port) return;
    port = transferredPort;
    contextReady = false;
    port.onmessage = handlePortMessage;
    if (typeof port.start === "function") {
      port.start();
    }
    Promise.all([
      rpcCall("get_context", {}).catch(function () { return {}; }),
      rpcCall("get_theme_state", {}).catch(function () { return null; })
    ]).then(function (results) {
      if (results[0] && typeof results[0] === "object") {
        applyRouteUpdate(results[0], false);
        applyLocaleUpdate(results[0], false);
      }
      if (results[1]) {
        applyTheme(results[1]);
      }
      contextReady = true;
      flushReady();
    });
  }

  global.addEventListener("message", function (event) {
    var data = event && event.data;
    if (!data || typeof data !== "object") return;
    if (data.type === INIT_TYPE && data.channel === CHANNEL && data.version === 1 && event.ports && event.ports.length > 0) {
      bindPort(event.ports[0]);
    }
  });

  function isZh() {
    var loc = (contextState.locale || navigator.language || "en").toLowerCase();
    return loc.indexOf("zh") === 0;
  }

  function t(en, zh) {
    return isZh() ? zh : en;
  }

  function toArrayBuffer(input) {
    if (!input) {
      return Promise.reject(new Error("Missing binary payload"));
    }
    if (input instanceof ArrayBuffer) {
      return Promise.resolve(input);
    }
    if (typeof ArrayBuffer !== "undefined" && ArrayBuffer.isView && ArrayBuffer.isView(input)) {
      return Promise.resolve(input.buffer.slice(input.byteOffset, input.byteOffset + input.byteLength));
    }
    if (typeof input.arrayBuffer === "function") {
      return input.arrayBuffer();
    }
    if (typeof FileReader !== "undefined" && typeof Blob !== "undefined" && input instanceof Blob) {
      return new Promise(function (resolve, reject) {
        var reader = new FileReader();
        reader.onload = function () { resolve(reader.result); };
        reader.onerror = function () { reject(reader.error || new Error("Failed to read file bytes")); };
        reader.readAsArrayBuffer(input);
      });
    }
    return Promise.reject(new Error("Unsupported binary payload type"));
  }

  function decodeBase64ToUint8Array(b64) {
    var bin = global.atob(String(b64 || ""));
    var len = bin.length;
    var bytes = new Uint8Array(len);
    for (var i = 0; i < len; i++) {
      bytes[i] = bin.charCodeAt(i);
    }
    return bytes;
  }

  var CANONICAL_UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

  function isCanonicalUUID(val) {
    return typeof val === "string" && CANONICAL_UUID_RE.test(val.trim());
  }

  function extractValidUUIDFileId(obj) {
    if (!obj || typeof obj !== "object") return "";
    var candidates = [
      obj.file_id,
      obj.id,
      obj.body && obj.body.file_id,
      obj.body && obj.body.id
    ];
    for (var i = 0; i < candidates.length; i++) {
      if (isCanonicalUUID(candidates[i])) {
        return candidates[i].trim();
      }
    }
    return "";
  }

  function vfsStreamUpload(streamUrl, fileOrBlob, opts) {
    opts = opts || {};
    var url = String(streamUrl || "").trim();
    if (!url) {
      var badUrl = new Error("Upload stream URL is required");
      badUrl.code = "INVALID_STREAM_URL";
      return Promise.reject(badUrl);
    }
    var contentType = opts.contentType || (fileOrBlob && fileOrBlob.type) || "application/octet-stream";
    var filename = opts.filename || (fileOrBlob && fileOrBlob.name) || "";
    var method = (opts.method || "PUT").toUpperCase();

    function fetchFallback(buf) {
      if (typeof global.fetch !== "function") {
        var noFetch = new Error("Direct upload transport is unavailable");
        noFetch.code = "UPLOAD_UNAVAILABLE";
        return Promise.reject(noFetch);
      }
      var bodyPayload = (typeof Blob !== "undefined" && fileOrBlob instanceof Blob) ? fileOrBlob : buf;
      return global.fetch(url, {
        method: method,
        headers: { "Content-Type": contentType },
        body: bodyPayload,
        credentials: "same-origin"
      }).then(function (resp) {
        if (!resp.ok) {
          var err = new Error("Upload failed with HTTP " + resp.status);
          err.status = resp.status;
          err.code = "VFS_UPLOAD_FAILED";
          throw err;
        }
        return resp.text().catch(function () { return ""; }).then(function (txt) {
          var parsed = null;
          if (txt) {
            try { parsed = JSON.parse(txt); } catch (_e) { parsed = null; }
          }
          return {
            ok: true,
            status: resp.status,
            size: buf.byteLength,
            contentType: contentType,
            transport: "fetch",
            file_id: extractValidUUIDFileId(parsed),
            body: parsed
          };
        });
      });
    }

    return toArrayBuffer(fileOrBlob).then(function (buf) {
      if (!buf || buf.byteLength === 0) {
        var emptyErr = new Error("Cannot upload an empty file");
        emptyErr.code = "EMPTY_FILE";
        throw emptyErr;
      }
      if (!port) {
        return fetchFallback(buf);
      }
      // Clone a backup view only if non-sandbox fallback might be needed; keep zero-copy transfer for bridge.
      var transferBuf = buf.slice(0);
      return rpcCall("vfs_stream_upload", {
        url: url,
        stream_url: url,
        method: method,
        contentType: contentType,
        content_type: contentType,
        filename: filename,
        size: transferBuf.byteLength,
        data: transferBuf
      }, [transferBuf]).then(function (res) {
        if (res && res.ok === false) {
          var err = new Error((res.error && res.error.message) || res.message || ("Upload failed with HTTP " + (res.status || 0)));
          err.status = res.status || 0;
          err.code = (res.error && res.error.code) || "VFS_UPLOAD_FAILED";
          err.response = res;
          throw err;
        }
        var normalized = res && typeof res === "object"
          ? Object.assign({}, res)
          : { ok: true, status: 200, size: buf.byteLength, contentType: contentType, transport: "bridge" };
        normalized.file_id = extractValidUUIDFileId(normalized);
        return normalized;
      }).catch(function (err) {
        if (err && (err.code === "METHOD_NOT_FOUND" || err.code === "UNSUPPORTED_METHOD") && typeof global.fetch === "function") {
          return fetchFallback(buf);
        }
        throw err;
      });
    });
  }

  function vfsStreamBlob(streamUrl, mimeType) {
    var url = String(streamUrl || "").trim();
    if (!url) {
      var badUrl = new Error("Stream URL is required");
      badUrl.code = "INVALID_STREAM_URL";
      return Promise.reject(badUrl);
    }

    function wrapBlob(blob, contentType) {
      var finalType = contentType || (blob && blob.type) || mimeType || "application/octet-stream";
      var typedBlob = (blob instanceof Blob && blob.type === finalType) ? blob : new Blob([blob], { type: finalType });
      var objectUrl = (typeof URL !== "undefined" && URL.createObjectURL) ? URL.createObjectURL(typedBlob) : "";
      return {
        blob: typedBlob,
        objectUrl: objectUrl,
        contentType: finalType,
        size: typedBlob.size
      };
    }

    function fetchFallback() {
      if (typeof global.fetch !== "function") {
        var noFetch = new Error("Stream download transport is unavailable");
        noFetch.code = "DOWNLOAD_UNAVAILABLE";
        return Promise.reject(noFetch);
      }
      return global.fetch(url, { method: "GET", credentials: "same-origin" }).then(function (resp) {
        if (!resp.ok) {
          var err = new Error("Download failed with HTTP " + resp.status);
          err.status = resp.status;
          err.code = "VFS_DOWNLOAD_FAILED";
          throw err;
        }
        var ct = resp.headers ? (resp.headers.get("Content-Type") || mimeType || "") : (mimeType || "");
        return resp.blob().then(function (b) { return wrapBlob(b, ct); });
      });
    }

    if (!port) {
      return fetchFallback();
    }

    return rpcCall("vfs_stream_blob", {
      url: url,
      stream_url: url,
      mimeType: mimeType || "",
      mime_type: mimeType || ""
    }).then(function (res) {
      if (!res || res.ok === false) {
        var err = new Error((res && res.error && res.error.message) || "Failed to load media stream");
        err.status = (res && res.status) || 0;
        err.code = (res && res.error && res.error.code) || "VFS_DOWNLOAD_FAILED";
        err.response = res;
        throw err;
      }
      var ct = res.contentType || res.content_type || res.mimeType || res.mime_type || mimeType || "application/octet-stream";
      if (typeof Blob !== "undefined" && res.blob instanceof Blob) {
        return wrapBlob(res.blob, ct);
      }
      if (res.data instanceof ArrayBuffer || (ArrayBuffer.isView && ArrayBuffer.isView(res.data))) {
        return wrapBlob(new Blob([res.data], { type: ct }), ct);
      }
      if (typeof res.bodyBase64 === "string" || typeof res.body_base64 === "string") {
        var bytes = decodeBase64ToUint8Array(res.bodyBase64 || res.body_base64);
        return wrapBlob(new Blob([bytes], { type: ct }), ct);
      }
      var invalid = new Error("Host returned an empty media stream");
      invalid.code = "VFS_EMPTY_STREAM";
      throw invalid;
    }).catch(function (err) {
      if (err && (err.code === "METHOD_NOT_FOUND" || err.code === "UNSUPPORTED_METHOD") && typeof global.fetch === "function") {
        return fetchFallback();
      }
      throw err;
    });
  }

  function cleanFieldLabel(loc) {
    var s = String(loc || "").trim();
    if (!s) return "";
    s = s.replace(/^body\./i, "").replace(/^query\./i, "").replace(/^path\./i, "");
    return s;
  }

  function presentError(err) {
    if (!err) {
      return {
        summary: t("An unexpected error occurred. Please try again.", "发生未知错误，请稍后重试。"),
        details: "",
        status: 0,
        code: ""
      };
    }

    var res = err.response || null;
    var body = (res && res.body && typeof res.body === "object") ? res.body : (err.problem || null);
    var status = typeof err.status === "number" && err.status > 0
      ? err.status
      : (res && typeof res.status === "number" ? res.status : (body && typeof body.status === "number" ? body.status : 0));
    var code = String(
      (body && body.error && body.error.code) ||
      (body && body.code) ||
      err.code ||
      ""
    ).trim();
    var rfcTitle = String((body && body.title) || "").trim();
    var rfcDetail = String(
      (body && body.detail) ||
      (body && body.error && body.error.message) ||
      ""
    ).trim();
    var validationErrors = (body && Array.isArray(body.errors)) ? body.errors : [];
    var requestId = String((body && (body.request_id || body.instance)) || "").trim();
    var rawMessage = (err instanceof Error || (typeof err === "object" && err.message))
      ? String(err.message || "")
      : String(err);

    var summary = "";
    var lowerCode = code.toLowerCase();

    if (status === 422 || validationErrors.length > 0) {
      if (validationErrors.length > 0) {
        var first = validationErrors[0] || {};
        var field = cleanFieldLabel(first.location || first.field);
        summary = field
          ? t("Please check the \"" + field + "\" field and try again.", "请检查「" + field + "」填写内容后重试。")
          : t("Some input values are invalid. Please review the form and try again.", "部分填写内容格式有误，请检查后重试。");
      } else {
        summary = t("Some input values could not be processed. Please review and try again.", "提交的内容未能通过校验，请检查后重试。");
      }
    } else if (lowerCode === "meetings_voiceprint_forbidden") {
      summary = t("Voiceprint features are disabled by workspace policy.", "当前工作区策略未开启声纹功能，请联系管理员调整策略。");
    } else if (lowerCode === "meetings_raw_burned" || lowerCode === "raw_purged" || status === 410) {
      summary = t("The original audio or transcript has expired under the retention policy.", "原始音频或逐字稿已按保留策略过期清理。");
    } else if (lowerCode === "meetings_evidence_mismatch") {
      summary = t("The selected quote no longer matches the meeting transcript.", "所选引文与会议逐字稿不一致，请重新定位证据片段。");
    } else if (lowerCode === "empty_file") {
      summary = t("The selected file is empty. Please choose another file.", "所选文件为空，请重新选择有效文件。");
    } else if (lowerCode === "bridge_disconnected") {
      summary = t("Lost connection to the workspace host. Please reload the page.", "与主工作台的连接已断开，请刷新页面后重试。");
    } else if (status === 401 || lowerCode === "unauthorized") {
      summary = t("Your session has expired. Please sign in again.", "登录状态已失效，请重新登录后再试。");
    } else if (status === 403 || lowerCode === "forbidden") {
      summary = t("You do not have permission to perform this action.", "您暂无权限执行此操作。");
    } else if (status === 404 || lowerCode === "not_found") {
      summary = t("The requested item could not be found or has been removed.", "未找到对应内容，可能已被删除或移动。");
    } else if (status === 409 || lowerCode === "conflict") {
      summary = t("This item already exists or was updated elsewhere. Please refresh and retry.", "内容已存在或已被他人更新，请刷新后重试。");
    } else if (status === 413 || lowerCode === "too_large") {
      summary = t("The file is too large to upload. Please choose a smaller file.", "文件体积超出限制，请选择更小的文件重试。");
    } else if (status === 429 || lowerCode === "rate_limited") {
      summary = t("Too many requests. Please wait a moment and try again.", "操作过于频繁，请稍后再试。");
    } else if (status === 400 || lowerCode === "invalid_input" || lowerCode === "invalid_json") {
      summary = t("Please check your input and try again.", "提交的信息有误，请检查后重试。");
    } else if (status === 502 || status === 503 || status === 504 || lowerCode === "service_unavailable" || lowerCode === "asr_failed") {
      summary = t("The service is temporarily unavailable. Please try again shortly.", "相关服务暂时不可用，请稍后重试。");
    } else if (lowerCode === "vfs_upload_failed") {
      summary = t("Audio upload did not complete. Please check your connection and retry.", "音频上传未完成，请检查网络或存储服务后重试。");
    } else if (lowerCode === "vfs_download_failed") {
      summary = t("Unable to load the audio stream right now. Please try again.", "暂时无法加载音频流，请稍后重试。");
    } else {
      summary = t("Something went wrong while completing your request. Please try again.", "处理请求时遇到异常，请稍后重试。");
    }

    var detailLines = [];
    if (status) detailLines.push("HTTP " + status);
    if (code) detailLines.push("Code: " + code);
    if (rfcTitle) detailLines.push("Title: " + rfcTitle);
    if (rfcDetail) detailLines.push("Detail: " + rfcDetail);
    if (validationErrors.length > 0) {
      for (var i = 0; i < validationErrors.length; i++) {
        var ve = validationErrors[i] || {};
        detailLines.push("Field " + (ve.location || ve.field || "#") + ": " + (ve.message || "invalid"));
      }
    }
    if (requestId) detailLines.push("Ref: " + requestId);
    if (rawMessage && rawMessage !== rfcDetail && rawMessage !== summary) {
      detailLines.push("Message: " + rawMessage);
    }

    return {
      summary: summary,
      details: detailLines.join("\n"),
      status: status,
      code: code
    };
  }

  function el(tag, attrs, children) {
    var node = document.createElement(tag);
    if (attrs) {
      var keys = Object.keys(attrs);
      for (var i = 0; i < keys.length; i++) {
        var k = keys[i];
        var v = attrs[k];
        if (v === undefined || v === null || v === false) continue;
        if (k === "class") {
          node.className = v;
        } else if (k === "text") {
          node.textContent = String(v);
        } else if (k === "checked") {
          node.checked = Boolean(v);
        } else if (k === "value") {
          node.value = String(v);
        } else if (k.indexOf("on") === 0 && typeof v === "function") {
          node.addEventListener(k.slice(2).toLowerCase(), v);
        } else {
          node.setAttribute(k, v === true ? "" : String(v));
        }
      }
    }
    if (children) {
      if (!Array.isArray(children)) children = [children];
      for (var j = 0; j < children.length; j++) {
        var child = children[j];
        if (child === undefined || child === null || child === false) continue;
        if (typeof child === "string" || typeof child === "number") {
          node.appendChild(document.createTextNode(String(child)));
        } else {
          node.appendChild(child);
        }
      }
    }
    return node;
  }

  function clearNode(node) {
    while (node && node.firstChild) {
      node.removeChild(node.firstChild);
    }
  }

  function renderStatus(box, msgOrErr, kind) {
    if (!box) return;
    clearNode(box);
    if (!msgOrErr) {
      box.className = "tone-banner tone-hidden";
      return;
    }
    var isErrObj = typeof msgOrErr === "object" && msgOrErr !== null;
    var effectiveKind = kind || (isErrObj ? "error" : "");
    box.className = "tone-banner" + (effectiveKind === "error" ? " is-error" : effectiveKind === "success" ? " is-success" : "");

    if (effectiveKind === "error" && isErrObj) {
      var info = presentError(msgOrErr);
      var children = [el("div", { class: "tone-banner-summary", text: info.summary })];
      if (info.details) {
        children.push(el("details", { class: "tone-error-details" }, [
          el("summary", { text: t("Technical details", "查看技术详情") }),
          el("pre", { class: "tone-code-block", text: info.details })
        ]));
      }
      box.appendChild(el("div", { class: "tone-banner-body" }, children));
      return;
    }

    box.textContent = String(msgOrErr);
  }

  function addListener(list, fn) {
    if (typeof fn !== "function") return function () {};
    list.push(fn);
    return function () {
      var idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    };
  }

  function createPluginClient(slug) {
    var routePrefix = "/api/v1/ext/routes/" + slug;
    return {
      slug: slug,
      routePrefix: routePrefix,
      isConnected: function () {
        return Boolean(port);
      },
      isReady: function () {
        return contextReady;
      },
      getContext: function () {
        return snapshotContext();
      },
      isZh: isZh,
      t: t,
      presentError: presentError,
      renderStatus: renderStatus,
      vfsStreamUpload: vfsStreamUpload,
      vfsStreamBlob: vfsStreamBlob,
      onReady: function (fn) {
        if (typeof fn !== "function") return;
        if (contextReady) {
          fn(snapshotContext());
        } else {
          readyCallbacks.push(fn);
        }
      },
      onThemeChange: function (fn) {
        return addListener(themeListeners, fn);
      },
      onRouteChange: function (fn) {
        return addListener(routeListeners, fn);
      },
      onLocaleChange: function (fn) {
        return addListener(localeListeners, fn);
      },
      onContextChange: function (fn) {
        return addListener(contextListeners, fn);
      },
      api: function (method, subPath, opts) {
        opts = opts || {};
        var cleanPath = String(subPath || "/");
        if (cleanPath.charAt(0) !== "/") cleanPath = "/" + cleanPath;
        var fullPath = cleanPath.indexOf(routePrefix) === 0 ? cleanPath : routePrefix + cleanPath;
        var params = {
          method: (method || "GET").toUpperCase(),
          path: fullPath
        };
        if (opts.query) params.query = opts.query;
        if (opts.headers) params.headers = opts.headers;
        if (opts.body !== undefined) params.body = opts.body;
        return rpcCall("api_proxy", params).then(function (res) {
          if (!res || !res.ok) {
            var body = res && res.body && typeof res.body === "object" ? res.body : null;
            var errMsg = "HTTP " + (res ? res.status : "ERROR");
            var errCode = "";
            if (body && body.error) {
              errMsg = body.error.message || body.error.code || errMsg;
              errCode = body.error.code || "";
            } else if (body && (body.detail || body.title)) {
              errMsg = body.detail || body.title;
              errCode = body.code || "";
            }
            var err = new Error(errMsg);
            err.status = res ? res.status : 0;
            err.code = errCode;
            err.problem = body;
            err.response = res;
            throw err;
          }
          return res;
        });
      },
      openResourceDrawer: function (uri, title) {
        return rpcCall("open_resource_drawer", {
          uri: uri,
          spaceSlug: contextState.spaceSlug || "",
          title: title || ""
        });
      },
      navigateUri: function (uri) {
        return rpcCall("navigate_uri", { uri: uri });
      }
    };
  }

  global.FDBaseSuite = {
    CHANNEL: CHANNEL,
    INIT_TYPE: INIT_TYPE,
    THEME_EVENT: THEME_EVENT,
    ROUTE_EVENT: ROUTE_EVENT,
    LOCALE_EVENT: LOCALE_EVENT,
    createClient: createPluginClient,
    el: el,
    clearNode: clearNode,
    applyTheme: applyTheme,
    presentError: presentError,
    renderStatus: renderStatus,
    vfsStreamUpload: vfsStreamUpload,
    vfsStreamBlob: vfsStreamBlob
  };
})(window);
