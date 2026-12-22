"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const vm = require("node:vm");
const fs = require("node:fs");
const path = require("node:path");
const { createHash } = require("node:crypto");
const source = fs.readFileSync(path.join(__dirname, "../lib/configure-llm.cjs"), "utf8");

function run(doc, { fail = false, initial = {} } = {}) {
  const files = { "/home/claworc/.openclaw/openclaw.json": '{"initial":true}', ...initial };
  const calls = [];
  let out = "", err = "", exit;
  const fakeFs = {
    readFileSync(p) {
      if (p === 0) return typeof doc === "string" ? doc : JSON.stringify(doc);
      if (!(p in files)) throw Error("missing");
      return files[p];
    },
    writeFileSync(p, data) { files[p] = data; },
    renameSync(from, to) { files[to] = files[from]; delete files[from]; },
    mkdirSync() {}, chownSync() {},
  };
  const fakeProcess = {
    env: {}, pid: 123,
    stdout: { write(s) { out += s; } }, stderr: { write(s) { err += s; } },
    exit(code) { throw { exit: code }; },
  };
  try {
    vm.runInNewContext(source.replace("} catch {\n  /* no valid state cache", "} catch (e) {\n  if (e && typeof e.exit === \"number\") throw e;\n  /* no valid state cache"), {
      require(name) {
        if (name === "node:fs") return fakeFs;
        if (name === "node:child_process") return { execFileSync(bin, args) {
          calls.push({ bin, args });
          if (fail) throw Object.assign(new Error("invalid"), { stderr: Buffer.from("validation failed") });
          files["/home/claworc/.openclaw/openclaw.json"] = '{"applied":true}';
        } };
        return require(name);
      }, process: fakeProcess,
    });
  } catch (e) {
    if (typeof e.exit !== "number") throw e;
    exit = e.exit;
  }
  return { calls, files, out, err, exit };
}

const doc = {
  style: "openai", proxy_url: "http://proxy", default_model: "p/a",
  fallback_models: ["p/b"], providers: [{ key: "p", api_key: "key", api_type: "openai-codex-responses",
    models: [{ id: "p/a", context_window: 100, max_tokens: 10, extra: true }, { id: "b" }] }],
};

test("all routing changes are one replacement batch with translated values", () => {
  const r = run(doc);
  assert.equal(r.exit, 0);
  assert.equal(r.calls.length, 1);
  const { bin, args } = r.calls[0];
  assert.equal(bin, "/command/s6-setuidgid");
  assert.deepEqual(Array.from(args.slice(0, 5)), ["claworc", "/usr/bin/openclaw", "config", "set", "--batch-json"]);
  assert.equal(args[6], "--replace");
  assert.deepEqual(JSON.parse(args[5]), [
    { path: "models.providers", value: { p: { baseUrl: "http://proxy", api: "openai-responses", apiKey: "key", models: [
      { id: "a", name: "a", contextWindow: 100, maxTokens: 10 }, { id: "b", name: "b" },
    ], request: { allowPrivateNetwork: true } } } },
    { path: "agents.defaults.model", value: { primary: "p/a", fallbacks: ["p/b"] } },
    { path: "agents.defaults.models", value: { "p/a": {}, "p/b": {} } },
    { path: "agents.defaults.modelPolicy.allow", value: ["p/a", "p/b"] },
  ]);
});

test("upgrade reapplies unchanged routing despite an old cache and restrictive policy", () => {
  const config = JSON.stringify({ agents: { defaults: { modelPolicy: { allow: ["old/model"] } } } });
  const current = run(doc);
  const statePath = "/home/claworc/.claworc/shim/llm-state.json";
  const configPath = "/home/claworc/.openclaw/openclaw.json";
  const state = JSON.parse(current.files[statePath]);
  const oldDesired = JSON.parse(state.desired);
  delete oldDesired.policyAllow;
  state.desired = JSON.stringify(oldDesired);
  state.configHash = createHash("sha256").update(config).digest("hex");
  const upgraded = run(doc, { initial: { [configPath]: config, [statePath]: JSON.stringify(state) } });
  assert.equal(upgraded.exit, 0);
  assert.equal(upgraded.calls.length, 1);
  const ops = JSON.parse(upgraded.calls[0].args[5]);
  assert.deepEqual(ops.find(op => op.path === "agents.defaults.modelPolicy.allow"),
    { path: "agents.defaults.modelPolicy.allow", value: ["p/a", "p/b"] });
  assert.equal(run(doc, { initial: upgraded.files }).calls.length, 0);
});

