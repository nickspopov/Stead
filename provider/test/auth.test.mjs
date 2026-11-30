import test from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, rm, stat, chmod, readFile, symlink, writeFile, open } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { watch } from "node:fs";
import { withAuthFile, oauthKey } from "../auth.mjs";
const codexKey = (path, oauth, signal) => oauthKey(path, "codex", oauth, signal);
import { login } from "../login.mjs";
const credential = (overrides = {}) => ({ type: "oauth", access: "FAKE_ACCESS", refresh: "FAKE_REFRESH", accountId: "fake-account", expires: Date.now() + 3_600_000, ...overrides });
async function fixture(t) {
  const dir = await mkdtemp(join(tmpdir(), "stead-auth-"));
  await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  return join(dir, "auth.json");
}
test("explicit fake login persists only to protected file and no credential is printed", async (t) => {
  const path = await fixture(t); const output = [];
  await login(path, { async login(interaction) {
    assert.equal(await interaction.prompt({ type: "select", options: [{ id: "device_code" }] }), "device_code");
    interaction.notify({ type: "device_code", verificationUri: "https://auth.openai.com/codex/device", userCode: "123" });
    return credential();
  } }, { notify: (text) => output.push(text) });
  assert.equal((await stat(path)).mode & 0o777, 0o600);
  assert.equal((await stat(path + ".lock")).mode & 0o777, 0o600);
  assert.ok(!output.join().includes("FAKE_ACCESS"));
  let refresh = 0;
  assert.equal(await codexKey(path, { async toAuth(c) { return { apiKey: c.access }; }, async refresh() { refresh++; } }), "FAKE_ACCESS");
  assert.equal(refresh, 0);
});
test("refresh is atomic; failure and cancellation preserve previous credential and unlock", async (t) => {
  const path = await fixture(t); const expired = credential({ expires: 0 });
  await withAuthFile(path, async (_, save) => save(expired));
  const original = await readFile(path, "utf8");
  await assert.rejects(codexKey(path, { async refresh() { throw new Error("SECRET"); } }), { code: "auth_refresh" });
  assert.equal(await readFile(path, "utf8"), original);
  const controller = new AbortController();
  const refreshing = codexKey(path, { async refresh(_c, signal) {
    controller.abort(); signal.throwIfAborted();
  } }, controller.signal);
  await assert.rejects(refreshing, { code: "auth_cancelled" });
  const fresh = credential({ access: "ROTATED" });
  assert.equal(await codexKey(path, { async refresh() { return fresh; }, async toAuth(c) { return { apiKey: c.access }; } }), "ROTATED");
  assert.deepEqual(JSON.parse(await readFile(path, "utf8")).codex, fresh);
});
test("insecure files, symlinks and missing explicit config are rejected", async (t) => {
  const path = await fixture(t);
  await withAuthFile(path, async (_, save) => save(credential()));
  await chmod(path, 0o644);
  await assert.rejects(withAuthFile(path, async () => {}), { code: "auth_storage" });
  await chmod(path, 0o600);
  const linked = path + "-link"; await symlink(path, linked);
  await assert.rejects(withAuthFile(linked, async () => {}), { code: "auth_storage" });
});
test("concurrent auth waits, bounded timeout is distinct, cancellation never mutates storage", async (t) => {
  const path = await fixture(t); let release; let entered;
  await withAuthFile(path, async (_, save) => save(credential()));
  const original = await readFile(path, "utf8");
  const ready = new Promise((r) => { entered = r; });
  const hold = withAuthFile(path, async () => { entered(); await new Promise((r) => { release = r; }); });
  await ready;
  await assert.rejects(withAuthFile(path, async () => {}, { lockTimeoutMs: 30 }), { code: "auth_lock_busy" });
  const controller = new AbortController();
  const waiting = withAuthFile(path, async (_, save) => save(credential({ access: "BAD" })), { signal: controller.signal });
  controller.abort();
  await assert.rejects(waiting, { code: "auth_cancelled" });
  assert.equal(await readFile(path, "utf8"), original);
  const next = withAuthFile(path, async (current) => current.access);
  release(); await hold;
  assert.equal(await next, "FAKE_ACCESS");
  assert.equal(await readFile(path, "utf8"), original);
});
test("parallel fresh codexKey calls share protected credentials", async (t) => {
  const path = await fixture(t);
  await withAuthFile(path, async (_, save) => save(credential()));
  const oauth = { async toAuth(c) { return { apiKey: c.access }; }, async refresh() { assert.fail("fresh credential refreshed"); } };
  assert.deepEqual(await Promise.all(Array.from({ length: 4 }, () => codexKey(path, oauth))), Array(4).fill("FAKE_ACCESS"));
});
test("helper startup failure is not misreported as private storage or contention", async (t) => {
  const path = await fixture(t);
  const previous = process.env.STEAD_AUTH_LOCK_PYTHON;
  process.env.STEAD_AUTH_LOCK_PYTHON = "/nonexistent/stead-python";
  try { await assert.rejects(withAuthFile(path, async () => {}), { code: "auth_lock" }); }
  finally {
    if (previous === undefined) delete process.env.STEAD_AUTH_LOCK_PYTHON;
    else process.env.STEAD_AUTH_LOCK_PYTHON = previous;
  }
  await withAuthFile(path, async (_, save) => save(credential()));
});
test("SIGKILL of lock owner releases advisory lock automatically", async (t) => {
  const path = await fixture(t);
  const moduleURL = new URL("../auth.mjs", import.meta.url).href;
  const source = `import {withAuthFile} from ${JSON.stringify(moduleURL)}; await withAuthFile(process.argv[1],async()=>{process.stdout.write("ready\\n");await new Promise(()=>{});});`;
  const child = spawn(process.execPath, ["--input-type=module", "-e", source, path], { stdio: ["ignore", "pipe", "pipe"] });
  t.after(() => child.kill("SIGKILL"));
  await once(child.stdout, "data");
  child.kill("SIGKILL"); await once(child, "exit");
  await withAuthFile(path, async (_, save) => save(credential()));
});

