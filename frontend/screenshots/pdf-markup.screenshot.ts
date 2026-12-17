import { fixedTempDir, expect, test as base, type Locator, type Page } from "./fixed-inputs";
import { numberedPDF } from "./pdf-fixture";
import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { promisify } from "node:util";
import { fileURLToPath } from "node:url";

const run = promisify(execFile);
const repository = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const binary =
  process.env.DOCBANK_SCREENSHOT_BINARY ??
  path.join(repository, "bin", process.platform === "win32" ? "docbank.exe" : "docbank");
const output = process.env.DOCBANK_PDF_MARKUP_PROOF_DIR;
base.skip(!output, "DOCBANK_PDF_MARKUP_PROOF_DIR enables the PDF markup proof");

// A one-page registration form with a fillable Name field, selectable text,
// a free-text area and a box for initials. `signature` adds a blank signature
// field, which must force a new file.
function registrationPDF(signature = false): string {
  const content =
    [
      "0.08 0.32 0.30 rg 36 443 288 3 re f",
      "BT /Helv 9 Tf 36 425 Td (HARBOR FIELD STATION    /    VOLUNTEERS) Tj ET",
      "0.08 0.14 0.2 rg BT /Helv 20 Tf 36 389 Td (Shore survey registration) Tj ET",
      "BT /Helv 11 Tf 36 360 Td (Full name) Tj ET",
      "0.4 0.5 0.5 RG 36 322 288 30 re S",
      "BT /Helv 13 Tf 36 287 Td (Saturday, 18 July) Tj ET",
      "BT /Helv 11 Tf 36 266 Td (Meet at the west pier at 8 am.) Tj ET",
      "BT /Helv 11 Tf 36 249 Td (Bring sturdy shoes and a water bottle.) Tj ET",
      "BT /Helv 11 Tf 36 207 Td (Equipment requests) Tj ET",
      "36 154 288 44 re S",
      "BT /Helv 11 Tf 36 124 Td (Team leader initials) Tj ET",
      "36 68 288 46 re S",
    ].join("\n") + "\n";
  const fields = signature ? "4 0 R 7 0 R" : "4 0 R";
  const objects = [
    `<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [${fields}] /NeedAppearances true /DA (/Helv 12 Tf 0 g) /DR << /Font << /Helv 5 0 R >> >> >> >>`,
    "<< /Type /Pages /Count 1 /Kids [3 0 R] >>",
    `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 360 480] /Annots [${fields}] /Resources << /Font << /Helv 5 0 R >> >> /Contents 6 0 R >>`,
    "<< /Type /Annot /Subtype /Widget /FT /Tx /T (Name) /Rect [37 323 323 351] /P 3 0 R /V () /F 4 >>",
    "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
    `<< /Length ${content.length} >>\nstream\n${content}endstream`,
    ...(signature
      ? [
          "<< /Type /Annot /Subtype /Widget /FT /Sig /T (Signature) /Rect [200 20 323 50] /P 3 0 R /F 4 >>",
        ]
      : []),
  ];
  return numberedPDF(objects);
}

interface Vault {
  url: string;
  workspace: string;
  docbank: (...args: string[]) => Promise<string>;
  // The current version's bytes, fetched through the verified CLI.
  head: (ref: string) => Promise<Buffer>;
  version: (id: string) => Promise<Buffer>;
  versions: (ref: string) => Promise<{ id: string; blob_hash: string; size: number }[]>;
}

