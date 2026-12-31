// Shared plumbing for the Node-vs-Go parity run: servers, raw HTTP, fixtures,
// masking and file-tree snapshots. All data is made up.
import http from "node:http";
import https from "node:https";
import net from "node:net";
import tls from "node:tls";
import fs from "node:fs";
import path from "node:path";
import os from "node:os";
import zlib from "node:zlib";
import crypto from "node:crypto";
import { spawn, execFileSync } from "node:child_process";

export const REPO = path.resolve(path.dirname(new URL(import.meta.url).pathname), "../..");
export const WORK = fs.mkdtempSync(path.join(os.tmpdir(), "pository-parity-"));
export const ADMIN = "parity-admin-key";

export const GO_BIN = path.join(WORK, "bin");

// PARITY_GOARCH=arm64 or arm tests a cross-compiled build under qemu-user.
const goarch = process.env.PARITY_GOARCH ?? "";
const emulator = { "": "", arm64: "qemu-aarch64-static", arm: "qemu-arm-static" }[goarch];

export function buildGo() {
  const env = goarch ? { ...process.env, CGO_ENABLED: "0", GOARCH: goarch, GOARM: "7" } : process.env;
  for (const cmd of ["pository", "pository-mcp", "pository-backfill"]) {
    execFileSync("go", ["build", "-o", path.join(GO_BIN, cmd), `./cmd/${cmd}`], { cwd: path.join(REPO, "go"), stdio: "inherit", env });
  }
}

/** Command and arguments that run one of the Go binaries. */
export function goCommand(name, args = []) {
  const bin = path.join(GO_BIN, name);
  return emulator ? [emulator, [bin, ...args]] : [bin, args];
}

// ---------------------------------------------------------------- fixtures

const debCache = new Map();

/** Build a .deb once; both implementations get the same bytes. */
export function deb({ name, version, arch = "amd64", z = "gzip", control, extra = "", description }) {
  const key = JSON.stringify([name, version, arch, z, control, extra, description]);
  if (debCache.has(key)) return debCache.get(key);
  const root = fs.mkdtempSync(path.join(WORK, "deb-"));
  const tree = path.join(root, "tree");
  fs.mkdirSync(path.join(tree, "DEBIAN"), { recursive: true });
  const text = control ?? `Package: ${name}\nVersion: ${version}\nArchitecture: ${arch}\nMaintainer: Test Person <test@example.com>\n${extra}Description: ${description ?? `test package ${name}`}\n`;
  fs.writeFileSync(path.join(tree, "DEBIAN", "control"), text);
  const payload = path.join(tree, "usr/share/pository-parity");
  fs.mkdirSync(payload, { recursive: true });
  fs.writeFileSync(path.join(payload, `${name}-${arch}`), `${name} ${version} ${arch}\n`);
  const out = path.join(root, "out.deb");
  execFileSync("dpkg-deb", [`-Z${z}`, "--root-owner-group", "--build", tree, out], {
    stdio: "pipe",
    env: { ...process.env, SOURCE_DATE_EPOCH: "1700000000" },
  });
  const buf = fs.readFileSync(out);
  // Upload under the conventional name: xz/zstd control files need it.
  buf.filename = `${name}_${version}_${arch}.deb`;
  debCache.set(key, buf);
  return buf;
}

export function multipart(fields, boundary = "PARITYBOUNDARY") {
  const chunks = [];
  for (const f of fields) {
    const [name, value, opts = {}] = f;
    let head = `--${boundary}\r\nContent-Disposition: form-data; name="${name}"`;
    if (opts.filename !== undefined) head += `; filename="${opts.filename}"`;
    if (opts.type) head += `\r\nContent-Type: ${opts.type}`;
    chunks.push(Buffer.from(head + "\r\n\r\n"), Buffer.from(value), Buffer.from("\r\n"));
  }
  chunks.push(Buffer.from(`--${boundary}--\r\n`));
  return { type: `multipart/form-data; boundary=${boundary}`, body: Buffer.concat(chunks) };
}

