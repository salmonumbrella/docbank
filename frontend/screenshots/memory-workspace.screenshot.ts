import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { expect, test } from "@playwright/test";
import type { MemoryWatchPreview, WatchedSourceWait } from "../src/generated/docbank.js";

const screenshots = process.env.DOCBANK_MEMORY_SCREENSHOT_DIR;
test.skip(!screenshots, "Set DOCBANK_MEMORY_SCREENSHOT_DIR for Memory review captures");
const exec = promisify(execFile);
const binary = fileURLToPath(new URL("../../bin/docbank", import.meta.url));
const note = "runbooks/restore.md";

test("reopen a held checkpoint and compare it with the observed runbook", async ({
  page,
  context,
}) => {
  test.setTimeout(240_000);
  const root = await mkdtemp(path.join(await realpath(tmpdir()), "docbank-memory-"));
  const home = path.join(root, "home");
  const vault = path.join(root, "vault");
  const source = path.join(root, "source");
  const env = {
    HOME: home,
    PATH: "/usr/bin:/bin:/usr/sbin:/sbin",
    TMPDIR: path.join(root, "tmp"),
    XDG_CONFIG_HOME: path.join(home, "config"),
    XDG_DATA_HOME: path.join(home, "data"),
    XDG_CACHE_HOME: path.join(home, "cache"),
    XDG_STATE_HOME: path.join(home, "state"),
    XDG_RUNTIME_DIR: path.join(home, "runtime"),
    DOCBANK_HOME: vault,
    DOCBANK_CONFIG_HOME: path.join(home, "providers"),
    DOCBANK_TELEMETRY_ENABLED: "0",
  };
  async function run(...args: string[]) {
    try {
      const { stdout } = await exec(binary, args, { cwd: root, env, timeout: 60_000 });
      return stdout.trim();
    } catch (cause) {
      // execFile errors can carry stdout, including the launch fragment.
      if (args[0] === "web") throw new Error("Could not launch the synthetic web session");
      throw cause;
    }
  }
  async function stop() {
    await run("daemon", "stop");
    const status = JSON.parse(await run("daemon", "status", "--json")) as { running: boolean };
    expect(status.running).toBe(false);
  }
  async function configure(memory: string) {
    const config = [
      "[[watch]]",
      'name = "notes"',
      'scan_interval = "3s"',
      "source = " + JSON.stringify(source),
      'destination = "/notes"',
      "memory = " + JSON.stringify(memory),
      "",
    ].join("\n");
    await writeFile(path.join(vault, "config.toml"), config, { mode: 0o600 });
  }
  async function checkpoint(text: string) {
    // Truncate in place so B keeps A's file identity.
    await writeFile(path.join(source, note), text, { mode: 0o600 });
    const digest = createHash("sha256").update(text).digest("hex");
    const result = JSON.parse(
      await run("watch", "wait", "notes", note, "--sha256", digest, "--timeout", "30s", "--json"),
    ) as WatchedSourceWait;
    expect(result).toMatchObject({
      outcome: "accepted",
      path: note,
      sha256: digest,
      size: Buffer.byteLength(text),
    });
    return result;
  }
  let started = false;
  try {
    for (const dir of [
      home,
      vault,
      env.TMPDIR,
      env.XDG_RUNTIME_DIR,
      env.DOCBANK_CONFIG_HOME,
      path.join(source, "runbooks"),
    ]) {
      await mkdir(dir, { recursive: true, mode: 0o700 });
    }
    await mkdir(screenshots!, { recursive: true });
    await configure("preview");
    started = true;
    const preview = JSON.parse(
      await run("watch", "preview", "notes", "--json"),
    ) as MemoryWatchPreview;
    expect(preview.activation).toMatch(/^[0-9a-f-]{36}:[0-9a-f]{64}$/);
    await stop();
    await configure(preview.activation);
    const a = await checkpoint("Restore A");

    // Keep the credential out of Playwright navigation logs. Reapply it on
    // full reload, as the app deliberately stores no session in the browser.
    const session = await run("web", "--no-browser");
    if (!URL.canParse(session)) throw new Error("Invalid synthetic web session");
    const launch = new URL(session);
    await page.addInitScript(
      ({ origin, credentials }) => {
        if (window.top !== window || location.origin !== origin) return;
        // Exercise the manual fallback without touching either system clipboard API.
        Object.defineProperty(navigator, "clipboard", { value: undefined });
        Object.defineProperty(document, "execCommand", { value: () => false });
        const hash = new URLSearchParams(location.hash.slice(1));
        new URLSearchParams(credentials).forEach((value, key) => hash.set(key, value));
        history.replaceState(null, "", "#" + hash);
      },
      { origin: launch.origin, credentials: launch.hash.slice(1) },
    );
    // Use the selectable reference so the test never touches the system clipboard.
    await context.grantPermissions([], { origin: launch.origin });
    await page.goto(launch.origin);
    const button = (name: string) => page.getByRole("button", { name, exact: true });
    const text = (value: string) => page.getByText(value, { exact: true });
    await button("Photos").focus();
    await page.keyboard.press("Tab");
    await expect(button("Memory")).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(button("Memory")).toHaveAttribute("aria-current", "page");
    await button("History").click();
    await page.getByRole("textbox", { name: "Former path" }).fill(note);
    await button("Search history").click();
    await button("Open checkpoint " + a.observed_at).click();
    await expect(text("Restore A")).toBeVisible();
    await expect(page.getByRole("heading", { name: note })).toBeFocused();
    await page.getByLabel("Reason", { exact: true }).fill("Restore drill");
    await button("Place hold").click();
    await expect(text("Held")).toBeVisible();
    await button("Copy reference").click();
    const [url, receipt] = (await page.getByLabel("Exact reference").inputValue()).split("\n");
    expect(JSON.parse(receipt!) as unknown).toMatchObject({
      content_version_id: a.content_version_id,
      observed_at: a.observed_at,
      sha256: a.sha256,
    });
    const reference = new URL(url!);
    expect(reference.origin).toBe(launch.origin);
    expect(reference.pathname).toBe("/memory");
    expect(reference.search).toBe("");
    expect(reference.hash).not.toContain("web_");
    expect(new URLSearchParams(reference.hash.slice(1)).get("id")).toBe(a.content_version_id);

    const b = await checkpoint("Restore B");
    expect(b.lineage_id).toBe(a.lineage_id);
    expect(b.content_version_id).not.toBe(a.content_version_id);
    // Checkpoint confirms a single file. Current requires a completed inventory.
    await expect
      .poll(
        async () => {
          try {
            const result = await run("memory", "list", "--collection", b.collection_id!, "--json");
            return result.includes(b.content_version_id!);
          } catch {
            return false;
          }
        },
        { timeout: 30_000 },
      )
      .toBe(true);
    await button("Show current").click();
    await expect(text("Current · observed")).toBeVisible();
    await expect(text("Restore B")).toBeVisible();
    await expect(text(b.content_version_id!)).toBeVisible();
    await page.goto(reference.href);
    await page.reload();
    await expect(text("Exact version")).toBeVisible();
    await expect(text("Restore A")).toBeVisible();
    await expect(text("Held")).toBeVisible();
    await button("Compare with current").click();
    const diff = page.getByRole("region", { name: "Differences" });
    await expect(diff.getByText("Removed", { exact: true })).toBeVisible();
    await expect(diff.getByText("Added", { exact: true })).toBeVisible();
    await expect(diff.getByText("Restore A", { exact: true })).toBeVisible();
    await expect(diff.getByText("Restore B", { exact: true })).toBeVisible();
    for (const [file, width, height] of [
      ["comparison.png", 1440, 960],
      ["narrow.png", 390, 844],
    ] as const) {
      await page.setViewportSize({ width, height });
      await diff.scrollIntoViewIfNeeded();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      expect(
        await page
          .getByRole("main", { name: "Memory" })
          .evaluate((el) => el.scrollWidth <= el.clientWidth),
      ).toBe(true);
      await page.screenshot({
        path: path.join(screenshots!, file),
        animations: "disabled",
        scale: "css",
      });
    }
  } finally {
    try {
      if (started) await stop();
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  }
});