const test = base.extend<{ vault: Vault }>({
  vault: async ({ page }, use) => {
    const workspace = await fixedTempDir(path.join(tmpdir(), "docbank-markup-"));
    const docbank = async (...args: string[]) =>
      (
        await run(binary, args, {
          cwd: repository,
          env: { ...process.env, DOCBANK_HOME: path.join(workspace, "vault") },
          timeout: 60_000,
        })
      ).stdout.trim();
    try {
      await mkdir(output!, { recursive: true });
      for (const [name, content] of [
        ["Registration.pdf", registrationPDF()],
        ["Signed form.pdf", registrationPDF(true)],
        ["Conflict.pdf", registrationPDF()],
      ] as const) {
        const file = path.join(workspace, name);
        await writeFile(file, content);
        await docbank("add", file, "--dest", "/");
      }
      const bytes = async (...args: string[]) =>
        (
          await run(binary, args, {
            cwd: repository,
            env: { ...process.env, DOCBANK_HOME: path.join(workspace, "vault") },
            encoding: "buffer",
            maxBuffer: 64 * 1024 * 1024,
            timeout: 60_000,
          })
        ).stdout;
      const versions = async (ref: string) =>
        (
          JSON.parse(await docbank("document", "versions", "list", ref, "--json")) as {
            items: { id: string; blob_hash: string; size: number }[];
          }
        ).items;
      await use({
        url: await docbank("web", "--no-browser"),
        workspace,
        docbank,
        head: (ref) => bytes("document", "cat", ref),
        version: (id) => bytes("document", "versions", "cat", id),
        versions,
      });
    } finally {
      await page.goto("about:blank");
      await docbank("daemon", "stop");
      await rm(workspace, { recursive: true, force: true });
    }
  },
});

async function openEditor(page: Page, name: string) {
  await page
    .getByRole("row")
    .filter({ has: page.getByRole("cell", { name, exact: true }) })
    .dblclick();
  const reader = page.getByRole("dialog", { name: `Read ${name}` });
  await expect(reader.locator("embedpdf-container img").first()).toBeVisible();
  await reader.getByRole("button", { name: "Fill or mark up" }).click();
  const editor = page.getByRole("dialog", { name: `Edit ${name}` });
  await expect(editor.locator("embedpdf-container img").first()).toBeVisible();
  return editor;
}

const sha256 = (bytes: Buffer | string) => createHash("sha256").update(bytes).digest("hex");

// A point on the form page, in PDF points (origin bottom left, 360 by 480).
async function pagePoint(editor: Locator) {
  // Opening a toolbar row resizes the page, so wait for it to hold still.
  const image = editor.locator("embedpdf-container img").first();
  let previous = "";
  let stable = 0;
  await expect
    .poll(async () => {
      const current = JSON.stringify(await image.boundingBox());
      stable = current !== "null" && current === previous ? stable + 1 : 0;
      previous = current;
      return stable;
    })
    .toBeGreaterThanOrEqual(3);
  const box = await image.boundingBox();
  expect(box).not.toBeNull();
  return (x: number, y: number) => ({
    x: box!.x + (x / 360) * box!.width,
    y: box!.y + ((480 - y) / 480) * box!.height,
  });
}

const narrow = (page: Page) => (page.viewportSize()?.width ?? 1440) <= 760;

// Pointer drags on a wide window, real touch events on a narrow one: a touch
// that draws instead of panning is part of what this proves.
async function drag(page: Page, editor: Locator, points: [number, number][], touch = narrow(page)) {
  const at = await pagePoint(editor);
  const [first, ...rest] = points.map(([x, y]) => at(x, y));
  if (touch) {
    const cdp = await page.context().newCDPSession(page);
    const send = (
      type: "touchStart" | "touchMove" | "touchEnd",
      point?: { x: number; y: number },
    ) =>
      cdp.send("Input.dispatchTouchEvent", {
        type,
        touchPoints: point ? [{ x: point.x, y: point.y }] : [],
      });
    await send("touchStart", first);
    for (const point of rest) await send("touchMove", point);
    await send("touchEnd");
    await cdp.detach();
    return;
  }
  await page.mouse.move(first.x, first.y);
  await page.mouse.down();
  for (const point of rest) await page.mouse.move(point.x, point.y, { steps: 6 });
  await page.mouse.up();
}