export function uploadForm(file, { repo = "default", distribution = "stable", component = "main", filename = file.filename ?? "pkg.deb", more = [] } = {}) {
  return multipart([
    ["repo", repo],
    ["distribution", distribution],
    ["component", component],
    ...more,
    ["file", file, { filename, type: "application/octet-stream" }],
  ]);
}

// ---------------------------------------------------------------- servers

export function writeConfig(dir, port, extra = "") {
  fs.mkdirSync(path.join(dir, "etc"), { recursive: true });
  const cfg = path.join(dir, "etc", "config.yaml");
  const base = {
    dataRoot: path.join(dir, "data"),
    logPath: path.join(dir, "logs"),
    port,
    bindAddress: "127.0.0.1",
    apiKeysPath: path.join(dir, "etc", "api-keys.json"),
    adminKey: ADMIN,
  };
  let text = "";
  for (const [k, v] of Object.entries(base)) if (!new RegExp(`^${k}:`, "m").test(extra)) text += `${k}: ${v}\n`;
  if (!/^allowedRepos:/m.test(extra)) text += "allowedRepos: [default, other, '2024']\n";
  if (!/^maxUploadSize:/m.test(extra)) text += "maxUploadSize: 2097152\n";
  fs.writeFileSync(cfg, text + extra);
  return cfg;
}

// Never leave a server behind, however the run ends.
const running = new Set();
process.on("exit", () => {
  for (const p of running) p.kill("SIGKILL");
});

export async function start(impl, cfg, env = {}) {
  const [cmd, args] = impl === "node" ? ["node", ["--import=tsx", "src/index.ts", cfg]] : goCommand("pository", [cfg]);
  const proc = spawn(cmd, args, { cwd: REPO, env: { ...cleanEnv(), ...env }, stdio: "pipe" });
  running.add(proc);
  proc.on("exit", () => running.delete(proc));
  let out = "";
  const exit = new Promise((r) => proc.on("exit", (code) => r(code)));
  proc.on("exit", (code, signal) => {
    if (code !== 0 && signal !== "SIGTERM") console.log(`  ! ${impl} exited with ${code} ${signal}:`, out.slice(-3000).replace(/^\{"timestamp".*$/gm, "").trim().slice(0, 1500));
  });
  const ready = new Promise((resolve) => {
    proc.stdout.on("data", (d) => {
      out += d;
      if (out.includes("Server listening")) resolve(true);
    });
    proc.stderr.on("data", (d) => (out += d));
    exit.then(() => resolve(false));
  });
  let timer;
  const ok = await Promise.race([ready, new Promise((r) => (timer = setTimeout(() => r(false), 20000)))]);
  clearTimeout(timer);
  if (!ok) proc.kill("SIGKILL");
  return {
    ok,
    output: () => out,
    exit,
    async stop() {
      proc.kill("SIGTERM");
      return exit;
    },
  };
}

export function cleanEnv() {
  const env = { ...process.env };
  for (const k of Object.keys(env)) if (/^(POSITORY_|https?_proxy$|no_proxy$)/i.test(k)) delete env[k];
  delete env.NODE_USE_ENV_PROXY;
  return env;
}

export async function freePort() {
  return new Promise((resolve) => {
    const s = net.createServer().listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => resolve(port));
    });
  });
}

// ---------------------------------------------------------------- HTTP

const HEADERS = [
  "content-type", "content-length", "content-disposition", "x-checksum-sha256", "x-pository-unchanged",
  "vary", "access-control-allow-origin", "access-control-allow-methods", "access-control-allow-headers",
  "x-ratelimit-limit", "x-ratelimit-remaining", "x-ratelimit-reset", "retry-after",
];

