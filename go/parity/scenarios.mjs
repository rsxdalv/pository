// Request sequences run against both implementations.
import fs from "node:fs";
import path from "node:path";
import crypto from "node:crypto";
import { deb, multipart, uploadForm, ADMIN, sha } from "./lib.mjs";

const A = { "x-api-key": ADMIN };
const JSONH = { ...A, "content-type": "application/json" };

/** Helpers bound to one running server. */
export function client(ctx) {
  const get = (p, headers = A) => ctx.req({ path: p, headers });
  const json = (method, p, body, headers = JSONH) =>
    ctx.req({ method, path: p, headers, body: typeof body === "string" ? body : JSON.stringify(body) });
  const upload = (file, opts = {}, headers = A) => {
    const form = uploadForm(file, opts);
    return ctx.req({ method: "POST", path: "/api/v1/packages", headers: { ...headers, "content-type": form.type }, body: form.body });
  };
  const raw = (form, headers = A) =>
    ctx.req({ method: "POST", path: "/api/v1/packages", headers: { ...headers, "content-type": form.type }, body: form.body });
  const createKey = async (label, body) => {
    const res = await json("POST", "/api/v1/keys", body);
    const data = JSON.parse(res.body);
    if (data.key) {
      ctx.secret(data.id, `<ID:${label}>`);
      ctx.secret(data.key, `<KEY:${label}>`);
    }
    return { id: data.id, h: { "x-api-key": data.key } };
  };
  return { get, json, upload, raw, createKey };
}

const fixtures = () => ({
  foo12: deb({ name: "foo", version: "1.2" }),
  foo110: deb({ name: "foo", version: "1.10", z: "xz" }),
  foo19: deb({ name: "foo", version: "1.9", z: "zstd" }),
  foorc: deb({ name: "foo", version: "1.0~rc1" }),
  fooEpoch: deb({ name: "foo", version: "1:0.5+b1-2", arch: "arm64" }),
  bar: deb({ name: "bar", version: "1.0", arch: "all" }),
  rich: deb({
    name: "rich", version: "2.0",
    extra: "Multi-Arch: foreign\nDepends: libc6 (>= 2.30), foo\nPre-Depends: dpkg (>= 1.19)\nRecommends: nothing\nSuggests: bar\nConflicts: old-rich\nBreaks: broken (<< 2)\nReplaces: old-rich\nProvides: richness\nSection: utils\nPriority: optional\nInstalled-Size: 12\nHomepage: https://example.com/rich?a=1&b=<2>\n",
    description: "a rich package <with> \"quotes\" & more\n First long line.\n .\n   Indented line with\ttab.\n Unicode: héllo ☃ \u2028 end",
  }),
  richXz: deb({
    name: "richxz", version: "0.1", z: "xz",
    description: "xz description\n continuation one\n continuation two", extra: "Depends: foo\n",
  }),
  latin1: deb({
    name: "latin", version: "1.0",
    control: Buffer.from("Package: latin\nVersion: 1.0\nArchitecture: armhf\nMaintainer: J\xf6rg <j@example.com>\nDescription: caf\xe9 \xe2\x82 cut\n", "latin1"),
  }),
  descFirst: deb({
    name: "descfirst", version: "1.0",
    control: "Package: descfirst\nVersion: 1.0\nArchitecture: amd64\nDescription: description first\nMaintainer: T <t@example.com>\nHomepage: https://example.com\n",
  }),
});