async function tool(page: Page, editor: Locator, name: string) {
  const button = (label: string) => editor.getByRole("button", { name: label, exact: true });
  if (!narrow(page)) await button("Annotate").click();
  else if ((await button("More Tools").count()) === 0) {
    // A narrow toolbar picks its mode from a menu and folds most tools away.
    await button("View").click();
    await page.getByText("Annotate", { exact: true }).filter({ visible: true }).last().click();
  }
  if ((await button(name).count()) === 0) {
    // Folded tools open in a sheet outside the viewer.
    await button("More Tools").click();
    await editor
      .getByText(name, { exact: true })
      .filter({ visible: true })
      .last()
      // The sheet only reacts to a real touch.
      .tap();
    return;
  }
  await button(name).click();
}

// Fills the Name field and adds one highlight, one text box and one ink mark.
async function markUp(page: Page, editor: Locator, name: string) {
  const field = editor.getByRole("textbox", { name: "Name", exact: true });
  await field.fill(name);
  await field.press("Tab");
  await expect(editor.getByText("Unsaved changes", { exact: true })).toBeVisible();
  await tool(page, editor, "Highlight");
  // Selecting text is a pointer gesture even on a phone.
  await drag(
    page,
    editor,
    [
      [38, 269],
      [168, 269],
    ],
    false,
  );
  const ink = async () => {
    await tool(page, editor, "Ink");
    await drag(page, editor, [
      [60, 104],
      [80, 78],
      [100, 106],
      [120, 80],
      [150, 104],
      [190, 84],
    ]);
  };
  const text = async () => {
    await tool(page, editor, "Text");
    await drag(page, editor, [
      [44, 192],
      [310, 160],
    ]);
    await expect(editor.locator('[contenteditable="true"]')).toBeFocused();
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type("2 kayaks, 4 life vests");
  };
  if (narrow(page)) {
    // Ink becomes a mark a moment after the pen lifts. Switching tools straight
    // away must not lose it.
    await ink();
    await expect(editor.getByRole("button", { name: "Delete selected annotation" })).toBeVisible();
    const empty = (await pagePoint(editor))(300, 30);
    await page.mouse.click(empty.x, empty.y);
    await expect(editor.getByRole("button", { name: "Delete selected annotation" })).toBeHidden();
    await text();
    // Leave the text box: back to the pointer where there is a button for it.
    await editor.getByText("Unsaved changes", { exact: true }).click();
    return;
  }
  await text();
  await editor.getByRole("button", { name: "Toggle Pointer Mode", exact: true }).click();
  // A box that is still selected spends the next stroke on being deselected, so
  // click the empty page with the pointer first. Ink is then the last mark, drawn
  // right before Save version, which waits for the pen to settle.
  const at = await pagePoint(editor);
  const empty = at(300, 30);
  await page.mouse.click(empty.x, empty.y);
  await expect(editor.getByRole("button", { name: "Delete selected annotation" })).toBeHidden();
  await ink();
}

const reopenStamp = /\/Subtype\s*\/(Highlight|Ink|FreeText)/g;

// The bytes appended to `original`, which must begin with every one of its bytes.
function appended(original: Buffer, saved: Buffer): string {
  expect(saved.length).toBeGreaterThan(original.length);
  expect(saved.subarray(0, original.length).equals(original)).toBe(true);
  return saved.subarray(original.length).toString("latin1");
}

function watch(page: Page) {
  const problems: string[] = [];
  page.on("pageerror", (error) => problems.push(error.message));
  page.on("response", (response) => {
    if (response.status() >= 400)
      problems.push(
        `${response.status()} ${response.request().method()} ${new URL(response.url()).pathname}`,
      );
  });
  return problems;
}

