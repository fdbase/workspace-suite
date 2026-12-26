#!/usr/bin/env node
/**
 * Static HCI v2.0 + Bridge Behavioral Guard for FDBase Workspace Suite UIs.
 * Zero external dependencies — runs with Node 18+.
 */
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(path.dirname(new URL(import.meta.url).pathname), "..");

const PLUGINS = [
  "workspace-calendar",
  "workspace-meetings",
  "workspace-projects",
  "workspace-hub-chat",
];

const BRIDGE_PATH = path.join(ROOT, "pkg/suitekit/ui/suite-bridge.js");
const TONE_CSS_PATH = path.join(ROOT, "pkg/suitekit/ui/tone.css");

const failures = [];
function check(condition, message) {
  if (!condition) failures.push(message);
}

// 1. JS syntax check via `node --check`
const jsFiles = [
  BRIDGE_PATH,
  ...PLUGINS.map((p) => path.join(ROOT, p, "ui/app.js")),
];
for (const file of jsFiles) {
  try {
    execFileSync(process.execPath, ["--check", file], { stdio: "pipe" });
  } catch (err) {
    failures.push(`Syntax error in ${path.relative(ROOT, file)}: ${err.stderr?.toString() || err.message}`);
  }
}

// 2. Shared static asset security guard (no literal http:// or https://)
for (const assetPath of [BRIDGE_PATH, TONE_CSS_PATH]) {
  const src = fs.readFileSync(assetPath, "utf8");
  check(!src.includes("http://") && !src.includes("https://"),
    `${path.relative(ROOT, assetPath)} must not contain literal http:// or https://`);
}