export const scenarios = [
  {
    name: "api: probes, auth and keys",
    async steps(ctx) {
      const { get, json, createKey } = client(ctx);
      for (const p of ["/healthz", "/healthz?x=1", "/readyz", "/healthz/", "/nope", "/api/v1/nope", "/", "/api", "/%61pt/default/dists/stable/Release", "/apt/%zz", "/%ff", "/a%2", "/api/v1/packages/"]) {
        await get(p, {});
        await get(p);
      }
      for (const m of ["HEAD", "POST", "PUT", "DELETE", "PATCH", "OPTIONS"]) {
        await ctx.req({ method: m, path: "/healthz", headers: {} });
        await ctx.req({ method: m, path: "/api/v1/info", headers: A });
      }
      await get("/api/v1/info", {});
      await get("/api/v1/info", { "x-api-key": "wrong" });
      await get("/api/v1/info", { "x-api-key": "" });
      await get("/api/v1/info", { authorization: "Basic abc" });
      await get("/api/v1/info", { authorization: "Bearer " });
      await get("/api/v1/info", { authorization: "Bearer a.b.c" });
      await get("/api/v1/whoami", {});
      await get("/api/v1/whoami");
      await get("/api/v1/info");
      await get("/api/v1/stats");
      await get("/api/v1/keys");

      const read = await createKey("read", { role: "read", description: "ci <reader> & \u2028" });
      const write = await createKey("write", { role: "write" });
      const admin = await createKey("admin", { role: "admin", description: null, scope: null });
      const scoped = await createKey("scoped", { role: "write", scope: { repos: ["other"], distributions: ["testing"] } });
      await createKey("scopedAdmin", { role: "admin", scope: { repos: ["other"] }, description: 5 });
      await createKey("odd", { role: "read", description: { b: 1, a: [1.5, 1e21, 1e-7, -0, 100, true, null] }, scope: "text", extra: 1 });
      await get("/api/v1/keys");
      for (const who of [read, write, admin, scoped]) {
        await get("/api/v1/whoami", who.h);
        await get("/api/v1/keys", who.h);
        await get("/api/v1/packages", who.h);
        await get("/api/v1/info", who.h);
        await get("/api/v1/oidc-overrides", who.h);
        await ctx.req({ method: "DELETE", path: "/api/v1/packages/default/stable/main/amd64/x/1", headers: who.h });
        await ctx.req({ method: "DELETE", path: "/api/v1/keys/zzz", headers: who.h });
      }
      await get("/api/v1/keys");

      for (const body of ['{"role":"root"}', "{}", "[1]", '"x"', "1", "true", "null", "", "{bad", '{"__proto__":1}', '{"a":{"constructor":{"prototype":1}}}', '{"a":{"constructor":1}, "role":"nope"}', "\ufeff{\"role\":\"no\"}", '{"role":["read"]}']) {
        await json("POST", "/api/v1/keys", body);
      }
      await json("POST", "/api/v1/keys", Buffer.from('{"role":"\xff"}', "latin1").toString("latin1"));
      await ctx.req({ method: "POST", path: "/api/v1/keys", headers: JSONH, body: Buffer.from([0x7b, 0xff, 0x7d]) });
      for (const type of ["text/plain", "text/plain; charset=utf-8", "text/xml", "application/jsonx", "APPLICATION/JSON", "application/json ;x", "bogus", ""]) {
        await ctx.req({ method: "POST", path: "/api/v1/keys", headers: { ...A, "content-type": type }, body: '{"role":"nope"}' });
      }
      await ctx.req({ method: "POST", path: "/api/v1/keys", headers: A, body: "x" });
      await ctx.req({ method: "POST", path: "/api/v1/keys", headers: A });
      await ctx.req({ method: "POST", path: "/api/v1/keys", headers: { ...JSONH, "transfer-encoding": "chunked" }, body: '{"role":"nope"}' });
      await ctx.req({ method: "POST", path: "/nope", headers: JSONH, body: "{bad" });
      await ctx.req({ method: "POST", path: "/nope", headers: { "content-type": "text/xml" }, body: "x" });
      await ctx.req({ method: "DELETE", path: "/api/v1/keys/zzz", headers: JSONH });
      await ctx.req({ method: "GET", path: "/api/v1/keys", headers: { ...JSONH }, body: "{bad" });
      await ctx.req({ method: "DELETE", path: `/api/v1/keys/${read.id}`, headers: A });
      await get("/api/v1/info", read.h);
      await ctx.req({ method: "DELETE", path: `/api/v1/keys/${read.id}`, headers: A });
      await ctx.req({ method: "DELETE", path: "/api/v1/keys/", headers: A });
      await get("/api/v1/keys");
      await get("/metrics", {});
    },
  },
  {
    name: "packages: upload, list, download, delete, prune, apt",
    async steps(ctx) {
      const { get, json, upload, raw, createKey } = client(ctx);
      const f = fixtures();
      const write = await createKey("write", { role: "write" });
      const read = await createKey("read", { role: "read" });
      const scoped = await createKey("scoped", { role: "write", scope: { repos: ["other"], distributions: ["testing"] } });
      const scopedAdmin = await createKey("scopedAdmin", { role: "admin", scope: { repos: ["other"] } });
      const apt = async (repo = "default", dist = "stable") => {
        await get(`/apt/${repo}/dists/${dist}/Release`, {});
        for (const c of ["main", "contrib"]) {
          for (const a of ["amd64", "arm64", "armhf", "all"]) {
            await get(`/apt/${repo}/dists/${dist}/${c}/binary-${a}/Packages`, {});
            await get(`/apt/${repo}/dists/${dist}/${c}/binary-${a}/Packages.gz`, {});
          }
        }
      };
      await apt();

      for (const file of [f.foo12, f.foo110, f.foo19, f.foorc, f.fooEpoch, f.bar, f.rich, f.richXz, f.latin1, f.descFirst]) {
        await upload(file);
      }
      // Without a usable filename an xz or zstd package cannot be named.
      await upload(f.foo110, { filename: "pkg.deb" });
      await upload(f.richXz, { filename: "pkg.deb" });
      await upload(f.foo12, {}, write.h);
      await upload(deb({ name: "foo", version: "1.2", description: "changed" }), {}, write.h);
      await upload(deb({ name: "foo", version: "1.2", description: "changed again" }));
      await upload(f.foo12, {}, read.h);
      await upload(f.foo12, {}, {});
      await upload(f.foo12, {}, scoped.h);
      await upload(f.foo12, { repo: "other", distribution: "testing" }, scoped.h);
      await upload(f.foo12, { repo: "other" }, scoped.h);
      await upload(f.foo12, { distribution: "testing" }, scoped.h);
      // A value that sanitises to nothing, with a scoped key.
      await upload(f.foo19, { repo: "other", distribution: ".." }, scoped.h);
      await upload(f.bar, { repo: "2024" });
      await upload(f.bar, { repo: "nope" });
      await upload(f.bar, { repo: "../etc" });
      await upload(f.bar, { repo: "" });
      await upload(f.bar, { component: "contrib" });
      await upload(f.bar, { distribution: "un/stable", component: "a..b\\c" });
      await upload(f.bar, { distribution: "...hidden", component: "....//x" });
      await apt();
      await apt("other", "testing");
      await apt("2024");
      // Repo "" lists every repository.
      await get("/apt//dists/stable/Release", {});
      await get("/apt//dists/stable/main/binary-amd64/Packages", {});
      await get("/apt/nothing/dists/stable/Release", {});

      // Paths with traversal, encodings and odd names.
      for (const p of [
        "/apt/default/pool/stable/main/amd64/foo_1.2_amd64.deb",
        "/apt/default/pool/stable/main/amd64/foo_1.2_anything.deb",
        "/apt/default/pool/stable/main/amd64/foo_9.9_amd64.deb",
        "/apt/default/pool/stable/main/amd64/foo_1.2.deb",
        "/apt/default/pool/stable/main/amd64/foo%5f1.2%5famd64.deb",
        "/apt/default/pool/stable/main/arm64/foo_1:0.5+b1-2_arm64.deb",
        "/apt/default/pool/stable/main/arm64/foo_1%3a0.5%2bb1-2_arm64.deb",
        "/apt/default/pool/stable/main/amd64/foo_1.0%7erc1_amd64.deb",
        "/apt/other/pool/stable/main/amd64/foo_1.2_amd64.deb",
        "/apt/x%2F..%2Fdefault/pool/stable/main/amd64/foo_1.2_amd64.deb",
        "/apt/%2e%2e/pool/data/default%2Fstable/main%2Famd64/foo_1.2_amd64.deb",
        "/apt/default/pool/stable/main/amd64/..%2F..%2Fx_1_all.deb",
        "/apt/default/pool/stable/main/amd64/foo_1.2_%22q%22.deb",
        "/apt/default/pool/stable/main/amd64/foo_1.2_%0A.deb",
        "/apt/default%00/pool/stable/main/amd64/foo_1.2_amd64.deb",
        "/apt/" + "r".repeat(100) + "/dists/stable/Release",
        "/apt/" + "r".repeat(101) + "/dists/stable/Release",
        "/apt/default/pool/stable/main/amd64/foo_1.2_" + "a".repeat(100) + ".deb",
        "/apt/a%2Fb%3Fc%23%25d%2541%20/dists/stable/Release",
        "/apt/default/dists/stable%2F..%2F..%2Fother%2Ftesting/Release",
        "/apt/%2e%2e%2F%2e%2e/dists/stable/Release",
        "/apt/x#y/dists/stable/Release",
        "/apt/default/dists/stable/Release?x=1",
        "/apt/default/dists/stable/Release/",
        "/apt/default/dists/stable/main/binary-/Packages",
        "/apt/default/dists/stable/main/binary-amd64/Packages.xz",
        "/apt/default/dists/stable/InRelease",
      ]) {
        await get(p, {});
        await ctx.req({ method: "HEAD", path: p });
      }

      // Listing and filters.
      for (const q of ["", "?repo=default", "?repo=other", "?repo=", "?repo=nope", "?name=FO", "?name=ric&architecture=amd64", "?version=1.2", "?version=1%3A0.5%2Bb1-2", "?distribution=stable&component=contrib", "?distribution=a&distribution=b", "?architecture=all", "?name=a&name=b", "?repo=a&repo=b", "?name=%zz", "?name=a+b&junk=1"]) {
        await get("/api/v1/packages" + q, read.h);
      }
      for (const p of [
        "default/stable/main/amd64/foo/1.2", "default/stable/main/amd64/rich/2.0", "default/stable/main/amd64/foo/9",
        "default/stable/main/arm64/foo/1%3A0.5%2Bb1-2", "default/stable/main/amd64/..%2Ffoo/1.2", "%2e%2e/stable/main/amd64/foo/1.2",
        "default/stable/main/amd64/foo/" + "1".repeat(101),
      ]) {
        await get("/api/v1/packages/" + p, read.h);
        await get(`/api/v1/packages/${p}/download`, read.h);
        await ctx.req({ method: "HEAD", path: `/api/v1/packages/${p}/download`, headers: read.h });
      }
      for (const p of [
        "stable/main/amd64/foo_1.2.deb", "stable/main/amd64/foo_1.2.deb?repo=other", "testing/main/amd64/foo_1.2.deb?repo=other",
        "stable/main/amd64/foo_1.2_amd64.deb", "stable/main/amd64/foo.deb", "stable/main/amd64/foo_1.2.deb?repo=a&repo=b",
        "stable/main/all/bar_1.0.deb?repo=2024", "stable/main/amd64/foo_%22.deb", "st%2Fable/main/amd64/foo_1.2.deb",
      ]) {
        await get("/repo/" + p, read.h);
      }
      await get("/api/v1/stats", read.h);
      await get("/api/v1/info", read.h);

      // Prune.
      for (const body of ['{"keepLastN":0}', '{"keepLastN":1.5}', '{"keepLastN":"2"}', "{}", '{"keepLastN":1,"name":null}', '{"keepLastN":1,"repo":1}', '{"keepLastN":2.0,"name":"foo","dryRun":true}', '{"keepLastN":1,"dryRun":"yes","name":"nothing"}', '{"keepLastN":1,"dryRun":true}', '{"keepLastN":1e400}']) {
        await json("POST", "/api/v1/packages/prune", body);
      }
      await json("POST", "/api/v1/packages/prune", { keepLastN: 1, dryRun: true }, { ...scopedAdmin.h, "content-type": "application/json" });
      await json("POST", "/api/v1/packages/prune", { keepLastN: 1 }, { ...write.h, "content-type": "application/json" });
      await json("POST", "/api/v1/packages/prune", { keepLastN: 2, name: "foo", repo: "default", distribution: "stable" });
      await get("/api/v1/packages?name=foo");
      await apt();

      // Delete, with keys of different scopes.
      await ctx.req({ method: "DELETE", path: "/api/v1/packages/default/stable/main/amd64/rich/2.0", headers: write.h });
      await ctx.req({ method: "DELETE", path: "/api/v1/packages/default/stable/main/amd64/rich/2.0", headers: scopedAdmin.h });
      await ctx.req({ method: "DELETE", path: "/api/v1/packages/default/stable/main/amd64/rich/2.0", headers: A });
      await ctx.req({ method: "DELETE", path: "/api/v1/packages/2024/stable/main/all/bar/1.0", headers: A });
      // Dot segments sanitise to "", widening the delete to a whole directory.
      await ctx.req({ method: "DELETE", path: "/api/v1/packages/default/unstable/abc/all/%2e/%2e", headers: A });
      await get("/api/v1/packages?repo=default");
      await apt();
      await get("/api/v1/stats");

      // Upload validation and multipart edge cases.
      const ar = (members) => {
        const chunks = [Buffer.from("!<arch>\n")];
        for (const [name, data, size] of members) {
          chunks.push(Buffer.from(name.padEnd(16) + "0".padEnd(12) + "0".padEnd(6) + "0".padEnd(6) + "100644".padEnd(8) + String(size ?? data.length).padEnd(10) + "`\n"), Buffer.from(data));
          if (data.length % 2) chunks.push(Buffer.from("\n"));
        }
        return Buffer.concat(chunks);
      };
      const bin = ["debian-binary", "2.0\n"];
      for (const [file, filename] of [
        [Buffer.alloc(0), "a.deb"],
        [Buffer.from("not a deb"), "a.deb"],
        [Buffer.from("!<arch>\n"), "a.deb"],
        [ar([["x", "abcd"]]), "a.deb"],
        [ar([["debian-binary", "3.0 \xe2\x82\n"]]), "a.deb"],
        [ar([bin]), "a.deb"],
        [ar([bin, ["control.tar.gz", "junk"]]), "a.deb"],
        [ar([bin, ["control.tar.gz", "junk"], ["data.tar.gz", ""]]), "a.deb"],
        [ar([bin, ["control.tar.gz", "junk"], ["data.tar.gz", ""]]), "namefb_1.0_amd64.deb"],
        [ar([bin, ["control.tar.gz", "junk"], ["data.tar.gz", ""]]), "Bad Name_1.0_amd64.deb"],
        [ar([bin, ["control.tar.gz", "junk"], ["data.tar.gz", ""]]), "ok_-1_amd64.deb"],
        [ar([bin, ["control.tar.gz", "junk"], ["data.tar.gz", ""]]), "ok_1_AMD64.deb"],
        [ar([bin, ["control.tar.gz", "junk"], ["data.tar.gz", ""]]), "ok_1_Weird_Arch.deb"],
        [ar([bin, ["control.tar.gz", "junk"], ["data.tar.gz", ""]]), "dir\\sub/fallback_2_all.deb"],
        [ar([bin, ["control.tar", "junk"], ["data.tar", ""]]), "plain_1_all.deb"],
      ]) {
        await upload(file, { filename });
      }
      await raw(multipart([["repo", "default"]]));
      await raw(multipart([["upload", f.bar, { filename: "b.deb" }]]));
      await raw(multipart([["file", f.bar, { type: "application/octet-stream" }]]));
      await raw(multipart([["file", "junk", { filename: "a.deb" }], ["file", f.bar, { filename: "b.deb" }]]));
      await raw(multipart([["file", f.bar, { filename: "a.deb" }], ["file", "junk", { filename: "b.deb" }]]));
      await raw(multipart([["architecture", "arm64"], ["file", f.bar, { filename: "a.deb" }]]));
      await raw(multipart([["repo", '"other"', { type: "application/json" }], ["file", f.bar, { filename: "a.deb" }]]));
      await raw(multipart([["repo", '{"a":1}', { type: "application/json" }], ["file", f.bar, { filename: "a.deb" }]]));
      await raw(multipart([["repo", "{bad", { type: "application/json" }], ["file", f.bar, { filename: "a.deb" }]]));
      await raw(multipart([["toString", "x"], ["file", f.bar, { filename: "a.deb" }]]));
      await raw(multipart([["constructor", "x", { filename: "c" }], ["file", f.bar, { filename: "a.deb" }]]));
      await raw(multipart([["repo", "default"], ["file", Buffer.alloc(2097153), { filename: "big.deb" }]]));
      await raw(multipart([["repo", "default"], ["file", Buffer.alloc(2097152), { filename: "big.deb" }]]));
      const whole = uploadForm(f.bar).body;
      const type = uploadForm(f.bar).type;
      for (const cut of [0, 5, 40, 120, 200, whole.length - 300, whole.length - 30, whole.length - 26, whole.length - 4, whole.length - 2]) {
        await raw({ type, body: whole.subarray(0, cut) });
      }
      await raw({ type, body: Buffer.concat([Buffer.from("preamble\r\n"), whole, Buffer.from("epilogue")]) });
      await raw({ type: 'multipart/form-data; boundary="PARITYBOUNDARY"', body: whole });
      await raw({ type: "multipart/form-data", body: whole });
      await raw({ type: "multipart/mixed; boundary=x", body: whole });
      await raw({ type: "application/json", body: "{}" });
      await raw({ type: "text/plain", body: "x" });
      await ctx.req({ method: "POST", path: "/api/v1/packages", headers: A });
      await ctx.req({
        method: "POST", path: "/api/v1/packages", headers: { ...A, "content-type": "multipart/form-data; boundary=B" },
        body: Buffer.concat([Buffer.from("--B\r\nContent-Disposition: form-data; name=\"f\"; filename*=utf-8''ext%5F1%5Fall.deb\r\n\r\n"), ar([bin, ["control.tar.gz", "junk"], ["data.tar.gz", ""]]), Buffer.from("\r\n--B--\r\n")]),
      });
      await get("/api/v1/packages");
      await apt();
      await get("/metrics", {});
    },
  },
  {
    name: "oidc overrides and CORS",
    async steps(ctx) {
      const { get, json } = client(ctx);
      await get("/api/v1/oidc-overrides");
      for (const [p, body] of [
        ["rsxdalv/mono", { packages: ["a", "b"] }], ["rsxdalv/bot", { packages: ["*"] }], ["2024", { packages: [] }],
        ["a%2Fb%20c/d/", { packages: ["x"], junk: 1 }], ["rsxdalv/bad", { packages: "x" }], ["rsxdalv/bad", { packages: [1] }],
        ["rsxdalv/bad", {}], ["", { packages: [] }],
      ]) {
        await json("PUT", "/api/v1/oidc-overrides/" + p, body);
      }
      await json("PUT", "/api/v1/oidc-overrides/x", "null");
      await ctx.req({ method: "PUT", path: "/api/v1/oidc-overrides/x", headers: A });
      await get("/api/v1/oidc-overrides");
      await ctx.req({ method: "DELETE", path: "/api/v1/oidc-overrides/rsxdalv/bot", headers: A });
      await ctx.req({ method: "DELETE", path: "/api/v1/oidc-overrides/nothing", headers: A });
      await ctx.req({ method: "DELETE", path: "/api/v1/oidc-overrides/", headers: A });
      await get("/api/v1/oidc-overrides/x");
      await get("/api/v1/oidc-overrides");

      const origins = [undefined, "http://localhost:3223", "http://127.0.0.1:1", "https://evil.example.com", "https://dash.example.com", "null", ""];
      for (const origin of origins) {
        const o = origin === undefined ? {} : { origin };
        await get("/api/v1/whoami", { ...A, ...o });
        await get("/api/v1/whoami", { ...o });
        await get("/healthz", o);
        for (const extra of [{}, { "access-control-request-method": "DELETE" }, { "access-control-request-method": "PUT", "access-control-request-headers": "x-api-key, content-type" }]) {
          await ctx.req({ method: "OPTIONS", path: "/api/v1/packages", headers: { ...o, ...extra } });
          await ctx.req({ method: "OPTIONS", path: "/apt/default/x", headers: { ...o, ...extra } });
          await ctx.req({ method: "OPTIONS", path: "/nope", headers: { ...o, ...extra, ...A } });
        }
      }
      await get("/metrics", {});
    },
  },
  {
    name: "configured CORS origins, scoped allowedRepos, retention, reject policy",
    config: "corsOrigins: [https://dash.example.com]\nallowedRepos: []\nretention:\n  enabled: true\n  keepLastN: 2\n  maxAgeDays: 0\noverwritePolicy: reject\ntrustProxy: false\n",
    async steps(ctx) {
      const { get, upload } = client(ctx);
      for (const origin of ["http://localhost:3223", "https://dash.example.com"]) {
        await get("/api/v1/info", { ...A, origin });
        await ctx.req({ method: "OPTIONS", path: "/api/v1/info", headers: { origin, "access-control-request-method": "GET" } });
      }
      for (const v of ["2.0", "3.0", "4.0", "1.0", "0.5"]) await upload(deb({ name: "keeper", version: v }), { repo: "anything" });
      await get("/api/v1/packages?name=keeper");
      await upload(deb({ name: "keeper", version: "4.0", description: "other" }), { repo: "anything" });
      await upload(deb({ name: "keeper", version: "1.0" }), { repo: "anything" });
      await upload(deb({ name: "keeper", version: "0.5" }), { repo: "anything" });
      await upload(deb({ name: "keeper", version: "2.0" }), { repo: "" });
      await upload(deb({ name: "keeper", version: "2.0" }), { repo: "..", distribution: "..", component: ".." });
      await get("/api/v1/packages");
      await get("/apt/anything/dists/stable/Release", {});
      await get("/api/v1/info");
    },
  },
  {
    name: "environment overrides",
    env: {
      POSITORY_MAX_UPLOAD_SIZE: "3000", POSITORY_RATE_LIMIT_MAX: "1000", POSITORY_OVERWRITE_POLICY: " allow ",
      POSITORY_CORS_ORIGINS: " https://a.example.com , https://b.example.com,", POSITORY_TRUST_PROXY: "true",
      POSITORY_ADMIN_KEY: "env-admin-key",
    },
    async steps(ctx) {
      const E = { "x-api-key": "env-admin-key" };
      await ctx.req({ path: "/api/v1/info", headers: A });
      await ctx.req({ path: "/api/v1/info", headers: { ...E, origin: "https://b.example.com", "x-forwarded-for": "203.0.113.9, 10.0.0.1" } });
      await client(ctx).upload(Buffer.alloc(3001), {}, E);
      await client(ctx).upload(deb({ name: "bar", version: "1.0", arch: "all" }), {}, E);
      await ctx.req({ method: "POST", path: "/api/v1/keys", headers: { ...E, "content-type": "application/json" }, body: "x".repeat(3001) });
    },
  },
  {
    name: "rate limits",
    config: "rateLimitMax: 5\n",
    async steps(ctx) {
      const { get, json, createKey } = client(ctx);
      const read = await createKey("read", { role: "read" });
      // Refused requests do not consume the budget.
      for (let i = 0; i < 8; i++) await json("POST", "/api/v1/keys", { role: "read" }, { ...read.h, "content-type": "application/json" });
      for (let i = 0; i < 8; i++) await get("/api/v1/info", read.h);
      for (let i = 0; i < 6; i++) await get("/api/v1/whoami");
      await get("/api/v1/keys", read.h);
      for (let i = 0; i < 8; i++) {
        await get("/healthz");
        await get("/metrics", {});
        await get("/apt/default/dists/stable/Release", {});
        await get("/nope");
        await ctx.req({ method: "OPTIONS", path: "/api/v1/info", headers: { origin: "http://localhost", "access-control-request-method": "GET" } });
      }
      // Failed authentication has its own per-address budget.
      for (let i = 0; i < 7; i++) await get("/api/v1/info", { "x-api-key": "bad" });
      await get("/api/v1/info", read.h);
      await get("/api/v1/info", { ...read.h, "x-forwarded-for": "198.51.100.7" });
      for (let i = 0; i < 7; i++) await get("/api/v1/info", { "x-forwarded-for": `10.0.0.${i}` });
      for (let i = 0; i < 7; i++) await get("/api/v1/info", { "x-forwarded-for": "junk, 10.9.9.9" });
      await get("/healthz", {});
    },
  },
  {
    name: "authelia sso",
    config: "ssoSecret: parity-sso-secret\nssoWriteGroups: [ci]\n",
    async steps(ctx) {
      const { get, upload } = client(ctx);
      const sso = (groups, extra = {}) => ({ "x-pository-sso-secret": "parity-sso-secret", "remote-user": "rob", "remote-groups": groups, ...extra });
      for (const h of [
        sso("admins"), sso("dev, ci ,"), sso("dev"), sso(""), sso("admins", { "remote-name": "Rob Example" }),
        sso("admins", { "remote-name": Buffer.from("Jöhn").toString("latin1") }),
        sso("admins", { "remote-user": "  " }), sso("admins", { "x-pository-sso-secret": "no" }), { "remote-user": "rob", "remote-groups": "admins" },
      ]) {
        await get("/api/v1/whoami", h);
        await get("/api/v1/keys", h);
        await get("/api/v1/packages", h);
      }
      await upload(deb({ name: "bar", version: "1.0", arch: "all" }), {}, sso("ci"));
      await upload(deb({ name: "bar", version: "1.0", arch: "all" }), {}, sso("dev"));
      await get("/api/v1/packages", sso("admins"));
    },
  },
  {
    name: "sso default role none",
    config: "ssoSecret: s\nssoDefaultRole: none\nssoAdminGroups: [boss]\n",
    async steps(ctx) {
      const { get } = client(ctx);
      for (const g of ["boss", "admins", "x"]) await get("/api/v1/whoami", { "x-pository-sso-secret": "s", "remote-user": "u", "remote-groups": g });
    },
  },
  {
    name: "sso default role that is not a role name",
    config: "ssoSecret: s\nssoDefaultRole: viewer\n",
    async steps(ctx) {
      const { get } = client(ctx);
      const h = { "x-pository-sso-secret": "s", "remote-user": "u" };
      await get("/api/v1/whoami", h);
      await get("/api/v1/keys", h);
    },
  },
  {
    name: "oidc",
    needs: "github",
    config: "allowedRepos: [default]\noidcOverrides:\n  rsxdalv/mono: [svc-a, svc-b]\n  rsxdalv/bot: ['*']\n  someone/stringly: svc-long-name\noidcAllowedSuffixes: ['', -staging]\nrateLimitMax: 40\n",
    async steps(ctx) {
      const { get, upload } = client(ctx);
      const gh = ctx.github;
      const bearer = (token) => ({ authorization: `Bearer ${token}` });
      const tok = (claims, opts) => bearer(gh.token(claims, opts));
      const pkg = (name, v = "1.0", d) => deb({ name, version: v, description: d });

      await get("/api/v1/whoami", tok());
      await get("/api/v1/info", tok());
      await get("/api/v1/packages", tok());
      for (const [name, claims] of [
        ["oidc-app", {}], ["oidc-app-staging", {}], ["oidc-app-testing", {}], ["other", {}],
        ["oidc-app", { repository_visibility: "public" }], ["oidc-app", { event_name: "pull_request" }],
        ["oidc-app", { repository: "stranger/oidc-app" }], ["svc-a", { repository: "rsxdalv/mono" }], ["svc-c", { repository: "rsxdalv/mono" }],
        ["whatever", { repository: "rsxdalv/bot", repository_visibility: "public" }], ["svc", { repository: "someone/stringly" }],
        ["x", { repository: "rsxdalv" }], ["undefined", { repository: "rsxdalv" }],
      ]) {
        await upload(pkg(name), {}, tok(claims));
      }
      await upload(pkg("oidc-app"), { repo: "nope" }, tok());
      // Overwrite policy by ref.
      await upload(pkg("oidc-app", "1.0", "changed on branch"), {}, tok({ ref: "refs/heads/feature" }));
      await upload(pkg("oidc-app", "1.0", "changed on pr"), {}, tok({ ref: "refs/pull/1/merge" }));
      await upload(pkg("oidc-app"), {}, tok({ ref: "refs/tags/v1" }));
      await upload(pkg("oidc-app", "1.0", "changed on main"), {}, tok({ ref: "refs/heads/main" }));
      await upload(pkg("oidc-app", "1.0", "changed without ref"), {}, tok({ ref: undefined }));

      const now = Math.floor(Date.now() / 1000);
      const other = crypto.generateKeyPairSync("rsa", { modulusLength: 2048 }).privateKey;
      for (const h of [
        tok({ exp: now - 10 }), tok({ nbf: now + 600 }), tok({ exp: "soon" }), tok({ nbf: "soon" }),
        tok({ aud: "other" }), tok({ aud: ["x", "pository"] }), tok({ aud: undefined }), tok({ iss: "https://evil.example.com" }),
        tok({}, { key: other }), tok({}, { signature: "" }), tok({}, { header: { alg: "HS256" } }), tok({}, { header: { alg: "none" } }),
        tok({}, { header: { kid: "nope" } }), tok({}, { header: { kid: undefined } }), tok({}, { header: { typ: undefined } }),
        bearer("abc"), bearer("a.b"), bearer("a.b.c.d"), bearer("e30.e30.e30"), bearer("!!.??.##"), bearer("bnVsbA.e30.e30"),
      ]) {
        await get("/api/v1/whoami", h);
      }
      // Exhaust the JWKS fetch budget with unknown key ids.
      for (let i = 0; i < 12; i++) await get("/api/v1/whoami", tok({}, { header: { kid: "unknown-" + i } }));
      await get("/api/v1/whoami", tok());
      await get("/api/v1/packages");
    },
  },
];

export { sha, fs, path };