test("fills a form and marks up a PDF as a new incremental version", async ({ page, vault }) => {
  page.setDefaultTimeout(20_000);
  const problems = watch(page);
  const original = Buffer.from(registrationPDF(), "latin1");
  await page.goto(vault.url);
  const editor = await openEditor(page, "Registration.pdf");
  await expect(editor.getByText("No changes", { exact: true })).toBeVisible();
  await expect(editor.getByRole("button", { name: "Save version" })).toBeDisabled();
  await page.screenshot({ path: path.join(output!, "markup-clean-dark.png") });
  await markUp(page, editor, "Sam Harbor");
  await page.screenshot({ path: path.join(output!, "markup-edited-dark.png") });
  await editor.getByRole("button", { name: "Save version" }).click();
  await expect(page.getByText("Saved a new version of Registration.pdf")).toBeVisible();
  // The reader reopens on the new head, verified.
  const reader = page.getByRole("dialog", { name: "Read Registration.pdf" });
  await expect(reader.locator("embedpdf-container img").first()).toBeVisible();

  const [head, first] = (await vault.versions("/Registration.pdf")) as {
    id: string;
    blob_hash: string;
  }[];
  expect(first.blob_hash).toBe(sha256(original));
  expect((await vault.version(first.id)).equals(original)).toBe(true);
  const saved = await vault.head("/Registration.pdf");
  expect(head.blob_hash).toBe(sha256(saved));
  const added = appended(original, saved);
  expect([...new Set([...added.matchAll(reopenStamp)].map((m) => m[1]))].sort()).toEqual([
    "FreeText",
    "Highlight",
    "Ink",
  ]);
  expect(added).toContain("2 kayaks, 4 life vests");
  await page.screenshot({ path: path.join(output!, "markup-saved-dark.png") });

  // After a reload the saved version opens with the same field value and marks.
  await page.goto("about:blank");
  await page.goto(await vault.docbank("web", "--no-browser"));
  const again = await openEditor(page, "Registration.pdf");
  await expect(again.getByRole("textbox", { name: "Name", exact: true })).toHaveValue("Sam Harbor");
  await expect(again.getByText("No changes", { exact: true })).toBeVisible();
  await page.emulateMedia({ colorScheme: "light" });
  await page.screenshot({ path: path.join(output!, "markup-reopened-light.png") });
  expect(problems).toEqual([]);
});

async function saveCopy(page: Page, editor: Locator, expectedName: string, folder = "/") {
  const dialog = page.getByRole("dialog", { name: "Save as new file" });
  await expect(dialog.getByRole("textbox", { name: "File name" })).toHaveValue(expectedName);
  await expect(dialog.getByText(`Saves in ${folder}.`, { exact: false })).toBeVisible();
  await dialog.getByRole("button", { name: "Save new file" }).click();
  await expect(dialog).toBeHidden();
  await expect(editor.getByText(`Saved as ${expectedName}`)).toBeVisible();
}

test("saves a PDF with a signature field only as a new file", async ({ page, vault }) => {
  page.setDefaultTimeout(20_000);
  const original = Buffer.from(registrationPDF(true), "latin1");
  await page.goto(vault.url);
  const editor = await openEditor(page, "Signed form.pdf");
  const field = editor.getByRole("textbox", { name: "Name", exact: true });
  await field.fill("Sam Harbor");
  await field.press("Tab");
  // Closing with unsaved edits asks first.
  await editor.getByRole("button", { name: "Done" }).click();
  const discard = page.getByRole("dialog", { name: "Discard edits?" });
  await expect(discard).toBeVisible();
  await discard.getByRole("button", { name: "Keep editing" }).click();
  await expect(discard).toBeHidden();
  await editor.getByRole("button", { name: "Save version" }).click();
  await expect(
    editor.getByText("This PDF has, or may have, signature fields.", { exact: false }),
  ).toBeVisible();
  await expect(editor.getByRole("button", { name: "Save version" })).toHaveCount(0);
  await expect(editor.getByRole("button", { name: "Save as new file" })).toBeEnabled();
  await page.mouse.move(5, 5);
  await page.screenshot({ path: path.join(output!, "markup-signature-dark.png") });
  await editor.getByRole("button", { name: "Save as new file" }).click();
  await saveCopy(page, editor, "Signed form (filled).pdf");
  await page.screenshot({ path: path.join(output!, "markup-copy-saved-dark.png") });

  // The original is untouched and the copy starts with its exact bytes.
  expect(await vault.versions("/Signed form.pdf")).toHaveLength(1);
  expect((await vault.head("/Signed form.pdf")).equals(original)).toBe(true);
  const copy = await vault.head("/Signed form (filled).pdf");
  expect(appended(original, copy)).toContain("Sam Harbor");
  // The reader stays on the original, still editable.
  await expect(editor.getByText(/Saved as Signed form \(filled\)\.pdf/)).toBeVisible();
});