// 3. HCI v2.0 static checks across all 4 sidecar UIs
const FORBIDDEN_L0_PATTERNS = [
  { re: /setStatus\(\s*err\.message\b/, label: "raw err.message passed to setStatus" },
  { re: /renderStatus\([^)]*err\.message\b/, label: "raw err.message passed to renderStatus" },
  { re: /\bADR-\d{4}\b/, label: "internal ADR number in UI" },
  { re: /\bDECISIONS\s*#\d+\b/, label: "internal DECISIONS # reference in UI" },
  { re: /\bHITL\b/, label: "internal jargon 'HITL' in UI" },
  { re: /\bVP:\s/, label: "cryptic abbreviation 'VP:' in UI" },
  { re: /\bSSE\s*#|\bSSE\s+idle\b/, label: "protocol jargon 'SSE #/idle' in UI" },
  { re: /\bRoot\s*#/, label: "internal 'Root #' in UI" },
  { re: /["'`]seq\s/i, label: "internal 'seq ' label in UI" },
  { re: /\bseq(?:\s+no\.?|\s*#)/i, label: "internal 'Seq No' / 'Seq #' label in UI" },
  { re: /\bRFC\s*5545\b/, label: "protocol jargon 'RFC 5545' in UI" },
  { re: /\bpack_hash=/, label: "internal key 'pack_hash=' in UI" },
  { re: /\bproposed_by=/, label: "internal key 'proposed_by=' in UI" },
  { re: /\bapproved_by=/, label: "internal key 'approved_by=' in UI" },
  { re: /\bstale_reason=/, label: "internal key 'stale_reason=' in UI" },
];

for (const plugin of PLUGINS) {
  const htmlPath = path.join(ROOT, plugin, "ui/index.html");
  const appPath = path.join(ROOT, plugin, "ui/app.js");
  const html = fs.readFileSync(htmlPath, "utf8");
  const app = fs.readFileSync(appPath, "utf8");

  for (const { re, label } of FORBIDDEN_L0_PATTERNS) {
    check(!re.test(html), `${plugin}/ui/index.html violates HCI v2.0: ${label}`);
    check(!re.test(app), `${plugin}/ui/app.js violates HCI v2.0: ${label}`);
  }

  check(!/\bfetch\s*\(/.test(app), `${plugin}/ui/app.js must not call fetch() directly`);
  check(app.includes("client.renderStatus("), `${plugin}/ui/app.js must use client.renderStatus()`);
  check(app.includes("client.onRouteChange("), `${plugin}/ui/app.js must listen to client.onRouteChange()`);
  check(app.includes("client.onLocaleChange("), `${plugin}/ui/app.js must listen to client.onLocaleChange()`);
  check(app.includes("client.onReady("), `${plugin}/ui/app.js must register client.onReady()`);
}

// 4. Meetings audio upload must upload real bytes before registering /attachments
const meetingsApp = fs.readFileSync(path.join(ROOT, "workspace-meetings/ui/app.js"), "utf8");
const uploadIdx = meetingsApp.indexOf("client.vfsStreamUpload(");
const attachIdx = meetingsApp.indexOf("/attachments", uploadIdx > 0 ? uploadIdx : 0);
check(uploadIdx !== -1, "workspace-meetings/ui/app.js must call client.vfsStreamUpload()");
check(attachIdx > uploadIdx, "workspace-meetings/ui/app.js must register /attachments only after vfsStreamUpload()");
check(meetingsApp.includes("client.vfsStreamBlob("), "workspace-meetings/ui/app.js must use client.vfsStreamBlob() for playback");

// 5. Bridge behavioral tests in isolated VM using the real fdbase:rpc-init MessagePort protocol
async function runBridgeTests() {
  const bridgeCode = fs.readFileSync(BRIDGE_PATH, "utf8");
  const listeners = new Map();

  class FakePort {
    constructor() {
      this.onmessage = null;
      this.peer = null;
    }
    start() {}
    postMessage(data, _transfer) {
      if (this.peer && typeof this.peer.onmessage === "function") {
        queueMicrotask(() => this.peer.onmessage({ data }));
      }
    }
    close() {}
  }

  const hostPort = new FakePort();
  const clientPort = new FakePort();
  hostPort.peer = clientPort;
  clientPort.peer = hostPort;

  const uploadedTransfers = [];
  hostPort.onmessage = ({ data: msg }) => {
    if (!msg || msg.channel !== "fdbase.shell.rpc" || msg.version !== 1) return;
    if (msg.method === "get_context") {
      hostPort.postMessage({
        channel: "fdbase.shell.rpc",
        version: 1,
        id: msg.id,
        ok: true,
        result: {
          locale: "en",
          spaceSlug: "alpha",
          routeTargetId: "mtg-1",
          routeSubTarget: "workbench",
          routeQuery: { filter: "open" },
        },
      });
    } else if (msg.method === "get_theme_state") {
      hostPort.postMessage({
        channel: "fdbase.shell.rpc",
        version: 1,
        id: msg.id,
        ok: true,
        result: { mode: "light", tokens: { "--tone-accent": "#2563eb" } },
      });
    } else if (msg.method === "vfs_stream_upload") {
      const byteLen = msg.params?.data instanceof ArrayBuffer ? msg.params.data.byteLength : 0;
      const streamUrl = String(msg.params?.stream_url || "");
      uploadedTransfers.push({ url: streamUrl, size: byteLen, contentType: msg.params?.contentType });
      let resultPayload;
      if (streamUrl.includes("case-no-id")) {
        resultPayload = { ok: true, status: 200, size: byteLen, contentType: msg.params?.contentType, transport: "bridge", body: {} };
      } else if (streamUrl.includes("case-non-uuid")) {
        resultPayload = { ok: true, status: 200, file_id: "vfs-file-001", body: { file_id: "meetings/mtg-1/audio.wav" }, size: byteLen, contentType: msg.params?.contentType, transport: "bridge" };
      } else {
        resultPayload = { ok: true, status: 200, body: { file_id: "11111111-2222-3333-4444-555555555555" }, size: byteLen, contentType: msg.params?.contentType, transport: "bridge" };
      }
      hostPort.postMessage({
        channel: "fdbase.shell.rpc",
        version: 1,
        id: msg.id,
        ok: true,
        result: resultPayload,
      });
    } else if (msg.method === "vfs_stream_blob") {
      const buf = new Uint8Array([82, 73, 70, 70]).buffer;
      hostPort.postMessage({
        channel: "fdbase.shell.rpc",
        version: 1,
        id: msg.id,
        ok: true,
        result: {
          ok: true,
          status: 200,
          data: buf,
          contentType: "audio/wav",
        },
      });
    }
  };

  const sandbox = {
    window: null,
    navigator: { language: "en-US" },
    document: {
      documentElement: {
        dataset: {},
        style: { setProperty() {} },
        setAttribute() {},
      },
      createElement(tag) {
        return {
          tagName: tag.toUpperCase(),
          className: "",
          textContent: "",
          children: [],
          setAttribute() {},
          addEventListener() {},
          appendChild(child) {
            this.children.push(child);
            return child;
          },
        };
      },
      createTextNode(text) {
        return { nodeType: 3, textContent: text };
      },
    },
    Blob,
    URL: {
      createObjectURL: () => "blob:mock-audio-url",
      revokeObjectURL: () => {},
    },
    Uint8Array,
    ArrayBuffer,
    Promise,
    Error,
    setTimeout,
    clearTimeout,
    console,
  };

  sandbox.window = {
    location: { search: "", pathname: "/" },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      const arr = listeners.get(type) || [];
      listeners.set(type, arr.filter((f) => f !== fn));
    },
  };
  sandbox.self = sandbox.window;

  vm.createContext(sandbox);
  vm.runInContext(bridgeCode, sandbox);

  const Suite = sandbox.window.FDBaseSuite;
  assert.ok(Suite && typeof Suite.createClient === "function", "FDBaseSuite.createClient must exist");

  const client = Suite.createClient("workspace-meetings");
  assert.equal(client.isReady(), false, "isReady() must be false before rpc-init handshake completes");

  let earlyReadyCalls = 0;
  let lateReadyCalls = 0;
  const routeEvents = [];
  const localeEvents = [];

  const readyPromise = new Promise((resolve) => {
    client.onReady((ctx) => {
      earlyReadyCalls += 1;
      assert.equal(ctx.spaceSlug, "alpha");
      assert.equal(ctx.routeTargetId, "mtg-1");
      resolve(ctx);
    });
  });
  client.onRouteChange((ctx) => routeEvents.push({ ...ctx }));
  client.onLocaleChange((ctx) => localeEvents.push({ ...ctx }));

  // Dispatch fdbase:rpc-init with transferred MessagePort
  for (const fn of listeners.get("message") || []) {
    fn({
      data: { type: "fdbase:rpc-init", channel: "fdbase.shell.rpc", version: 1 },
      ports: [clientPort],
    });
  }

  await readyPromise;
  assert.equal(client.isReady(), true, "isReady() must latch true after get_context resolves");
  assert.equal(earlyReadyCalls, 1, "early onReady listener must fire once");

  // Late registration after contextReady must fire immediately (eliminates race condition)
  client.onReady((ctx) => {
    lateReadyCalls += 1;
    assert.equal(ctx.spaceSlug, "alpha");
    assert.equal(ctx.routeTargetId, "mtg-1");
  });
  assert.equal(lateReadyCalls, 1, "late onReady listener must fire immediately via contextReady latch");

  // Push route_state_changed from host
  hostPort.postMessage({
    channel: "fdbase.shell.rpc",
    version: 1,
    event: "route_state_changed",
    params: {
      space_slug: "beta",
      target_id: "mtg-99",
      sub_target: "capture",
      query: { tab: "sessions" },
    },
  });
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(routeEvents.length, 1, "onRouteChange must fire on route_state_changed");
  assert.equal(client.getContext().spaceSlug, "beta");
  assert.equal(client.getContext().routeTargetId, "mtg-99");
  assert.equal(client.getContext().routeSubTarget, "capture");

  // Push locale_state_changed from host
  hostPort.postMessage({
    channel: "fdbase.shell.rpc",
    version: 1,
    event: "locale_state_changed",
    params: { locale: "zh-CN" },
  });
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(localeEvents.length, 1, "onLocaleChange must fire on locale_state_changed");
  assert.equal(client.getContext().locale, "zh-CN");

  // Test presentError for Huma 422 validation error (in zh-CN)
  const humaErr = Object.assign(new Error("HTTP 422"), {
    status: 422,
    problem: {
      title: "Unprocessable Entity",
      status: 422,
      detail: "validation failed",
      errors: [
        { location: "body.title", message: "expected length >= 1" },
      ],
    },
  });
  const presented422 = client.presentError(humaErr);
  assert.ok(presented422.summary && !presented422.summary.includes("{") && !presented422.summary.includes("HTTP 422"),
    `presentError 422 summary must be human-readable: got ${presented422.summary}`);
  assert.ok(presented422.details.includes("body.title"), "presentError L2 details must retain field diagnostics");

  // Test presentError for RFC 9457 403
  const rfc403 = Object.assign(new Error("Forbidden"), {
    status: 403,
    problem: {
      title: "Forbidden",
      status: 403,
      detail: "missing scope meetings:write",
      code: "ERR_FORBIDDEN",
    },
  });
  const presented403 = client.presentError(rfc403);
  assert.ok(presented403.summary && !presented403.summary.includes("ERR_FORBIDDEN"),
    "presentError 403 L0 summary must not leak internal code");
  assert.ok(presented403.details.includes("403"), "presentError L2 details must retain HTTP status");

  // Guard self-check: HTML label >Seq No< must be caught by FORBIDDEN_L0_PATTERNS
  assert.ok(
    FORBIDDEN_L0_PATTERNS.some(({ re }) => re.test('<label class="tone-label" for="seg-seq">Seq No</label>')),
    "FORBIDDEN_L0_PATTERNS must catch HTML '>Seq No<' label"
  );

  // Test vfsStreamUpload (MessagePort bridge) across valid UUID, non-UUID, and missing file_id
  const validUUID = "11111111-2222-3333-4444-555555555555";
  const upResValid = await client.vfsStreamUpload(
    "/api/v1/vfs/upload/tkt-valid-uuid",
    new Uint8Array([1, 2, 3, 4, 5]),
    { contentType: "audio/wav", filename: "audio.wav" }
  );
  assert.equal(upResValid.file_id, validUUID, "bridge upload must promote valid UUID body.file_id to top-level file_id");
  assert.equal(upResValid.size, 5);

  const upResNonUUID = await client.vfsStreamUpload(
    "/api/v1/vfs/upload/tkt-case-non-uuid",
    new Uint8Array([1, 2, 3, 4, 5]),
    { contentType: "audio/wav", filename: "audio.wav" }
  );
  assert.equal(upResNonUUID.file_id, "", "bridge upload must strip non-UUID file_id to empty string");

  const upResNoID = await client.vfsStreamUpload(
    "/api/v1/vfs/upload/tkt-case-no-id",
    new Uint8Array([1, 2, 3, 4, 5]),
    { contentType: "audio/wav", filename: "audio.wav" }
  );
  assert.equal(upResNoID.file_id, "", "bridge upload with no file_id must return empty string");
  assert.equal(uploadedTransfers.length, 3);
  assert.equal(uploadedTransfers[0].size, 5);

  // Test vfsStreamUpload fetchFallback normalization across missing, non-UUID, and valid UUID responses
  const fetchResponses = [
    { label: "missing", body: {}, expected: "" },
    { label: "non-uuid", body: { file_id: "meetings/mtg-1/audio.wav" }, expected: "" },
    { label: "valid-uuid-file-id", body: { file_id: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" }, expected: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" },
    { label: "valid-uuid-id", body: { id: "bbbbbbbb-cccc-dddd-eeee-ffffffffffff" }, expected: "bbbbbbbb-cccc-dddd-eeee-ffffffffffff" },
  ];
  for (const tc of fetchResponses) {
    const fetchSandbox = {
      window: null,
      navigator: { language: "en-US" },
      document: sandbox.document,
      Blob,
      URL: sandbox.URL,
      Uint8Array,
      ArrayBuffer,
      Promise,
      Error,
      setTimeout,
      clearTimeout,
      console,
    };
    fetchSandbox.window = {
      location: { search: "", pathname: "/" },
      addEventListener() {},
      removeEventListener() {},
      fetch: async () => ({
        ok: true,
        status: 200,
        text: async () => JSON.stringify(tc.body),
      }),
    };
    fetchSandbox.self = fetchSandbox.window;
    vm.createContext(fetchSandbox);
    vm.runInContext(bridgeCode, fetchSandbox);
    const fallbackClient = fetchSandbox.window.FDBaseSuite.createClient("workspace-meetings");
    const res = await fallbackClient.vfsStreamUpload(
      "/api/v1/vfs/upload/fallback-" + tc.label,
      new Uint8Array([9, 8, 7]),
      { contentType: "audio/wav", filename: "audio.wav" }
    );
    assert.equal(res.transport, "fetch");
    assert.equal(res.file_id, tc.expected, `fetchFallback (${tc.label}) must normalize file_id`);
  }

  // Test workspace-meetings/ui/app.js audio upload -> /attachments binding never puts rel_path into file_id
  await runMeetingsAttachmentBindingTests();

  const dlRes = await client.vfsStreamBlob("/api/v1/vfs/download/tkt-456", "audio/wav");
  assert.equal(dlRes.objectUrl, "blob:mock-audio-url");
  assert.equal(dlRes.contentType, "audio/wav");
  assert.equal(dlRes.size, 4);
}

async function runMeetingsAttachmentBindingTests() {
  const appCode = fs.readFileSync(path.join(ROOT, "workspace-meetings/ui/app.js"), "utf8");
  const validUUID = "22222222-3333-4444-5555-666666666666";
  const cases = [
    {
      name: "no-file-id",
      uploadRes: { ok: true, status: 200, transport: "fetch", file_id: "", body: {} },
      expectFileId: undefined,
    },
    {
      name: "non-uuid-body-file-id",
      uploadRes: { ok: true, status: 200, transport: "fetch", file_id: "", body: { file_id: "meetings/mtg-1/demo.wav" } },
      expectFileId: undefined,
    },
    {
      name: "valid-uuid-body-file-id",
      uploadRes: { ok: true, status: 200, transport: "fetch", body: { file_id: validUUID } },
      expectFileId: validUUID,
    },
  ];

  for (const tc of cases) {
    const elements = new Map();
    const getEl = (id) => {
      if (!elements.has(id)) {
        const listeners = new Map();
        elements.set(id, {
          id,
          value: "",
          textContent: "",
          src: "",
          checked: false,
          placeholder: "",
          className: "",
          firstChild: null,
          classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
          setAttribute() {},
          getAttribute() { return ""; },
          appendChild() {},
          removeChild() {},
          focus() {},
          addEventListener(type, fn) {
            if (!listeners.has(type)) listeners.set(type, []);
            listeners.get(type).push(fn);
          },
          _emit(type, ev) {
            for (const fn of listeners.get(type) || []) fn(ev);
          },
        });
      }
      return elements.get(id);
    };

    const postedAttachments = [];
    let readyCb = null;
    const fakeClient = {
      getContext: () => ({ locale: "en", spaceSlug: "alpha", routeTargetId: "mtg-1", routeSubTarget: "" }),
      t: (en) => en,
      renderStatus() {},
      onLocaleChange() {},
      onRouteChange() {},
      onReady(fn) { readyCb = fn; },
      vfsStreamUpload: async () => tc.uploadRes,
      vfsStreamBlob: async () => ({ objectUrl: "blob:mock" }),
      api: async (method, subPath, opts) => {
        if (method === "GET" && subPath === "/meetings") {
          return { ok: true, status: 200, body: { meetings: [{ id: "mtg-1", title: "Demo" }] } };
        }
        if (method === "GET" && subPath === "/meetings/mtg-1") {
          return { ok: true, status: 200, body: { id: "mtg-1", title: "Demo" } };
        }
        if (method === "GET" && subPath === "/meetings/mtg-1/attachments") {
          return { ok: true, status: 200, body: { attachments: [] } };
        }
        if (method === "GET" && subPath === "/asr/status") {
          return { ok: true, status: 200, body: { configured: false } };
        }
        if (method === "GET" && subPath === "/voiceprints/policy") {
          return { ok: true, status: 200, body: { policy: "disabled" } };
        }
        if (method === "POST" && subPath === "/meetings/mtg-1/audio/ticket") {
          return {
            ok: true,
            status: 200,
            body: {
              operation: "audio_upload",
              mode: "write",
              rel_path: "meetings/mtg-1/demo.wav",
              stream_url: "/api/v1/ext/vfs-stream/tkt-1",
            },
          };
        }
        if (method === "POST" && subPath === "/meetings/mtg-1/attachments") {
          postedAttachments.push(opts.body);
          return { ok: true, status: 201, body: { id: "att-1", ...opts.body } };
        }
        return { ok: true, status: 200, body: {} };
      },
    };

    const appSandbox = {
      window: {
        FDBaseSuite: {
          createClient: () => fakeClient,
          el: (tag, attrs) => ({ tagName: tag, ...(attrs || {}) }),
          clearNode() {},
        },
      },
      document: {
        getElementById: getEl,
        querySelectorAll: () => [],
        addEventListener() {},
      },
      URL: { createObjectURL: () => "blob:local-audio", revokeObjectURL() {} },
      Promise,
      Error,
      Number,
      String,
      Boolean,
      Object,
      Array,
      JSON,
      encodeURIComponent,
      setTimeout,
      clearTimeout,
      console,
    };
    vm.createContext(appSandbox);
    vm.runInContext(appCode, appSandbox);
    assert.ok(typeof readyCb === "function", "app.js must register onReady");
    readyCb({ locale: "en", spaceSlug: "alpha", routeTargetId: "mtg-1" });
    await new Promise((r) => setTimeout(r, 20));

    const audioInput = getEl("audio-file");
    audioInput._emit("change", {
      target: {
        files: [{ name: "demo.wav", type: "audio/wav", size: 1234 }],
        value: "C:\\fakepath\\demo.wav",
      },
    });
    await new Promise((r) => setTimeout(r, 30));

    assert.equal(postedAttachments.length, 1, `case ${tc.name}: expected 1 POST /attachments`);
    const payload = postedAttachments[0];
    assert.equal(payload.filename, "demo.wav");
    assert.equal(payload.kind, "audio");
    assert.notEqual(payload.file_id, "meetings/mtg-1/demo.wav", `case ${tc.name}: must never put rel_path in file_id`);
    assert.equal(payload.file_id, tc.expectFileId, `case ${tc.name}: unexpected file_id in /attachments payload`);
  }
}

runBridgeTests()
  .then(() => {
    if (failures.length > 0) {
      console.error("HCI / UI guard FAILED:");
      for (const f of failures) console.error("  -", f);
      process.exit(1);
    }
    console.log("HCI / UI guard PASSED (syntax, L0 jargon, error translation, contextReady latch, route/locale sync, VFS binary stream).");
  })
  .catch((err) => {
    console.error("Bridge behavioral test FAILED:", err);
    process.exit(1);
  });
