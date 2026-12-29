#!/usr/bin/env node
// Static + local-HTTP checks for the one-page site under site/.
// Node built-ins only, no dependencies, no npm:
//   node scripts/site-check.mjs
// Verifies required content, relative links/assets under /coon/, tab/copy/playground
// progressive-enhancement markers, and that site JavaScript makes no network calls.

import { createServer, request as httpRequest } from "node:http";
import { readFileSync, existsSync, statSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const siteDir = path.join(root, "site");
const htmlPath = path.join(siteDir, "index.html");
const cssPath = path.join(siteDir, "styles.css");
const jsPath = path.join(siteDir, "script.js");

const failures = [];
let passed = 0;

function check(condition, label) {
  if (condition) {
    passed += 1;
  } else {
    failures.push(label);
    console.error(`FAIL: ${label}`);
  }
}

function has(haystack, needle, label) {
  check(haystack.includes(needle), label ?? `contains ${JSON.stringify(needle)}`);
}

for (const file of [htmlPath, cssPath, jsPath]) {
  check(existsSync(file), `missing file: ${path.relative(root, file)}`);
}
if (failures.length > 0) {
  console.error(`site-check: ${passed} passed, ${failures.length} failed`);
  process.exit(1);
}

const html = readFileSync(htmlPath, "utf8");
const htmlNoComments = html.replace(/<!--[\s\S]*?-->/g, "");
const css = readFileSync(cssPath, "utf8");
const js = readFileSync(jsPath, "utf8");

/* ------------------------------------------------------------------ */
/* Document / semantics                                                */
/* ------------------------------------------------------------------ */
check(/^<!doctype html>/i.test(html.trim()), "html starts with <!doctype html>");
has(html, '<html lang="en">', "html lang=en");
has(html, '<meta charset="utf-8">', "meta charset");
has(html, 'name="viewport"', "viewport meta");
check((html.match(/<h1\b/gi) || []).length === 1, "exactly one h1");
check((html.match(/<h2\b/gi) || []).length >= 4, "at least four h2 section headings");
for (const tag of ["header", "nav", "main", "footer", "section", "article", "figure"]) {
  check(new RegExp(`<${tag}\\b`, "i").test(html), `has <${tag}> landmark/region`);
}
has(html, 'href="#main"', "skip link to #main");
has(html, 'id="main"', "main id=main");
has(html, '<link rel="stylesheet" href="styles.css">', "local stylesheet link");
has(html, '<script src="script.js" defer></script>', "local deferred script");
check(!/<script\b[^>]*>\s*[^<\s]/i.test(html), "no inline script bodies");

/* ------------------------------------------------------------------ */
/* Required links and content                                          */
/* ------------------------------------------------------------------ */
const REPO = "https://github.com/ABA-aadarsh/coon";
const README = `${REPO}/blob/main/README.md`;
const RELEASES = `${REPO}/releases`;
const SERVER_README = `${REPO}/blob/main/server/README.md`;
const LICENSE = `${REPO}/blob/main/LICENSE`;
const V120 = `${REPO}/releases/tag/v1.2.0`;

const navMatch = html.match(/<nav class="container nav"[\s\S]*?<\/nav>/i);
check(Boolean(navMatch), "primary nav present");
const navHtml = navMatch ? navMatch[0] : "";
has(navHtml, 'href="https://github.com/ABA-aadarsh/coon"', "nav GitHub link");
has(navHtml, `href="${README}"`, "nav README link");
has(navHtml, `href="${RELEASES}"`, "nav Releases link");
has(navHtml, ">coon<", "nav coon brand");

for (const [href, label] of [
  [README, "README link"],
  [RELEASES, "Releases link"],
  [SERVER_README, "server/README.md link"],
  [LICENSE, "LICENSE link"],
  [V120, "v1.2.0 release tag link"],
  [`${RELEASES}/latest`, "latest release/download link"],
  [`${REPO}/releases/download/v1.2.0/checksums.txt`, "v1.2.0 checksums link"],
  [`${REPO}/blob/main/cli/internal/update/release-key.asc`, "release key link"],
]) {
  has(html, `href="${href}"`, label);
}

const INSTALL_SH = "curl -fsSL https://raw.githubusercontent.com/ABA-aadarsh/coon/main/scripts/install.sh | sh";
const INSTALL_PS1 = "irm https://raw.githubusercontent.com/ABA-aadarsh/coon/main/scripts/install.ps1 | iex";
has(html, INSTALL_SH, "exact Unix install command from README");
has(html, INSTALL_PS1, "exact Windows install command from README");

has(html, "COON_SKIP_GPG=1", "COON_SKIP_GPG=1 visible");
has(html, "not recommended", "COON_SKIP_GPG=1 warned as not recommended");
has(html, "SHA256", "checksum verification note");
has(html, "GPG signature", "GPG verification note");
has(html, "v1.2.0", "current release v1.2.0 shown");

has(html, "What coon is not", "What coon is not heading");
for (const term of [
  "Vault",
  "Infisical",
  "hosted service",
  "general secret store",
  "password manager",
  "authentication provider",
  "web-first",
  "Planned non-goals",
  "CI machine tokens",
  "coon exec",
  "secret rotation",
]) {
  check(new RegExp(term, "i").test(html), `not-box mentions ${JSON.stringify(term)}`);
}
// "What coon is not" sits immediately after the hero section and before Install.
const heroEnd = html.indexOf("</section>", html.indexOf('class="hero"'));
const notStart = html.indexOf('class="not-box"');
const installStart = html.indexOf('id="install"');
check(heroEnd > 0 && notStart > heroEnd && installStart > notStart, "not-box directly after hero, before install");

has(html, "data-video-url", "video placeholder replaceable URL hook");
has(html, "16:9", "video placeholder labelled 16:9");
has(css, "aspect-ratio: 16 / 9", "css aspect-ratio 16 / 9");
has(html, "TUTORIAL VIDEO PLACEHOLDER", "video replacement comment");

/* ------------------------------------------------------------------ */
/* Tabs, copy buttons, placeholders, playground                        */
/* ------------------------------------------------------------------ */
check((html.match(/role="tablist"/g) || []).length === 1, "one role=tablist");
check((html.match(/role="tab"/g) || []).length === 2, "two role=tab buttons");
check((html.match(/role="tabpanel"/g) || []).length === 2, "two role=tabpanel panels");
has(html, 'data-tabs', "tabs root marker");

const tabControls = [...html.matchAll(/role="tab"[^>]*aria-controls="([^"]+)"/g)].map((m) => m[1]);
check(tabControls.length === 2, "both tabs declare aria-controls");
for (const id of tabControls) {
  check(new RegExp(`id="${id}"[^>]*role="tabpanel"`).test(html), `tabpanel #${id} exists with role=tabpanel`);
}
for (const id of tabControls) {
  const panelTag = html.match(new RegExp(`<div[^>]*id="${id}"[^>]*>`));
  check(
    panelTag ? /aria-labelledby="tab-(?:unix|windows)"/.test(panelTag[0]) : false,
    `tabpanel #${id} labelled by its tab`
  );
}
// Without JS both panels are visible (no hidden attribute on panels in raw HTML).
for (const id of ["panel-unix", "panel-windows"]) {
  const tag = html.match(new RegExp(`<div[^>]*id="${id}"[^>]*>`));
  check(Boolean(tag), `panel ${id} markup present`);
  check(tag ? !/\shidden(\s|>|=)/.test(tag[0]) : false, `panel ${id} visible without JS`);
}

const copyTargets = [...html.matchAll(/data-copy-target="([^"]+)"/g)].map((m) => m[1]);
check(copyTargets.length === 2, "two copy buttons (Unix + Windows)");
for (const id of copyTargets) {
  check(new RegExp(`id="${id}"`).test(html), `copy target #${id} exists`);
}
for (const m of html.matchAll(/<button[^>]*data-copy-target="[^"]+"[^>]*>/g)) {
  check(/\shidden(\s|>)/.test(m[0]), "copy button hidden without JS");
}
check((html.match(/class="copy-status"/g) || []).length === 2, "copy status live regions");

has(html, 'data-playground', "playground root marker");
has(html, 'id="playground-output"', "playground output element");
has(html, 'aria-live="polite"', "playground output aria-live");
for (const sample of ["init", "sync", "push", "resolve", "chat"]) {
  has(html, `data-sample="${sample}"`, `playground sample ${sample}`);
}
check((html.match(/data-sample="/g) || []).length >= 4, "playground has selectable sample commands");
check(/mock,?\s+nothing runs/i.test(html), "playground labelled mock, nothing runs");

const placeholders = html.match(/data-image-placeholder/g) || [];
check(placeholders.length === 3, "three feature image placeholders");
has(html, "A server you host", "feature: server you host");
has(html, "Revisions, not silent overwrites", "feature: revision conflicts");
has(html, "Local-only values stay local", "feature: local-only values");
has(html, "IMAGE PLACEHOLDER", "feature image replacement comments");

/* ------------------------------------------------------------------ */
/* Links and path safety for /coon/                                    */
/* ------------------------------------------------------------------ */
const hrefs = [...htmlNoComments.matchAll(/\bhref="([^"]+)"/g)].map((m) => m[1]);
const srcs = [...htmlNoComments.matchAll(/\bsrc="([^"]+)"/g)].map((m) => m[1]);
const ids = new Set([...htmlNoComments.matchAll(/\bid="([^"]+)"/g)].map((m) => m[1]));

for (const href of hrefs) {
  if (href.startsWith("#")) {
    check(ids.has(href.slice(1)), `fragment target exists: ${href}`);
    continue;
  }
  if (/^https:\/\//.test(href)) {
    check(
      href.startsWith(`${REPO}/`) || href === REPO || href.startsWith("https://raw.githubusercontent.com/ABA-aadarsh/coon/"),
      `external link is coon repository: ${href}`
    );
    continue;
  }
  check(!href.startsWith("/"), `no root-absolute href (must work under /coon/): ${href}`);
  check(!href.startsWith("//"), `no protocol-relative href: ${href}`);
  check(!/^[a-z]+:/i.test(href), `no unexpected scheme in href: ${href}`);
  const local = href.split(/[?#]/)[0];
  if (local === "" || local === "./" || local === ".") {
    check(existsSync(htmlPath), `relative directory link resolves to index.html: ${href}`);
  } else {
    const resolved = path.resolve(siteDir, local);
    check(resolved.startsWith(siteDir + path.sep) && existsSync(resolved), `local linked file exists under site/: ${href}`);
  }
}
for (const src of srcs) {
  check(!src.startsWith("/") && !src.startsWith("//"), `src is relative (works under /coon/): ${src}`);
  check(!/^https?:/i.test(src), `no external src asset: ${src}`);
  const resolved = path.resolve(siteDir, src.split(/[?#]/)[0]);
  check(resolved.startsWith(siteDir + path.sep) && existsSync(resolved), `local asset exists under site/: ${src}`);
}
const localAssets = new Set(
  srcs
    .concat(hrefs.filter((h) => !/^https?:/i.test(h) && !h.startsWith("#") && !h.startsWith("/") && !h.startsWith("//")))
    .map((v) => v.split(/[?#]/)[0])
    .filter((v) => v && v !== "./" && v !== ".")
);
check(localAssets.has("styles.css") && localAssets.has("script.js"), "local assets styles.css and script.js referenced");

/* ------------------------------------------------------------------ */
/* No third-party runtime deps / no network in JS                      */
/* ------------------------------------------------------------------ */
check(!/<link\b[^>]*href="(?:https?:)?\/\//i.test(htmlNoComments), "no external <link> asset");
check(!/<img\b[^>]*src="(?:https?:)?\/\//i.test(htmlNoComments), "no external <img> asset");
check(!/<iframe\b/i.test(htmlNoComments), "no live iframe yet (placeholder only)");
check(!/<(?:script|link)\b[^>]*(?:googleapis|gstatic|cloudflare|unpkg|jsdelivr|cdnjs)/i.test(htmlNoComments), "no CDN references");
check(!/@import\b/i.test(css), "css has no @import");
check(!/@font-face\b/i.test(css), "css declares no external fonts");
check(!/url\(\s*['"]?(?:https?:)?\/\//i.test(css), "css has no remote url()");
check(!/https?:\/\//i.test(css), "css has no http(s) URLs at all");
check(/@media\s*\(max-width/i.test(css), "css has responsive media query");

check(!/\b(?:fetch|XMLHttpRequest|WebSocket|EventSource|sendBeacon|importScripts)\b/.test(js), "script.js has no network APIs");
check(!/new\s+(?:WebSocket|XMLHttpRequest|EventSource|Image)\b/.test(js), "script.js constructs no network objects");
check(!/\b(?:innerHTML|outerHTML|insertAdjacentHTML|document\.write|eval\s*\(|new\s+Function)\b/.test(js), "script.js does not inject HTML or eval");
check(/textContent/.test(js), "script.js writes output via textContent");
check(/data-tabs/.test(js) && /aria-selected/.test(js), "script.js wires accessible tabs");
check(/data-copy-target/.test(js) && /clipboard/.test(js), "script.js wires copy buttons");
check(/data-sample/.test(js) && /data-playground/.test(js), "script.js wires playground samples");
check(/https?:\/\//.test(js) === false, "script.js contains no URLs");

/* ------------------------------------------------------------------ */
/* Local HTTP serve under /coon/                                       */
/* ------------------------------------------------------------------ */
const MIME = {
  ".html": "text/html; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
};
const PREFIX = "/coon/";

const server = createServer((req, res) => {
  let pathname;
  try {
    pathname = decodeURIComponent(new URL(req.url, "http://127.0.0.1").pathname);
  } catch {
    res.writeHead(400).end("bad request");
    return;
  }
  if (pathname === "/coon") {
    res.writeHead(301, { Location: "/coon/" }).end();
    return;
  }
  if (!pathname.startsWith(PREFIX)) {
    res.writeHead(404, { "Content-Type": "text/plain" }).end("not found");
    return;
  }
  const rel = pathname.slice(PREFIX.length);
  const target = path.resolve(siteDir, rel === "" ? "index.html" : rel);
  if (!target.startsWith(siteDir + path.sep) || !existsSync(target) || !statSync(target).isFile()) {
    res.writeHead(404, { "Content-Type": "text/plain" }).end("not found");
    return;
  }
  const body = readFileSync(target);
  res.writeHead(200, {
    "Content-Type": MIME[path.extname(target).toLowerCase()] || "application/octet-stream",
    "Content-Length": body.length,
  });
  res.end(body);
});

function request(port, requestPath) {
  return new Promise((resolve, reject) => {
    const req = httpRequest(
      { host: "127.0.0.1", port, path: requestPath, method: "GET" },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks).toString("utf8") }));
      }
    );
    req.on("error", reject);
    req.end();
  });
}

await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
const { port } = server.address();

try {
  const indexRes = await request(port, "/coon/");
  check(indexRes.status === 200, `GET /coon/ -> 200 (got ${indexRes.status})`);
  check(/text\/html/.test(indexRes.headers["content-type"] || ""), "GET /coon/ content-type text/html");
  check(indexRes.body.includes("<h1"), "GET /coon/ returns the page body");

  for (const asset of ["styles.css", "script.js"]) {
    const assetRes = await request(port, `/coon/${asset}`);
    check(assetRes.status === 200, `GET /coon/${asset} -> 200 (got ${assetRes.status})`);
    check(assetRes.body === readFileSync(path.join(siteDir, asset), "utf8"), `GET /coon/${asset} matches disk`);
  }

  const redirect = await request(port, "/coon");
  check(redirect.status === 301 && redirect.headers.location === "/coon/", "GET /coon -> 301 /coon/");

  for (const missing of ["/", "/coon/missing.html", "/coon/../README.md", "/coon/%2e%2e/README.md"]) {
    const res = await request(port, missing);
    check(res.status === 404, `GET ${missing} -> 404 (got ${res.status})`);
  }
} finally {
  await new Promise((resolve) => server.close(resolve));
}

/* ------------------------------------------------------------------ */
if (failures.length > 0) {
  console.error(`site-check: ${passed} passed, ${failures.length} failed`);
  process.exit(1);
}
console.log(`site-check: ${passed} checks passed, 0 failed`);
