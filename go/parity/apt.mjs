#!/usr/bin/env node
// Drives a real apt-get (update, install, upgrade) against the Node server and
// then the Go server, in a throwaway apt/dpkg root, and compares the results.
// Needs apt and root (or fakeroot). Usage: node go/parity/apt.mjs
import fs from "node:fs";
import path from "node:path";
import { execFile } from "node:child_process";
import * as lib from "./lib.mjs";

const A = { "x-api-key": lib.ADMIN };

function sh(cmd, args) {
  const env = lib.cleanEnv();
  env.LC_ALL = "C";
  return new Promise((resolve) =>
    execFile(cmd, args, { env, encoding: "utf8" }, (err, stdout, stderr) => resolve({ code: err?.code ?? 0, out: stdout + stderr })),
  );
}

function aptRoot(root, port, arch) {
  fs.rmSync(root, { recursive: true, force: true });
  for (const d of ["etc/apt/sources.list.d", "etc/apt/preferences.d", "etc/apt/apt.conf.d", "var/lib/apt/lists/partial", "var/cache/apt/archives/partial", "var/lib/dpkg/info", "var/lib/dpkg/updates", "var/log/apt", "var/log"]) {
    fs.mkdirSync(path.join(root, d), { recursive: true });
  }
  fs.writeFileSync(path.join(root, "var/lib/dpkg/status"), "");
  fs.writeFileSync(path.join(root, "etc/apt/sources.list"), `deb [trusted=yes] http://127.0.0.1:${port}/apt/default stable main\n`);
  const opts = [
    `Dir=${root}`, `Dir::State::status=${root}/var/lib/dpkg/status`, `APT::Architecture=${arch}`, `APT::Architectures::=${arch}`,
    "APT::Sandbox::User=root", "Acquire::Languages=none", `DPkg::Options::=--root=${root}`,
    `DPkg::Options::=--log=${root}/var/log/dpkg.log`, "DPkg::Options::=--force-architecture", "Debug::NoLocking=true",
  ].flatMap((o) => ["-o", o]);
  // apt.conf in the throwaway root keeps the host's architecture list out.
  fs.writeFileSync(path.join(root, "apt.conf"), `APT::Architectures { "${arch}"; };\n`);
  return {
    get: (...args) => sh("apt-get", ["-c", path.join(root, "apt.conf"), ...opts, "-y", ...args]),
    cache: (...args) => sh("apt-cache", ["-c", path.join(root, "apt.conf"), ...opts, ...args]),
    installed: () => sh("dpkg-query", [`--admindir=${root}/var/lib/dpkg`, "-W", "-f=${Package} ${Version} ${Architecture} ${db:Status-Status}\\n"]),
  };
}

const debs = () => [
  lib.deb({ name: "hello-data", version: "1.0", arch: "all", z: "zstd", description: "shared data\n for hello" }),
  lib.deb({ name: "hello", version: "1.0", z: "gzip", extra: "Depends: hello-data (>= 1.0)\n" }),
  // No Depends: this host's dpkg is amd64, so for it an "all" package cannot
  // satisfy a dependency of a (foreign) arm64 one.
  lib.deb({ name: "hello", version: "1.0", arch: "arm64", z: "xz" }),
  lib.deb({ name: "epochal", version: "1:2.0+b1~rc1-3", z: "zstd" }),
  lib.deb({ name: "multi", version: "3.0", z: "xz", extra: "Multi-Arch: foreign\nProvides: virtual-multi\nSection: utils\nPriority: optional\n" }),
];

async function scenario(impl, port) {
  const world = path.join(lib.WORK, "world");
  const root = path.join(lib.WORK, "aptroot");
  fs.rmSync(world, { recursive: true, force: true });
  fs.mkdirSync(world);
  const server = await lib.start(impl, lib.writeConfig(world, port));
  if (!server.ok) throw new Error(server.output());
  const upload = async (file) => {
    const form = lib.uploadForm(file);
    const res = await lib.request(port, { method: "POST", path: "/api/v1/packages", headers: { ...A, "content-type": form.type }, body: form.body });
    if (res.status !== 201) throw new Error(`upload: ${res.status} ${res.body}`);
  };
  const log = [];
  const step = async (label, result) => {
    const r = await result;
    // Speeds, sizes on disk and paths differ between runs only by timing.
    const out = r.out.split(lib.WORK).join("<WORK>").replace(/Fetched .*\n/g, "Fetched <n>\n").replace(/\r/g, "");
    log.push(`## ${label} (exit ${r.code})\n${out}`);
    return r;
  };

  for (const d of debs()) await upload(d);

  // Old bug, the same in both: with no armhf build in the repository, Release
  // does not list armhf, so an armhf host cannot even get the "all" packages.
  for (const arch of ["armhf"]) {
    const apt = aptRoot(root, port, arch);
    await step(`${arch} update`, apt.get("update"));
    await step(`${arch} cannot see hello-data`, apt.get("install", "hello-data"));
  }

  for (const arch of ["amd64", "arm64"]) {
    const apt = aptRoot(root, port, arch);
    await step(`${arch} update`, apt.get("update"));
    await step(`${arch} show`, apt.cache("show", "hello", "hello-data", "epochal", "multi"));
    await step(`${arch} install`, apt.get("install", "hello", ...(arch === "amd64" ? ["epochal", "multi"] : ["hello-data"])));
    await step(`${arch} installed`, apt.installed());
    // Nothing may be reported as upgradeable right after installing.
    await step(`${arch} upgrade is a no-op`, apt.get("-s", "upgrade"));
    if (arch === "amd64") {
      await upload(lib.deb({ name: "hello", version: "1.1", z: "zstd", extra: "Depends: hello-data (>= 1.0)\n" }));
      await step("update after upload", apt.get("update"));
      await step("upgrade", apt.get("upgrade"));
      await step("installed after upgrade", apt.installed());
    }
  }
  await server.stop();
  return log.join("\n");
}

lib.buildGo();
const port = await lib.freePort();
const node = await scenario("node", port);
const go = await scenario("go", port);
console.log(go);
const ok = node === go;
if (!ok) {
  fs.writeFileSync("/tmp/pository-apt-node.txt", node);
  fs.writeFileSync("/tmp/pository-apt-go.txt", go);
}
const required = ["amd64 installed (exit 0)", "Setting up hello (1.1)", "hello 1.0 arm64 installed"];
const missing = required.filter((s) => !go.includes(s));
console.log(`\napt output ${ok ? "identical" : "DIFFERS"} between Node and Go${missing.length ? `; missing: ${missing.join(", ")}` : ""}`);
fs.rmSync(lib.WORK, { recursive: true, force: true });
process.exit(ok && !missing.length ? 0 : 1);
