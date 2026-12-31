// Checks that need more than one request sequence: existing data, rollback,
// the backfill script, the MCP tool, startup failures, TLS and the known
// differences.
import fs from "node:fs";
import path from "node:path";
import { spawn, execFileSync, spawnSync } from "node:child_process";
import * as lib from "./lib.mjs";
import { client } from "./scenarios.mjs";

const A = { "x-api-key": lib.ADMIN };

/** Start one implementation on an existing world and record a sequence. */
async function record(impl, dir, port, steps, secrets = new Map(), env = {}) {
  const cfg = lib.writeConfig(dir, port);
  const server = await lib.start(impl, cfg, env);
  if (!server.ok) throw new Error(`${impl} did not start:\n${server.output()}`);
  const transcript = [];
  const ctx = {
    dir,
    secret: (v, l) => secrets.set(v, l),
    async req(options) {
      const res = await lib.request(port, options);
      transcript.push({ options, res });
      return res;
    },
  };
  await steps(ctx);
  // Give the startup md5 backfill time to finish writing.
  await new Promise((r) => setTimeout(r, 300));
  await server.stop();
  const mask = lib.makeMasker(dir, secrets);
  return {
    responses: transcript.map(({ options, res }) => `${options.method ?? "GET"} ${options.path}\n${mask(lib.renderResponse(res, options))}`),
    files: lib.snapshot(dir, mask),
  };
}

/** Data as a running Node installation leaves it, plus entries from old releases. */
async function seed(impl, dir, port) {
  fs.rmSync(dir, { recursive: true, force: true });
  fs.mkdirSync(path.join(dir, "etc"), { recursive: true });
  const keys = {};
  await record(impl, dir, port, async (ctx) => {
    const { upload, createKey, json } = client(ctx);
    for (const [name, body] of [
      ["read", { role: "read", description: "existing read key" }],
      ["write", { role: "write" }],
      ["scoped", { role: "write", scope: { repos: ["other"], distributions: ["stable"] } }],
    ]) keys[name] = await createKey(name, body);
    await ctx.req({ path: "/api/v1/info", headers: keys.read.h }); // sets lastUsed
    await upload(lib.deb({ name: "old", version: "1.0", z: "xz", extra: "Depends: libc6\nSection: utils\n", description: "from long ago\n more" }));
    await upload(lib.deb({ name: "old", version: "1.1", arch: "all" }));
    await upload(lib.deb({ name: "old", version: "1.2" }), { repo: "other" });
    await json("PUT", "/api/v1/oidc-overrides/rsxdalv/legacy", { packages: ["old"] });
  });

  // Strip fields the way releases before md5 and control extraction stored them.
  const data = path.join(dir, "data");
  const strip = (m) => {
    for (const k of ["md5", "description", "maintainer", "depends", "section", "priority", "installedSize"]) delete m[k];
    return m;
  };
  const index = JSON.parse(fs.readFileSync(path.join(data, "default", "index.json")));
  index.packages = index.packages.map((p) => (p.version === "1.0" ? strip(p) : p));
  index.schema = "kept-as-is";
  fs.writeFileSync(path.join(data, "default", "index.json"), JSON.stringify(index, null, 2));
  const meta = path.join(data, "default/stable/main/amd64/old/1.0/metadata.json");
  fs.writeFileSync(meta, JSON.stringify(strip(JSON.parse(fs.readFileSync(meta))), null, 2));
  // One with a description but no md5, and unknown fields that must survive.
  const other = JSON.parse(fs.readFileSync(path.join(data, "other", "index.json")));
  delete other.packages[0].md5;
  other.packages[0].custom = { nested: [1, "two"] };
  fs.writeFileSync(path.join(data, "other", "index.json"), JSON.stringify(other)); // compact on purpose
  fs.mkdirSync(path.join(data, "lost+found"));
  return keys;
}

