(function (global) {
  "use strict";

  var CHANNEL = "fdbase.shell.rpc";
  var INIT_TYPE = "fdbase:rpc-init";
  var THEME_EVENT = "theme_state_changed";

  var port = null;
  var nextId = 1;
  var pending = Object.create(null);
  var readyCallbacks = [];
  var contextState = { locale: "en", spaceSlug: "" };
  var themeListeners = [];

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
    if (msg.id !== undefined && pending[msg.id]) {
      var entry = pending[msg.id];
      delete pending[msg.id];
      if (msg.ok) {
        entry.resolve(msg.result);
      } else {
        var detail = msg.errorDetail && msg.errorDetail.message ? msg.errorDetail.message : (msg.error || "RPC_ERROR");
        var err = new Error(detail);
        err.code = (msg.errorDetail && msg.errorDetail.code) || msg.error || "RPC_ERROR";
        entry.reject(err);
      }
    }
  }

  function rpcCall(method, params) {
    if (!port) {
      return Promise.reject(new Error("FDBase host MessageChannel bridge is not connected"));
    }
    var id = nextId++;
    return new Promise(function (resolve, reject) {
      pending[id] = { resolve: resolve, reject: reject };
      port.postMessage({
        channel: CHANNEL,
        version: 1,
        id: id,
        method: method,
        params: params || {}
      });
    });
  }

  function flushReady() {
    var list = readyCallbacks.slice();
    readyCallbacks.length = 0;
    for (var i = 0; i < list.length; i++) {
      try {
        list[i](contextState);
      } catch (_e) {
        // ignore callback errors
      }
    }
  }

  function bindPort(transferredPort) {
    if (!transferredPort || port) return;
    port = transferredPort;
    port.onmessage = handlePortMessage;
    if (typeof port.start === "function") {
      port.start();
    }
    Promise.all([
      rpcCall("get_context", {}).catch(function () { return {}; }),
      rpcCall("get_theme_state", {}).catch(function () { return null; })
    ]).then(function (results) {
      if (results[0] && typeof results[0] === "object") {
        contextState = {
          locale: results[0].locale || "en",
          spaceSlug: results[0].spaceSlug || ""
        };
      }
      if (results[1]) {
        applyTheme(results[1]);
      }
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

  function createPluginClient(slug) {
    var routePrefix = "/api/v1/ext/routes/" + slug;
    return {
      slug: slug,
      routePrefix: routePrefix,
      isConnected: function () {
        return Boolean(port);
      },
      getContext: function () {
        return contextState;
      },
      isZh: isZh,
      t: function (en, zh) {
        return isZh() ? zh : en;
      },
      onReady: function (fn) {
        if (port) {
          fn(contextState);
        } else {
          readyCallbacks.push(fn);
        }
      },
      onThemeChange: function (fn) {
        themeListeners.push(fn);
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
            var errMsg = "HTTP " + (res ? res.status : "ERROR");
            if (res && res.body && res.body.error) {
              errMsg = res.body.error.message || res.body.error.code || errMsg;
            }
            var err = new Error(errMsg);
            err.status = res ? res.status : 0;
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
    createClient: createPluginClient,
    el: el,
    clearNode: clearNode,
    applyTheme: applyTheme
  };
})(window);