test("explicit login failure or cancellation leaves no credential and releases lock", async (t) => {
  const path = await fixture(t);
  const controller = new AbortController();
  await assert.rejects(login(path, { async login(interaction) {
    controller.abort(); interaction.signal.throwIfAborted();
  } }, { notify: () => {}, signal: controller.signal }));
  await assert.rejects(readFile(path), { code: "ENOENT" });
  await login(path, { async login() { return credential(); } }, { notify: () => {} });
  assert.equal(JSON.parse(await readFile(path, "utf8")).codex.access, "FAKE_ACCESS");
});
test("explicit login refuses unexpected interaction and verification URL", async (t) => {
  const path = await fixture(t);
  for (const run of [
    async (interaction) => interaction.prompt({ type: "secret", message: "unexpected" }),
    async (interaction) => interaction.notify({ type: "device_code", verificationUri: "https://attacker.invalid/login", userCode: "test" }),
  ]) {
    await assert.rejects(login(path, { login: run }, { notify: () => {} }), { code: "login_failed" });
    await assert.rejects(readFile(path), { code: "ENOENT" });
  }
  await assert.rejects(login(undefined, { login: async () => credential() }), { code: "invalid_config" });
});

test("separate Node readers serialize one expired refresh and reuse the rotated token", async (t) => {
  const path = await fixture(t);
  await withAuthFile(path, async (_, save) => save(credential({ expires: 0 })));
  const moduleURL = new URL("../auth.mjs", import.meta.url).href;
  const source = `import {oauthKey} from ${JSON.stringify(moduleURL)};
    import {appendFile} from "node:fs/promises";
    process.stdout.write("started\\n");
    const key = await oauthKey(process.argv[1], "codex", {
      async refresh(c) {
        await appendFile(process.argv[1]+".refreshes", "refresh\\n");
        process.stdout.write("refreshing\\n");
        await new Promise(r=>process.stdin.once("data",r));
        return {...c,access:"ROTATED",expires:Date.now()+3600000};
      }, async toAuth(c) { return {apiKey:c.access}; }
    });
    process.stdout.write(key+"\\n"); process.stdin.destroy();`;
  const launch = (python) => {
    const child = spawn(process.execPath, ["--input-type=module", "-e", source, path], {
      stdio: ["pipe", "pipe", "pipe"], env: { PATH: process.env.PATH, ...(python ? { STEAD_AUTH_LOCK_PYTHON: python } : {}) },
    });
    t.after(() => child.kill("SIGKILL"));
    let output = "", stderr = "";
    const listeners = [];
    child.stdout.on("data", (chunk) => { output += chunk; for (const listener of listeners) listener(); });
    child.stderr.on("data", (chunk) => { stderr += chunk; });
    return { child, done: once(child, "close"), output: () => output, stderr: () => stderr,
      until: (text) => new Promise((resolve, reject) => { const check = () => { if (output.includes(text)) resolve(); }; listeners.push(check); child.once("close", () => { if (!output.includes(text)) reject(new Error(stderr || "child exited early")); }); check(); }) };
  };
  const wrapper = path + ".python";
  const marker = path + ".contended";
  await writeFile(wrapper, "#!/usr/bin/env python3\nimport fcntl,os,sys\ntry: fcntl.flock(3, fcntl.LOCK_EX|fcntl.LOCK_NB)\nexcept BlockingIOError:\n with open(" + JSON.stringify(marker) + ", 'w') as f: f.write('busy')\nelse: sys.exit(3)\nos.execv(sys.executable,[sys.executable]+sys.argv[1:])\n", { mode: 0o700 });
  const watcher = watch(join(path, ".."));
  const contended = new Promise((resolve) => watcher.on("change", (_event, name) => { if (name === "auth.json.contended") resolve(); }));
  const first = launch(); await first.until("refreshing");
  const second = launch(wrapper); await second.until("started");
  try {
    await Promise.race([contended, second.done.then(() => { throw new Error(second.stderr() || "waiter exited before contention"); })]);
    assert.equal(second.child.exitCode, null);
    assert.equal(second.output().includes("ROTATED"), false);
  } finally { watcher.close(); first.child.stdin.end("continue"); }
  const [[a], [b]] = await Promise.all([first.done, second.done]);
  assert.equal(a, 0, first.stderr()); assert.equal(b, 0, second.stderr());
  assert.match(first.output(), /ROTATED/); assert.match(second.output(), /ROTATED/);
  assert.equal(await readFile(path + ".refreshes", "utf8"), "refresh\n");
  assert.equal(JSON.parse(await readFile(path, "utf8")).codex.access, "ROTATED");
});