function use(keys) {
  return async (ctx) => {
    const { upload, json } = client(ctx);
    const get = (p, headers = A) => ctx.req({ path: p, headers });
    for (const k of Object.values(keys)) {
      await get("/api/v1/whoami", k.h);
      await get("/api/v1/packages", k.h);
    }
    await get("/api/v1/keys");
    await get("/api/v1/oidc-overrides");
    for (const repo of ["default", "other"]) {
      await get(`/apt/${repo}/dists/stable/Release`, {});
      await get(`/apt/${repo}/dists/stable/main/binary-amd64/Packages`, {});
      await get(`/apt/${repo}/dists/stable/main/binary-amd64/Packages.gz`, {});
    }
    await get("/apt/default/pool/stable/main/amd64/old_1.0_amd64.deb", {});
    await get("/api/v1/packages/default/stable/main/amd64/old/1.0");
    await get("/api/v1/stats");
    await upload(lib.deb({ name: "old", version: "1.0", z: "xz", extra: "Depends: libc6\nSection: utils\n", description: "from long ago\n more" }));
    await upload(lib.deb({ name: "new", version: "1.0" }), {}, keys.write.h);
    await upload(lib.deb({ name: "new", version: "1.0" }), {}, keys.scoped.h);
    await upload(lib.deb({ name: "new", version: "1.0" }), { repo: "other" }, keys.scoped.h);
    await json("PUT", "/api/v1/oidc-overrides/rsxdalv/next", { packages: ["new"] });
    await ctx.req({ method: "DELETE", path: `/api/v1/keys/${keys.write.id}`, headers: A });
    await get("/api/v1/keys");
    await get("/apt/default/dists/stable/main/binary-amd64/Packages", {});
    await get("/metrics", {});
  };
}

async function sameOnData(compare, port, writer, label) {
  const seeded = path.join(lib.WORK, "seed");
  const world = path.join(lib.WORK, "world");
  // Seed in the path the worlds use so stored paths agree.
  const keys = await seed(writer, world, port);
  lib.copyTree(world, seeded);
  const secrets = () => new Map(Object.entries(keys).flatMap(([n, k]) => [[k.id, `<ID:${n}>`], [k.h["x-api-key"], `<KEY:${n}>`]]));
  const out = {};
  for (const impl of ["node", "go"]) {
    lib.copyTree(seeded, world);
    fs.rmSync(path.join(world, "logs"), { recursive: true, force: true });
    out[impl] = await record(impl, world, port, use(keys), secrets());
  }
  compare(`${label}: responses`, out.node.responses.join("\n\n"), out.go.responses.join("\n\n"));
  const noLogs = (f) => f.filter((x) => !x.startsWith("file 640 logs/")).join("\n");
  compare(`${label}: files`, noLogs(out.node.files), noLogs(out.go.files));
  // The scenario is only meaningful if the old keys really authenticate.
  compare(`${label}: keys accepted`, "0", String(out.go.responses.filter((r) => r.includes("Invalid API key")).length));
}

