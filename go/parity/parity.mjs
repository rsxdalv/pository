#!/usr/bin/env node
// Runs every scenario against the Node server and the Go server and compares
// responses, stored files and logs. Usage (from the repository root, after
// `npm ci`): node go/parity/parity.mjs [name-filter]
import fs from "node:fs";
import path from "node:path";
import * as lib from "./lib.mjs";
import { scenarios } from "./scenarios.mjs";
import { extraChecks } from "./extra.mjs";

const filter = process.argv[2];
let compared = 0;
let failed = 0;

export function compare(label, a, b) {
  compared++;
  if (a === b) return true;
  failed++;
  console.log(`\n✗ ${label}`);
  const x = String(a).split("\n");
  const y = String(b).split("\n");
  let i = 0;
  while (i < x.length && x[i] === y[i]) i++;
  const cut = (l) => l.slice(Math.max(0, i - 3), i + 6).map((s) => "    " + s.slice(0, 300)).join("\n");
  console.log("  node:\n" + cut(x) + "\n  go:\n" + cut(y));
  const [p, q] = [x[i] ?? "", y[i] ?? ""];
  if (p.length > 300 || q.length > 300) {
    let j = 0;
    while (j < p.length && p[j] === q[j]) j++;
    console.log(`  first difference at column ${j}:\n    node: ${p.slice(Math.max(0, j - 120), j + 180)}\n    go:   ${q.slice(Math.max(0, j - 120), j + 180)}`);
  }
  return false;
}

async function run(impl, scenario, port, github) {
  const dir = path.join(lib.WORK, "world");
  fs.rmSync(dir, { recursive: true, force: true });
  fs.mkdirSync(dir);
  const cfg = lib.writeConfig(dir, port, scenario.config);
  fs.writeFileSync(path.join(dir, "etc", "api-keys.json"), '{"keys":[]}');
  const server = await lib.start(impl, cfg, { ...(github?.env ?? {}), ...scenario.env });
  if (!server.ok) throw new Error(`${impl} did not start:\n${server.output()}`);
  const secrets = new Map();
  const transcript = [];
  const ctx = {
    dir,
    github,
    secret: (value, label) => secrets.set(value, label),
    async req(options) {
      const res = await lib.request(port, options);
      transcript.push({ options, res });
      return res;
    },
  };
  await scenario.steps(ctx);
  // Node writes its log asynchronously and drops what is pending on exit.
  await new Promise((r) => setTimeout(r, 500));
  await server.stop();
  const mask = lib.makeMasker(dir, secrets);
  return {
    responses: transcript.map(({ options, res }) => ({
      label: `${options.method ?? "GET"} ${options.path}`,
      text: mask(lib.renderResponse(res, options)),
    })),
    files: lib.snapshot(dir, mask),
  };
}

function compareRun(name, node, go) {
  compare(`${name}: number of requests`, node.responses.length, go.responses.length);
  node.responses.forEach((r, i) => {
    let a = r.text;
    let b = go.responses[i]?.text;
    // Known difference: Go's HTTP server rejects a malformed percent escape
    // itself, so only the status can match.
    if (/%(?![0-9a-fA-F]{2})/.test(r.label)) [a, b] = [a.split("\n")[0], b?.split("\n")[0]];
    compare(`${name}: #${i} ${r.label.slice(0, 160)}`, a, b);
  });
  // Node sometimes exits before its last line is flushed.
  const logOf = (files) =>
    files.filter((f) => f.startsWith("file 640 logs/")).map((f) => f.replace(/^.*"message":"Shutting down\.\.\."}\n?/m, ""));
  const rest = (files) => files.filter((f) => !f.startsWith("file 640 logs/"));
  compare(`${name}: files written`, rest(node.files).join("\n"), rest(go.files).join("\n"));
  if (process.env.PARITY_KEEP) {
    for (const [impl, r] of [["node", node], ["go", go]]) fs.writeFileSync(path.join(lib.WORK, `${impl}.log`), logOf(r.files).join("\n"));
  }
  compare(`${name}: log`, logOf(node.files).join("\n"), logOf(go.files).join("\n"));
}

lib.buildGo();
const port = await lib.freePort();
const github = await lib.fakeGitHub();
for (const scenario of scenarios) {
  if (filter && !scenario.name.includes(filter)) continue;
  const before = failed;
  const gh = scenario.needs === "github" ? github : undefined;
  const node = await run("node", scenario, port, gh);
  const go = await run("go", scenario, port, gh);
  compareRun(scenario.name, node, go);
  console.log(`${failed === before ? "✓" : "✗"} ${scenario.name}: ${node.responses.length} requests`);
}
for (const check of extraChecks) {
  if (filter && !check.name.includes(filter)) continue;
  const before = failed;
  await check.run({ compare, port, github });
  console.log(`${failed === before ? "✓" : "✗"} ${check.name}`);
}
github.close();
if (process.env.PARITY_KEEP) console.log("work dir:", lib.WORK);
else fs.rmSync(lib.WORK, { recursive: true, force: true });
console.log(`\n${compared} comparisons, ${failed} differences`);
process.exit(failed ? 1 : 0);