test("cancelling an active lock waiter reaps its helper and leaves credentials untouched", async (t) => {
  const path = await fixture(t);
  await withAuthFile(path, async (_, save) => save(credential()));
  const original = await readFile(path, "utf8");
  let entered, release;
  const ready = new Promise((resolve) => { entered = resolve; });
  const hold = withAuthFile(path, async () => { entered(); await new Promise((resolve) => { release = resolve; }); });
  await ready;
  const wrapper = path + ".python";
  const marker = path + ".pid";
  await writeFile(wrapper, "#!/usr/bin/env python3\nimport os,sys\nwith open(" + JSON.stringify(marker) + ", 'w') as f: f.write(str(os.getpid()))\nos.execv(sys.executable,[sys.executable]+sys.argv[1:])\n", { mode: 0o700 });
  const watcher = watch(join(path, ".."));
  const started = new Promise((resolve) => watcher.on("change", (_event, name) => { if (name === "auth.json.pid") resolve(); }));
  const previous = process.env.STEAD_AUTH_LOCK_PYTHON;
  process.env.STEAD_AUTH_LOCK_PYTHON = wrapper;
  const controller = new AbortController();
  let waiting;
  try {
    waiting = codexKey(path, { async toAuth() { assert.fail("cancelled waiter read credentials"); } }, controller.signal);
    await started;
    const pid = Number(await readFile(marker, "utf8"));
    controller.abort();
    await assert.rejects(waiting, { code: "auth_cancelled" });
    assert.throws(() => process.kill(pid, 0), { code: "ESRCH" });
    assert.equal(await readFile(path, "utf8"), original);
  } finally {
    watcher.close();
    if (previous === undefined) delete process.env.STEAD_AUTH_LOCK_PYTHON;
    else process.env.STEAD_AUTH_LOCK_PYTHON = previous;
    controller.abort();
    await waiting?.catch(() => {});
    release(); await hold;
  }
  await withAuthFile(path, async () => {});
});

test("lock helper exits on owner EOF even while another process holds the lock", async (t) => {
  const path = await fixture(t);
  let entered, release;
  const ready = new Promise((resolve) => { entered = resolve; });
  const hold = withAuthFile(path, async () => { entered(); await new Promise((resolve) => { release = resolve; }); });
  await ready;
  const file = await open(path + ".lock", "r+");
  const helper = spawn(process.env.STEAD_AUTH_LOCK_PYTHON || "python3",
    ["-I", new URL("../auth-lock.py", import.meta.url).pathname, "30000"],
    { stdio: ["pipe", "pipe", "pipe", file.fd], env: { PATH: process.env.PATH } });
  const exited = once(helper, "close");
  let stdout = "";
  helper.stdout.on("data", (chunk) => { stdout += chunk; });
  await file.close();
  try {
    helper.stdin.end();
    const [code] = await exited;
    assert.equal(code, 0);
    assert.equal(stdout, "");
  } finally { helper.kill("SIGKILL"); release(); await hold; }
});

test("unexpected helper protocol is a reaped auth_lock error, not storage or contention", async (t) => {
  const path = await fixture(t);
  const wrapper = path + ".python";
  await writeFile(wrapper, "#!/usr/bin/env python3\nimport sys\nsys.stdout.write('unexpected\\n');sys.stdout.flush()\nsys.stdin.buffer.read()\n", { mode: 0o700 });
  const previous = process.env.STEAD_AUTH_LOCK_PYTHON;
  process.env.STEAD_AUTH_LOCK_PYTHON = wrapper;
  try { await assert.rejects(withAuthFile(path, async () => {}), { code: "auth_lock" }); }
  finally {
    if (previous === undefined) delete process.env.STEAD_AUTH_LOCK_PYTHON;
    else process.env.STEAD_AUTH_LOCK_PYTHON = previous;
  }
  await withAuthFile(path, async () => {});
});