/** One request with the path sent exactly as written. */
export function request(port, { method = "GET", path: p = "/", headers = {}, body, host = "127.0.0.1", secure = false }) {
  return new Promise((resolve, reject) => {
    const lib = secure ? https : http;
    const h = { ...headers };
    if (body !== undefined && h["content-length"] === undefined && h["transfer-encoding"] === undefined) {
      h["content-length"] = Buffer.byteLength(body);
    }
    const req = lib.request({ host, port, method, path: p, headers: h, agent: false, rejectUnauthorized: false }, (res) => {
      const chunks = [];
      res.on("data", (c) => chunks.push(c));
      res.on("end", () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks) }));
      res.on("error", (e) => resolve({ status: "ERR " + e.code, headers: {}, body: Buffer.alloc(0) }));
    });
    req.setTimeout(20000, () => req.destroy(new Error("timeout " + method + " " + p)));
    req.on("error", (e) => (e.code === "ECONNRESET" && process.env.PARITY_TRACE && console.log("  reset:", method, p), resolve({ status: "ERR " + e.code, headers: {}, body: Buffer.alloc(0) })));
    req.end(body);
  });
}

// ---------------------------------------------------------------- masking

export function makeMasker(dir, secrets) {
  return (s) => {
    s = s.split(dir).join("<DIR>");
    for (const [value, label] of secrets) s = s.split(value).join(label);
    return s
      .replace(/\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z/g, (m) => (m.startsWith("1970-") ? m : "<TS>"))
      .replace(/(Mon|Tue|Wed|Thu|Fri|Sat|Sun), \d{2} \w{3} \d{4} \d{2}:\d{2}:\d{2} GMT/g, "<DATE>")
      .replace(/\$argon2id\$v=19\$m=65536,t=3,p=4\$[A-Za-z0-9+/]{22}\$[A-Za-z0-9+/]{43}/g, "<ARGON2ID>")
      .replace(/"latency":(\d+|null)/g, '"latency":"<MS>"')
      .replace(/^pository_request_latency_ms_avg \d+\.\d\d$/gm, "pository_request_latency_ms_avg <MS>")
      .replace(/retry in [0-9]+ (seconds?|minutes?)/g, "retry in <T>");
  };
}

export function renderResponse(res, req) {
  const lines = [`${res.status}`];
  for (const h of HEADERS) {
    let v = res.headers[h];
    if (v === undefined) continue;
    if ((h === "x-ratelimit-reset" || h === "retry-after") && /^\d+$/.test(v)) v = "<S>";
    // Go never sends Content-Length on a 204.
    if (h === "content-length" && res.status === 204) continue;
    // Retry messages, gzip streams and the latency figure may differ in length.
    if (h === "content-length" && (res.status === 429 || req.path?.endsWith(".gz") || req.path === "/metrics")) continue;
    lines.push(`${h}: ${v}`);
  }
  let body = res.body;
  if (res.headers["content-type"] === "application/gzip" && body.length) body = zlib.gunzipSync(body);
  const text = body.toString("utf8");
  if (body.length && Buffer.from(text, "utf8").equals(body)) lines.push("", text);
  else if (body.length) lines.push("", `<${body.length} bytes sha256=${sha(body)}>`);
  return lines.join("\n");
}

export const sha = (b) => crypto.createHash("sha256").update(b).digest("hex");

/** Every file and directory under dir with its mode and (masked) content. */
export function snapshot(dir, mask) {
  const out = [];
  const walk = (d) => {
    for (const name of fs.readdirSync(d).sort()) {
      const full = path.join(d, name);
      const rel = path.relative(dir, full);
      const st = fs.statSync(full);
      const mode = (st.mode & 0o777).toString(8);
      if (st.isDirectory()) {
        out.push(`dir  ${mode} ${rel}`);
        walk(full);
        continue;
      }
      const buf = fs.readFileSync(full);
      const text = buf.toString("utf8");
      if (Buffer.from(text).equals(buf) && !name.endsWith(".deb")) {
        out.push(`file ${mode} ${rel}\n${mask(text)}`);
      } else {
        out.push(`file ${mode} ${rel} sha256=${sha(buf)}`);
      }
    }
  };
  walk(dir);
  return out;
}

