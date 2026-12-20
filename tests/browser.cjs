// Run only against an isolated test instance. The fixture site names are overwritten.
const { chromium } = require("playwright");
const assert = require("node:assert/strict");
const { execFileSync } = require("node:child_process");
const env = process.env;
const base = env.BASE_URL;
const archive = (title, size = 1) =>
  execFileSync("python3", [
    "-c",
    `
import zipfile,io,sys
b=io.BytesIO()
with zipfile.ZipFile(b,'w',zipfile.ZIP_DEFLATED) as z:
 z.writestr('index.html','<h1>'+sys.argv[1]+'</h1><script src="/app.js"></script>')
 z.writestr('app.js','document.title="Published"'+' '*int(sys.argv[2]))
sys.stdout.buffer.write(b.getvalue())
`,
    title,
    String(size),
  ]);
(async () => {
  const browser = await chromium.launch({
    executablePath: env.CHROME,
    args: env.DEX_MAP
      ? ["--host-resolver-rules=" + env.DEX_MAP, "--no-proxy-server"]
      : [],
  });
  try {
    const context = await browser.newContext({
      viewport: { width: 1360, height: 890 },
    });
    const page = await context.newPage();
    page.setDefaultTimeout(6500);
    const errors = [];
    page.on("pageerror", (err) => errors.push(err.message));
    const shot = async (name) => {
      if (env.SCREENSHOTS)
        await page.screenshot({
          path: "docs/" + name + ".png",
          fullPage: true,
        });
    };
    const put = async (name, ttl, size) => {
      const res = await context.request.put(
        base + "/api/sites/" + name + "?ttl=" + ttl,
        {
          headers: { Authorization: "Bearer " + env.API_TOKEN },
          data: archive(name, size),
        },
      );
      assert.equal(res.status(), 200, await res.text());
    };
    await page.goto(base);
    if (env.TEST_FOOTER) {
      await page.waitForSelector("footer[data-aobako-footer] a");
    }
    await shot("login");
    if (env.DEX_MAP) {
      await page.click('[href="/auth/oidc"]');
      await page.fill("input[name=login]", "preview@example.com");
      await page.fill("input[name=password]", env.TEST_PASSWORD);
      await page.click("button[type=submit]");
      await page.waitForURL(base + "/");
    } else {
      await page.fill("input[name=user]", "admin");
      await page.fill("input[name=password]", env.TEST_PASSWORD);
      await page.click("button.primary");
    }
    await page.waitForSelector("#new");
    for (const args of [
      ["design-system", "0", 1952300],
      ["docs-refresh", "720h", 127000],
      ["checkout-pr-128", "18h", 734000],
      ["landing-page", "168h", 2300000],
    ])
      await put(...args);
    await page.reload();
    await page.waitForSelector("article");
    await shot("dashboard");
    await page.fill("input[type=search]", "checkout");
    assert.equal(await page.locator("article").count(), 1);
    await page.fill("input[type=search]", "");
    await page.click("#new");
    await page.fill("[name=slug]", "new-feature");
    await page.fill("#publish [name=displayName]", "Über uns & Team");
    const publish = async (title) => {
      await page.setInputFiles("[name=archive]", {
        name: "dist.zip",
        mimeType: "application/zip",
        buffer: archive(title),
      });
      if (title === "First") await shot("publish");
      await page.click("#publish .primary");
      await page.waitForSelector("#upload", { state: "hidden" });
    };
    await publish("First");
    const row = page.locator("article").filter({ hasText: "new-feature" });
    assert.equal(await row.locator("a").textContent(), "Über uns & Team");
    for (const query of ["ÜBER UNS", "new-feature"]) {
      await page.fill("input[type=search]", query);
      assert.equal(await page.locator("article").count(), 1);
    }
    await page.fill("input[type=search]", "");
    const rename = async (value) => {
      await row.locator(".rename").click();
      await page.fill("#rename input", value);
      await page.click("#rename .primary");
      await row
        .locator("a")
        .filter({ hasText: value || "new-feature" })
        .waitFor();
    };
    await rename("Team <Beta>");
    for (const [ttl, label] of [
      ["0", "Never"],
      ["24h", /In (23h|1d)/],
    ]) {
      await row.locator(".expiry").click();
      await page.selectOption("#expiry-editor select", ttl);
      await page.click("#expiry-editor .primary");
      await row.locator(".expiry").filter({ hasText: label }).waitFor();
    }
    const link = row.locator("a");
    const url = await link.getAttribute("href");
    const preview = await context.newPage();
    await preview.goto(url);
    assert.equal(await preview.title(), "Published");
    assert.equal(await preview.textContent("h1"), "First");
    if (env.TEST_FOOTER) {
      const links = preview.locator("footer[data-aobako-footer] a");
      assert.equal(await links.count(), 2);
      await row.locator('[title="Edit footer"]').click();
      await page.fill(
        "#footer-editor textarea",
        "[Custom](https://example.org/about)",
      );
      await page.click("#footer-editor .primary");
      await page.waitForSelector("#footer-editor", { state: "hidden" });
      await preview.reload();
      assert.equal(await links.first().textContent(), "Custom");
    }
    await row.locator("[title=Replace]").click();
    assert.equal(await page.locator("#new-display-name").isVisible(), false);
    await publish("Second");
    await page.reload();
    assert.equal(await row.locator("a").textContent(), "Team <Beta>");
    await rename("");
    assert.equal(await row.locator("a").getAttribute("href"), url);
    await preview.reload();
    assert.equal(await preview.textContent("h1"), "Second");
    if (env.TEST_FOOTER) {
      const links = preview.locator("footer[data-aobako-footer] a");
      assert.equal(await links.first().textContent(), "Custom");
      await row.locator('[title="Edit footer"]').click();
      await page.click("#inherit");
      await page.click("#footer-editor .primary");
      await page.waitForSelector("#footer-editor", { state: "hidden" });
      await preview.reload();
      assert.equal(await links.count(), 2);
    }
    await page.setViewportSize({ width: 390, height: 844 });
    assert(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    );
    await row.locator("[title=Delete]").click();
    await page.click(".danger");
    await row.waitFor({ state: "detached" });
    assert.equal((await preview.reload()).status(), 404);
    await page.setViewportSize({ width: 1360, height: 950 });
    await page.click("#team");
    await page.fill("#create input", "Studio");
    await page.click("#create .primary");
    await page.waitForSelector('h1:text("Studio")');
    await page.click("#manage");
    await page.fill('[data-action="add"] input', "local:alex");
    await page.click('[data-action="add"] button');
    await page.waitForSelector("#people button");
    await page.fill('[data-action="issue"] input', "PR automation");
    await page.click('[data-action="issue"] button');
    await page.waitForSelector("#keys button");
    assert((await page.inputValue("#secret input")).startsWith("ab_"));
    await page.click("#settings .cancel");
    await page.click("#manage");
    await shot("team");
    await page.click("#keys button");
    await page.waitForSelector("#keys button", { state: "detached" });
    await page.click("#settings .cancel");
    const teamID = await page.inputValue("#workspace");
    await page.selectOption("#workspace", { index: 0 });
    const moving = page.locator("article").filter({ hasText: "docs-refresh" });
    const original = await moving.locator("a").getAttribute("href");
    await page.setViewportSize({ width: 390, height: 844 });
    for (const target of [teamID, await page.inputValue("#workspace")]) {
      const previous = await moving.locator("a").getAttribute("href");
      await moving.locator('[title="Move to workspace"]').click();
      await page.selectOption("#move select", target);
      const next = (await page.textContent("#move-url")).replace(
        "New link: ",
        "",
      );
      await page.click("#move .primary");
      await page.waitForSelector("#move", { state: "hidden" });
      await moving.locator("a").waitFor();
      assert.equal(await moving.locator("a").getAttribute("href"), next);
      assert.equal((await preview.goto(previous)).status(), 404);
      assert.equal((await preview.goto(next)).status(), 200);
      assert.equal(await preview.textContent("h1"), "docs-refresh");
    }
    assert.equal(await moving.locator("a").getAttribute("href"), original);
    await page.click(".plain");
    await page.waitForSelector("input[name=user]");
    assert.equal(
      (await context.request.get(base + "/api/sites")).status(),
      401,
    );
    assert.deepEqual(errors, []);
    console.log("PASS", base, env.DEX_MAP ? "OIDC" : "local");
  } finally {
    await browser.close();
  }
})().catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
