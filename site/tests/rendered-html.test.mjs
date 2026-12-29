import assert from "node:assert/strict";
import { access, readFile } from "node:fs/promises";
import test from "node:test";

const worker = process.env.TEST_WORKER === "1";
const prefix = process.env.NEXT_PUBLIC_BASE_PATH ?? "";
const output = (path) => new URL(`../out/${path}`, import.meta.url);

async function render() {
  if (!worker) return readFile(output("index.html"), "utf8");
  const workerUrl = new URL("../dist/server/index.js", import.meta.url);
  workerUrl.searchParams.set("test", `${process.pid}-${Date.now()}`);
  const { default: handler } = await import(workerUrl.href);
  const response = await handler.fetch(
    new Request("http://localhost/", { headers: { accept: "text/html" } }),
    { ASSETS: { fetch: async () => new Response("Not found", { status: 404 }) } },
    { waitUntil() {}, passThroughOnException() {} },
  );
  assert.equal(response.status, 200);
  assert.match(response.headers.get("content-type") ?? "", /^text\/html\b/i);
  return response.text();
}

test("renders the lalmax-nvr product site", async () => {
  const html = await render();
  assert.match(html, /<title>lalmax-nvr · 开源跨平台网络视频录像机（NVR）<\/title>/i);
  assert.match(html, /接入摄像头/);
  assert.match(html, /直播与录像共用一路流/);
  assert.ok(html.includes(`href="${prefix}/architecture.html"`));
  assert.ok(html.includes(`src="${prefix}/architecture.svg"`));
  assert.ok(html.includes(`href="${prefix}/docs/"`));
  assert.ok(html.includes('href="https://github.com/lalmax-pro/lalmax-nvr/wiki/Project-Structure"'));
  assert.match(html, /JT1078/);
  assert.match(html, /Home Assistant 与集成/);
  assert.match(html, /docker compose up -d/);
  assert.match(html, /\.\/lalmax-nvr -config config\/lalmax-nvr\.yaml/);
  assert.match(html, /https:\/\/github\.com\/lalmax-pro\/lalmax-nvr\/wiki/);
  assert.match(html, /og\.png/);
  assert.doesNotMatch(html, /&lt;100ms|零依赖|全协议设备接入|\.\/lalmax-nvr -c config\.yaml/);
  assert.doesNotMatch(html, /codex-preview|Your site is taking shape|Building your site/i);
});

test("ships finished metadata and social assets", async () => {
  const [layout, page] = await Promise.all([
    readFile(new URL("../app/layout.tsx", import.meta.url), "utf8"),
    readFile(new URL("../app/page.tsx", import.meta.url), "utf8"),
  ]);
  assert.match(layout, /openGraph/);
  assert.match(layout, /og\.png/);
  assert.doesNotMatch(layout, /codex-preview|_sites-preview/);
  assert.match(page, /跨平台部署/);
  await access(new URL("../public/og.png", import.meta.url));
  await access(new URL("../public/logo.png", import.meta.url));
});

test("publishes the diagrams and API reference", { skip: worker }, async () => {
  for (const file of ["architecture.html", "architecture.en.html", "docs/index.html", "dashboard.jpg", "og.png"]) {
    await access(output(file));
  }
  for (const [file, source] of [
    ["architecture.svg", "../../docs/images/architecture.svg"],
    ["openapi.yaml", "../../internal/docsportal/openapi.yaml"],
  ]) {
    assert.deepEqual(await readFile(output(file)), await readFile(new URL(source, import.meta.url)));
  }
});

test("publishes both policies under the configured base path", { skip: worker }, async () => {
  const home = await render();
  for (const [route, title, other] of [["terms", "用户协议", "privacy"], ["privacy", "隐私政策", "terms"]]) {
    assert.ok(home.includes(`href="${prefix}/${route}/"`));
    const page = await readFile(output(`${route}/index.html`), "utf8");
    assert.ok(page.includes(`<h1>${title}</h1>`));
    assert.ok(page.includes(`href="${prefix}/${other}/"`));
    assert.ok(page.includes(`href="${prefix}/"`));
    assert.match(page, /mailto:zkevindev@gmail\.com/);
    assert.doesNotMatch(page, /送审草稿|尚未生效|拟免费/);
    for (const [, id] of page.matchAll(/href="#([^"]+)"/g)) {
      assert.ok(page.includes(`id="${id}"`));
    }
  }
});