test("never overwrites a file that changed while it was being edited", async ({ page, vault }) => {
  page.setDefaultTimeout(20_000);
  const original = Buffer.from(registrationPDF(), "latin1");
  const changed = Buffer.from(registrationPDF().replace("Shore survey", "Shore Survey"), "latin1");
  await page.goto(vault.url);
  const editor = await openEditor(page, "Conflict.pdf");
  const field = editor.getByRole("textbox", { name: "Name", exact: true });
  await field.fill("Sam Harbor");
  await field.press("Tab");
  const replacement = path.join(vault.workspace, "changed.pdf");
  await writeFile(replacement, changed);
  await vault.docbank("document", "put", replacement, "/Conflict.pdf");
  await editor.getByRole("button", { name: "Save version" }).click();
  const conflict = page.getByRole("dialog", { name: "This file changed" });
  await expect(
    conflict.getByText("This file changed since you opened it. Your edits weren't saved."),
  ).toBeVisible();
  // There is no retry and no overwrite.
  await expect(conflict.getByRole("button")).toHaveText(["Discard edits", "Save as new file"]);
  await page.screenshot({ path: path.join(output!, "markup-conflict-dark.png") });
  await conflict.getByRole("button", { name: "Save as new file" }).click();
  await saveCopy(page, editor, "Conflict (filled).pdf");
  await expect(editor.getByRole("button", { name: "Save version" })).toHaveCount(0);

  const head = await vault.head("/Conflict.pdf");
  expect(head.equals(changed)).toBe(true);
  expect(await vault.versions("/Conflict.pdf")).toHaveLength(2);
  // The copy extends what the reader showed, not the newer file.
  const copy = await vault.head("/Conflict (filled).pdf");
  expect(appended(original, copy)).toContain("Sam Harbor");
});

test.describe("on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 }, colorScheme: "light", hasTouch: true });

  test("fills and marks up a PDF in a narrow window", async ({ page, vault }) => {
    page.setDefaultTimeout(20_000);
    const problems = watch(page);
    const original = Buffer.from(registrationPDF(), "latin1");
    await page.goto(vault.url);
    await page
      .getByRole("row")
      .filter({ has: page.getByRole("cell", { name: "Registration.pdf", exact: true }) })
      .dblclick();
    const reader = page.getByRole("dialog", { name: "Read Registration.pdf" });
    await expect(reader.locator("embedpdf-container img").first()).toBeVisible();
    await page.screenshot({ path: path.join(output!, "markup-reading-mobile-light.png") });
    await reader.getByRole("button", { name: "Fill or mark up" }).click();
    const editor = page.getByRole("dialog", { name: "Edit Registration.pdf" });
    await expect(editor.locator("embedpdf-container img").first()).toBeVisible();
    await page.screenshot({ path: path.join(output!, "markup-clean-mobile-light.png") });
    await markUp(page, editor, "Sam Harbor");
    await page.screenshot({ path: path.join(output!, "markup-edited-mobile-light.png") });
    await page.emulateMedia({ colorScheme: "dark" });
    await page.screenshot({ path: path.join(output!, "markup-edited-mobile-dark.png") });
    await editor.getByRole("button", { name: "Save version" }).click();
    await expect(page.getByText("Saved a new version of Registration.pdf")).toBeVisible();
    const saved = await vault.head("/Registration.pdf");
    const added = appended(original, saved);
    expect([...new Set([...added.matchAll(reopenStamp)].map((m) => m[1]))].sort()).toEqual([
      "FreeText",
      "Highlight",
      "Ink",
    ]);
    expect(problems).toEqual([]);
  });
});