test("batch failure does not cache success or make further writes", () => {
  const r = run(doc, { fail: true });
  assert.equal(r.exit, 1);
  assert.equal(r.calls.length, 1);
  assert.match(r.err, /validation failed/);
  assert.equal(r.files["/home/claworc/.openclaw/openclaw.json"], '{"initial":true}');
  assert.equal(r.files["/home/claworc/.claworc/shim/llm-state.json"], undefined);
});

test("unchanged state skips the CLI; drift re-applies", () => {
  const first = run(doc);
  assert.equal(run(doc, { initial: first.files }).calls.length, 0);
  assert.equal(run(doc, { initial: { ...first.files, "/home/claworc/.openclaw/openclaw.json": "drift" } }).calls.length, 1);
});

test("missing providers or default preserve their existing paths", () => {
  let r = run({ default_model: "p/a" });
  assert.deepEqual(JSON.parse(r.calls[0].args[5]).map(x => x.path), ["agents.defaults.model", "agents.defaults.models", "agents.defaults.modelPolicy.allow"]);
  r = run({ proxy_url: "http://proxy", providers: [{ key: "p" }] });
  assert.deepEqual(JSON.parse(r.calls[0].args[5]).map(x => x.path), ["models.providers"]);
  assert.equal(run({}).calls.length, 0);
});

test("invalid input never calls the CLI", () => {
  for (const input of ["bad JSON", [], { style: "anthropic" }, { providers: [{ key: "p" }] }, { audio_transcription: null }]) {
    const r = run(input);
    assert.equal(r.exit, 6);
    assert.equal(r.calls.length, 0);
  }
});

test("model metadata is translated and unknown fields are discarded", () => {
  const r = run({ proxy_url: "http://127.0.0.1:40001", providers: [{ key: "p", models: [{
    id: "p/a", name: "Named", api: "openai-codex-responses", reasoning: true,
    input: ["text", "image"], cost: { input: 1, output: 2, cacheRead: 3, cacheWrite: 4, extra: 5 }, extra: true,
  }] }] });
  const provider = JSON.parse(r.calls[0].args[5])[0].value.p;
  assert.deepEqual(provider.models, [{ id: "a", name: "Named", api: "openai-responses", reasoning: true,
    input: ["text", "image"], cost: { input: 1, output: 2, cacheRead: 3, cacheWrite: 4 } }]);
  assert.deepEqual(provider.request, { allowPrivateNetwork: true });
});

test("transcription policy is atomic, optional, and participates in the state cache", () => {
  const enabled = run({ ...doc, audio_transcription: true });
  assert.equal(enabled.calls.length, 1);
  const ops = JSON.parse(enabled.calls[0].args[5]);
  assert.deepEqual(ops.slice(-2), [
    { path: "tools.media.models", value: [{ type: "provider", provider: "openai", model: "gpt-4o-transcribe", capabilities: ["audio"] }] },
    { path: "tools.media.audio.enabled", value: true },
  ]);
  assert.equal(run({ ...doc, audio_transcription: true }, { initial: enabled.files }).calls.length, 0);
  const disabled = run({ ...doc, audio_transcription: false }, { initial: enabled.files });
  assert.deepEqual(JSON.parse(disabled.calls[0].args[5]).slice(-1), [{ path: "tools.media.audio.enabled", value: false }]);
  assert.equal(JSON.parse(disabled.calls[0].args[5]).some(op => op.path === "tools.media.models"), false);
  const unmanaged = run(doc, { initial: disabled.files });
  assert.equal(JSON.parse(unmanaged.calls[0].args[5]).some(op => op.path.startsWith("tools.media")), false);
});