export function copyTree(from, to) {
  fs.rmSync(to, { recursive: true, force: true });
  fs.cpSync(from, to, { recursive: true });
}

// ---------------------------------------------------------------- fake GitHub

/**
 * A stand-in for token.actions.githubusercontent.com: a CONNECT proxy that
 * terminates TLS with a throwaway CA and serves a JWKS. Both servers reach it
 * through HTTPS_PROXY, so neither needs a test hook.
 */
export async function fakeGitHub() {
  const dir = fs.mkdtempSync(path.join(WORK, "ca-"));
  const run = (args) => execFileSync("openssl", args, { cwd: dir, stdio: "pipe" });
  run(["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", "ca.key", "-out", "ca.pem", "-days", "2", "-subj", "/CN=parity test CA",
    "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign"]);
  run(["req", "-newkey", "rsa:2048", "-nodes", "-keyout", "leaf.key", "-out", "leaf.csr", "-subj", "/CN=token.actions.githubusercontent.com"]);
  fs.writeFileSync(path.join(dir, "ext"), "subjectAltName=DNS:token.actions.githubusercontent.com\nextendedKeyUsage=serverAuth\n");
  run(["x509", "-req", "-in", "leaf.csr", "-CA", "ca.pem", "-CAkey", "ca.key", "-CAcreateserial", "-out", "leaf.pem", "-days", "2", "-extfile", "ext"]);

  const signer = crypto.generateKeyPairSync("rsa", { modulusLength: 2048 });
  const jwk = { ...signer.publicKey.export({ format: "jwk" }), kid: "parity-key", use: "sig", alg: "RS256" };
  const state = { keys: [jwk], status: 200 };

  const web = http.createServer((req, res) => {
    if (req.url !== "/.well-known/jwks" || state.status !== 200) {
      res.writeHead(state.status === 200 ? 404 : state.status);
      return res.end();
    }
    res.setHeader("Content-Type", "application/json");
    res.end(JSON.stringify({ keys: state.keys }));
  });
  const context = tls.createSecureContext({ key: fs.readFileSync(path.join(dir, "leaf.key")), cert: fs.readFileSync(path.join(dir, "leaf.pem")) });
  const sockets = new Set();
  const proxy = http.createServer((req, res) => {
    res.writeHead(502);
    res.end();
  });
  proxy.on("connect", (req, socket) => {
    sockets.add(socket);
    if (req.url !== "token.actions.githubusercontent.com:443") return socket.end("HTTP/1.1 403 Forbidden\r\n\r\n");
    socket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
    const secure = new tls.TLSSocket(socket, { isServer: true, secureContext: context });
    secure.on("error", () => {});
    web.emit("connection", secure);
  });
  await new Promise((r) => proxy.listen(0, "127.0.0.1", r));

  const b64 = (o) => Buffer.from(typeof o === "string" ? o : JSON.stringify(o)).toString("base64url");
  return {
    env: {
      HTTPS_PROXY: `http://127.0.0.1:${proxy.address().port}`,
      NODE_USE_ENV_PROXY: "1",
      NODE_EXTRA_CA_CERTS: path.join(dir, "ca.pem"),
      SSL_CERT_FILE: path.join(dir, "ca.pem"),
    },
    token(claims = {}, { header = {}, key = signer.privateKey, signature } = {}) {
      const now = Math.floor(Date.now() / 1000);
      const h = { typ: "JWT", alg: "RS256", kid: "parity-key", ...header };
      const c = {
        iss: "https://token.actions.githubusercontent.com", aud: "pository", exp: now + 3600, nbf: now - 60,
        repository: "rsxdalv/oidc-app", repository_visibility: "private", ref: "refs/heads/main", event_name: "push",
        ...claims,
      };
      const input = `${b64(h)}.${b64(c)}`;
      const sig = signature ?? crypto.sign("RSA-SHA256", Buffer.from(input), key).toString("base64url");
      return `${input}.${sig}`;
    },
    close() {
      for (const s of sockets) s.destroy();
      proxy.close();
    },
  };
}