export const extraChecks = [
  {
    name: "existing Node-written data, used in place",
    run: ({ compare, port }) => sameOnData(compare, port, "node", "node data"),
  },
  {
    name: "Go-written data stays usable by Node (rollback)",
    run: ({ compare, port }) => sameOnData(compare, port, "go", "go data"),
  },
  {
    name: "backfill script",
    async run({ compare, port }) {
      const seeded = path.join(lib.WORK, "seed");
      const world = path.join(lib.WORK, "world");
      await seed("node", world, port);
      const data = path.join(world, "data");
      // Extra cases: explicit Multi-Arch, a field after Description, a stale
      // Multi-Arch, and a .deb without metadata.
      await record("node", world, port, async (ctx) => {
        const { upload } = client(ctx);
        await upload(lib.deb({ name: "multi", version: "1", extra: "Multi-Arch: foreign\nHomepage: https://example.com\nPriority: optional\nInstalled-Size: 7\n" }));
        await upload(lib.deb({
          name: "after", version: "1", z: "zstd",
          control: "Package: after\nVersion: 1\nArchitecture: amd64\nDescription: short\n long\nMaintainer: T <t@example.com>\nHomepage: https://example.com\n",
        }));
      });
      const metaFile = path.join(data, "default/stable/main/all/old/1.1/metadata.json");
      const stale = JSON.parse(fs.readFileSync(metaFile));
      stale.multiArch = "no";
      stale.installedSize = 99;
      fs.writeFileSync(metaFile, JSON.stringify(stale, null, 2));
      fs.mkdirSync(path.join(data, "default/stray/1"), { recursive: true });
      fs.writeFileSync(path.join(data, "default/stray/1/package.deb"), "stray");
      lib.copyTree(world, seeded);

      const out = {};
      for (const impl of ["node", "go"]) {
        lib.copyTree(seeded, world);
        const [cmd, args] = impl === "node"
          ? ["node", [path.join(lib.REPO, "scripts/backfill-metadata.mjs"), data]]
          : lib.goCommand("pository-backfill", [data]);
        const res = spawnSync(cmd, args, { encoding: "utf8" });
        out[impl] = { stdout: `exit ${res.status}\n${res.stdout}`, files: lib.snapshot(data, lib.makeMasker(world, new Map())).join("\n") };
      }
      compare("backfill: output", out.node.stdout, out.go.stdout);
      compare("backfill: files", out.node.files, out.go.files);
      compare("backfill: ran", "exit 0", out.go.stdout.split("\n")[0]);
    },
  },
  {
    name: "MCP tool",
    async run({ compare }) {
      const msg = (id, method, params) => JSON.stringify({ jsonrpc: "2.0", id, method, ...(params === undefined ? {} : { params }) });
      const call = (id, name, args) => msg(id, "tools/call", args === undefined ? { name } : { name, arguments: args });
      const lines = [
        msg(1, "initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "t", version: "1" } }),
        '{"jsonrpc":"2.0","method":"notifications/initialized"}',
        msg(2, "tools/list"),
        call(3, "generate_github_workflow", {}),
        call(4, "generate_github_workflow", { workflowName: " n ", workflowFile: "f.yml", actionPath: "o/a@v1", packagePath: "p/*.deb", repo: "r", distribution: "d", component: "c", hostSecret: "H", apiKeySecret: "K", junk: 1 }),
        call(5, "gh_secret_commands", {}),
        call(6, "gh_secret_commands", { env: "production", org: "o" }),
        call(7, "gh_secret_commands", { org: " o ", env: "  ", hostSecret: "$&$$", apiKeySecret: "a$`b" }),
        call(8, "gh_secret_commands"),
        call(9, "gh_secret_commands", { env: 1, org: ["a"], hostSecret: null, apiKeySecret: true }),
        call(10, "generate_github_workflow", { workflowName: null }),
        call(11, "nope", {}),
        call(12, "toString", {}),
        call(13, "", {}),
        msg(14, "ping"),
        msg(15, "resources/list"),
        msg(16, "logging/setLevel", { level: "info" }),
        msg(17, "initialize", { protocolVersion: "1999-01-01", capabilities: {}, clientInfo: { name: "t", version: "1" } }),
        msg(18, "initialize"),
        msg(19, "initialize", {}),
        msg(20, "initialize", { protocolVersion: 1, capabilities: [], clientInfo: { name: "a" } }),
        msg(21, "tools/call"),
        msg(22, "tools/call", {}),
        msg(23, "tools/call", { name: 5, arguments: null }),
        call(24, "gh_secret_commands", []),
        msg(25, "tools/list", { cursor: 5 }),
        msg("s", "ping"),
        "not json",
        '{"jsonrpc":"2.0","id":null,"method":"ping"}',
        '{"jsonrpc":"2.0","id":1.5,"method":"ping"}',
        '{"jsonrpc":"2.0","id":90,"method":"ping","extra":1}',
        '{"jsonrpc":"2.0","id":91,"method":"ping","params":[]}',
        '{"id":92,"method":"ping"}',
        '[{"jsonrpc":"2.0","id":93,"method":"ping"}]',
        '{"jsonrpc":"2.0","id":94,"result":{}}',
      ];
      const run = (cmd, args, cwd) =>
        new Promise((resolve) => {
          const p = spawn(cmd, args, { cwd, stdio: "pipe" });
          let out = "";
          p.stdout.on("data", (d) => (out += d));
          p.stdin.write(lines.join("\n") + "\n");
          setTimeout(() => p.stdin.end(), 2500);
          setTimeout(() => p.kill(), 6000);
          p.on("exit", () => resolve(out.split("\n").filter(Boolean).sort().join("\n")));
        });
      const node = await run("node", ["--import=tsx", "src/index.ts"], path.join(lib.REPO, "mcp-action-workflow"));
      const go = await run(...lib.goCommand("pository-mcp"));
      compare("mcp: responses (sorted)", node, go);
      compare("mcp: response count", "26", String(go.split("\n").length));
    },
  },
  {
    name: "startup failures",
    async run({ compare, port }) {
      for (const extra of ["overwritePolicy: sometimes\n", "trustProxy: nonsense\n", "dataRoot: /etc/hostname/nope\n"]) {
        const out = {};
        for (const impl of ["node", "go"]) {
          const dir = fs.mkdtempSync(path.join(lib.WORK, "fail-"));
          const server = await lib.start(impl, lib.writeConfig(dir, port, extra));
          out[impl] = server.ok ? "started" : `exit ${await server.exit}`;
          if (server.ok) await server.stop();
        }
        compare(`startup with ${extra.trim()}`, out.node, out.go);
      }
    },
  },
  {
    name: "TLS",
    async run({ compare, port }) {
      const dir = fs.mkdtempSync(path.join(lib.WORK, "tls-"));
      execFileSync("openssl", ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", "key.pem", "-out", "cert.pem", "-days", "2", "-subj", "/CN=localhost"], { cwd: dir, stdio: "pipe" });
      const out = {};
      for (const impl of ["node", "go"]) {
        const world = path.join(dir, impl);
        const server = await lib.start(impl, lib.writeConfig(world, port, `tls:\n  enabled: true\n  cert: ${dir}/cert.pem\n  key: ${dir}/key.pem\n`));
        const res = await lib.request(port, { path: "/healthz", secure: true });
        out[impl] = lib.renderResponse(res, {});
        await server.stop();
      }
      compare("https /healthz", out.node, out.go);
      compare("https served", "200", out.go.split("\n")[0]);
    },
  },
  {
    name: "damaged index, odd methods, long boundaries, legacy trustProxy",
    async run({ compare, port }) {
      const world = path.join(lib.WORK, "world");
      const seeded = path.join(lib.WORK, "seed");
      fs.rmSync(world, { recursive: true, force: true });
      fs.mkdirSync(path.join(world, "etc"), { recursive: true });
      await record("node", world, port, async (ctx) => {
        const { upload } = client(ctx);
        for (const v of ["1", "2", "3"]) await upload(lib.deb({ name: "dmg", version: v }));
      });
      const indexFile = path.join(world, "data/default/index.json");
      const index = JSON.parse(fs.readFileSync(indexFile));
      delete index.packages[1].version;
      fs.writeFileSync(indexFile, JSON.stringify(index, null, 2));
      lib.copyTree(world, seeded);

      const steps = async (ctx) => {
        const { json, raw, get } = client(ctx);
        await json("POST", "/api/v1/packages/prune", { keepLastN: 2, dryRun: true });
        await json("POST", "/api/v1/packages/prune", { keepLastN: 1 });
        await get("/api/v1/packages");
        for (const method of ["PROPFIND", "REPORT", "SEARCH"]) await ctx.req({ method, path: "/healthz" });
        for (const n of [1, 200, 251, 252, 253, 1000]) {
          const boundary = "b".repeat(n);
          await raw({ type: `multipart/form-data; boundary=${boundary}`, body: `--${boundary}--\r\n` });
        }
        await get("/metrics", {});
      };
      const out = {};
      for (const impl of ["node", "go"]) {
        lib.copyTree(seeded, world);
        fs.rmSync(path.join(world, "logs"), { recursive: true, force: true });
        out[impl] = await record(impl, world, port, steps);
      }
      compare("damaged index: responses", out.node.responses.join("\n\n"), out.go.responses.join("\n\n"));
      const data = (f) => f.filter((x) => !x.startsWith("file 640 logs/")).join("\n");
      compare("damaged index: files", data(out.node.files), data(out.go.files));
      compare("damaged index: all three packages kept", "3", String(out.go.files.filter((f) => f.endsWith("package.deb") || /package\.deb sha256/.test(f)).length));

      // Methods Node's parser refuses.
      for (const impl of ["node", "go"]) {
        const dir = fs.mkdtempSync(path.join(lib.WORK, "m-"));
        const server = await lib.start(impl, lib.writeConfig(dir, port));
        const codes = [];
        for (const method of ["ZZZ1", "FOO"]) codes.push((await lib.request(port, { method, path: "/healthz" })).status);
        out[impl] = codes.join(",");
        await server.stop();
      }
      compare("unknown methods", out.node, out.go);

      // ipaddr.js spellings in POSITORY_TRUST_PROXY.
      for (const value of ["1", "127.1", "0x7f.1", "loopback, 10.0.0.0/8", "::ffff:127.0.0.1", "127.0.0.1/255.0.0.0"]) {
        for (const impl of ["node", "go"]) {
          const dir = fs.mkdtempSync(path.join(lib.WORK, "t-"));
          out[impl] = await record(impl, dir, port, async (ctx) => {
            await ctx.req({ path: "/api/v1/info", headers: { ...A, "x-forwarded-for": "203.0.113.5, 10.1.1.1" } });
          }, new Map(), { POSITORY_TRUST_PROXY: value });
        }
        const ips = (r) => r.files.join("\n").match(/"ip":"[^"]*"/g)?.join() ?? "none";
        compare(`trustProxy ${value}: client address`, ips(out.node), ips(out.go));
      }
    },
  },
  {
    name: "concurrent OIDC with a cold key cache",
    async run({ compare, port, github }) {
      for (const impl of ["node", "go"]) {
        const dir = fs.mkdtempSync(path.join(lib.WORK, "c-"));
        const server = await lib.start(impl, lib.writeConfig(dir, port), github.env);
        const token = github.token();
        const results = await Promise.all(
          Array.from({ length: 30 }, () => lib.request(port, { path: "/api/v1/whoami", headers: { authorization: `Bearer ${token}` } })),
        );
        compare(`${impl}: 30 concurrent OIDC requests`, "200 x30", `200 x${results.filter((r) => r.status === 200).length}`);
        await server.stop();
      }
    },
  },
  {
    // Recorded so that they stay exactly as documented in go/README.md.
    name: "known differences",
    async run({ compare, port }) {
      const got = {};
      for (const impl of ["node", "go"]) {
        const dir = path.join(lib.WORK, "diff-" + impl);
        fs.mkdirSync(path.join(dir, "data/default/stable/main/amd64/foo/1"), { recursive: true });
        fs.writeFileSync(path.join(dir, "data/default/stable/main/amd64/foo/1/package.deb"), "x");
        const server = await lib.start(impl, lib.writeConfig(dir, port));
        const lines = [];
        const pool = "/apt/default/pool/stable/main/amd64/foo_1_";
        for (const [method, p] of [["GET", "/a%zz"], ["GET", pool + "%C3%A9.deb"], ["HEAD", pool + "%C3%A9.deb"], ["GET", pool + "%E2%82%AC.deb"]]) {
          const res = await lib.request(port, { method, path: p });
          const status = String(res.status).startsWith("ERR") ? "ERR" : res.status; // reset or cut off
          lines.push(`${method} ${p} -> ${status} ${res.headers["content-type"] ?? ""} ${res.headers["content-disposition"] ?? ""}`);
        }
        got[impl] = lines.join("\n");
        await server.stop();
      }
      const P = "/apt/default/pool/stable/main/amd64/foo_1_";
      const deb = "application/vnd.debian.binary-package";
      compare("known differences: node", [
        `GET /a%zz -> 400 application/json `,
        `GET ${P}%C3%A9.deb -> 200 ${deb} attachment; filename="foo_1_\u00fd.deb"`,
        `HEAD ${P}%C3%A9.deb -> 500  `,
        `GET ${P}%E2%82%AC.deb -> ERR  `,
      ].join("\n"), got.node);
      compare("known differences: go", [
        `GET /a%zz -> 400 text/plain; charset=utf-8 `,
        `GET ${P}%C3%A9.deb -> 200 ${deb} attachment; filename="foo_1_\u00e9.deb"`,
        `HEAD ${P}%C3%A9.deb -> 200 ${deb} attachment; filename="foo_1_\u00e9.deb"`,
        `GET ${P}%E2%82%AC.deb -> 500 application/json; charset=utf-8 `,
      ].join("\n"), got.go);
    },
  },
];
