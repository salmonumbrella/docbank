---
last_edited: 2026-12-14
title: Organizing and tagging
description: Browse, move, rename, and tag documents in the virtual tree.
---

# Organizing and tagging

You can move, rename, and tag documents without rewriting their stored bytes.
The folders shown by `document list` and `document tree` are database entries,
and even moving a 4 GB archive changes only metadata. See
[Storage](../architecture/storage.md) for how the folder tree relates to stored
content.

## Browsing

```bash
docbank document list /taxes          # one directory, with stable selectors, sizes, timestamps
docbank document tree /taxes        # subtree (depth 4, 1,000 entries; --all for everything), with id:N selectors in brackets
docbank document cat /taxes/w2.pdf  # stream file bytes to stdout
docbank document get /taxes/w2.pdf ./w2.pdf  # verify, then atomically publish a local file
```

For machine-readable output, `docbank document list --json` returns a directory
envelope containing the resolved directory and its ordered children.
`docbank document tree --json` returns the root plus a flat pre-order list whose
entries carry absolute paths and depths, so a script can walk a subtree without
parsing indentation.

Each file or folder has a stable node ID. Its path can change when you
reorganize the tree, while `id:42` continues to select the same entry. Commands
that target an existing node accept a path or `id:N`, except `document restore`,
which requires a node ID such as `id:N` and does not accept a path:

```bash
docbank document cat id:42
docbank document get id:42 ./document.pdf
docbank document move id:42 /taxes/2026/w2.pdf
docbank document remove id:42
docbank document restore id:42
```

Use a path to select whatever is at that location, and use `id:N` to select a
specific file or folder regardless of its current name. JSON uses numeric node
IDs, and the [HTTP API](../architecture/http-api.md) uses IDs as its primary
selectors.

Live-tree commands such as `document list`, `document tree`, `document move`,
`document remove`, `document put`, `document edit`, `document revert`, version
pruning, and tag assignment reject a trashed selector. You can still read a
trashed node's content, versions, and audit history by stable ID. To change a
trashed node again, restore it first with `docbank document restore id:N`.

## Read a watched Markdown file

Use the collection ID from `memory collections` or an accepted watch receipt.
Give the path relative to the enrolled folder. Docbank checks the watched
file against its accepted observation before returning a current page.
These reads never write to the watched folder.

Not in the latest release yet.

```bash
docbank memory read --collection "$collection" --path runbooks/restore.md --heading Restore --json
docbank memory outline --collection "$collection" --path runbooks/restore.md --json
```

Use the exact, case-sensitive Markdown title. If several headings match,
choose one from the outline by its absolute `start` byte. Even zero is a valid
start. Outline titles are previews of up to 160 characters. The outline lists
up to 50 headings per page, and its offset counts headings.

Copy `content_version_id`, `lineage_id` and `observed_at` from the outline's
`observation` into the variables below. This pins the read to that observation
even if another file has since taken its place. Here the chosen heading
starts at byte 128.

Not in the latest release yet.

```bash
docbank memory read --collection "$collection" --version "$version" \
  --lineage-id "$lineage" --observed-at "$observed" --heading-start 128 --json
```

Each read returns at most 65,536 bytes. Lower that with `--max-bytes`.
The section includes the heading and its subsections. The byte bounds
`[section_start, section_end)` and `[start, end)` count from the beginning
of the original file. The end is exclusive. The read offset counts bytes
from the start of the selected section, or from byte zero for a whole file.

While `complete` is false, repeat the command with `--offset` set to
`next_offset`. Keep the collection, version, lineage, observation time and
section selector fixed. When the first page used a path, replace it with
the returned version, lineage and observation time before continuing.
Decode each `data_base64` separately and join the bytes before decoding
UTF-8. A page can end inside a character. A failed continuation leaves a
partial result. Only a complete file can be checked against the observation's
`size` and `sha256`.

Without `--json`, the CLI escapes the content for display. `--raw` writes one
decoded page to stdout and sends the identity, bounds and continuation to
stderr. Redirect raw output away from the terminal. Treat paths, headings
and file contents as untrusted data. The [Memory MCP tools](mcp.md#read-original-memory-markdown)
provide the same pages.

## Recover an earlier Memory version

Look up a former path even if the file has been deleted. To follow one
lineage across paths, use its ID instead.

Not in the latest release yet.

```bash
docbank memory history --collection "$collection" --path runbooks/restore.md --json
docbank memory history --collection "$collection" --lineage-id "$lineage" --json
```

History lists surviving observations newest first. To continue, pass
`next_cursor` as `--cursor` with the same selector and `--limit` (1–100,
default 20). A reused path can show separate lineages. For example,
yesterday's deleted runbook and today's replacement can both appear under
`runbooks/restore.md`. Compare each item's `observation.lineage_id`, version,
time and digest. `checkpoint_times` lists the 16 most recent acknowledgments
for that observation in chronological order. When earlier times are omitted,
`checkpoint_times_truncated` is true. Saved receipts for those times remain
usable while the version is retained. A `same_path_unproven` suggestion requires a separate
decision to open the new file. It cannot establish continuity.

If access is unavailable, stop. A hold protects bytes from cleanup and
grants no read permission. To inspect a permitted version, use `memory read`
with its version, lineage and time. To recover the full original with
archive read access, set `version`, `size` and `sha256` from that same
observation. In a private working directory **outside the watched folder**,
create a fresh destination and verify it before use.

```bash
(
  set -euC
  umask 077
  recovery=$(mktemp -d ./recovery.XXXXXXXX)
  file="$recovery/restore.md"
  docbank document versions cat "$version" > "$file"
  test "$(wc -c < "$file")" -eq "$size"
  printf '%s  %s\n' "$sha256" "$file" | shasum -a 256 -c -
  printf 'Verified %s\n' "$file"
)
```

The new directory and shell's no-clobber setting protect existing files.
Discard the copy if the command or either check fails. Review a verified
copy before deciding whether to restore anything to the source.

## Moving and renaming

`docbank document move` works like POSIX `mv`:

```bash
docbank document move /inbox/scan.pdf /taxes/2026          # /taxes/2026 is a dir → move into it
docbank document move /taxes/2026/scan.pdf /taxes/2026/w2.pdf   # dest doesn't exist → rename
docbank document move /inbox/receipts /archive             # directories move with their subtree
```

Before committing a move, Docbank enforces these rules:

- Moving onto an existing live file or directory name fails with
  `name already exists`. Rename or trash the occupant first.
- A directory cannot move under its own descendant.
- Empty names, `.`, `..`, and names containing `/` or NUL are rejected. Names
  are Unicode-normalized (NFC) so visually identical names cannot coexist, and
  they are compared case-sensitively.

Each move increases the revision, which is a change counter, on the node and on
both affected directories. HTTP clients send the revision they inspected in
`If-Match` so the daemon can reject a decision based on older state.

## Trashed names don't block

Sibling names need to be unique among **live** nodes only. After you run
`docbank document remove /inbox/draft.pdf`, you can immediately import or move a
new `draft.pdf` into `/inbox`. You can still restore the trashed file later; if
its old name is occupied at restore time, it gets a suffix.

## Tags

Tags organize documents independently of their current paths. Each tag has a
stable UUID, and its name can change without breaking assignments or agent-held
references.

In the web application, slash-separated names form display groups. For example,
`matter/acme/reviewed` appears as `reviewed` under `matter/acme`. The full name
is still one tag, and assigning it does not assign a parent tag. Use the full
name or UUID in CLI commands. Colors come from stable tag IDs, so renaming a tag
keeps its color, and you do not need to configure groups or colors. See
[web tag controls](web.md#manage-tag-definitions).

![The Docbank web application managing a synthetic vault's stable tag catalog.](https://docbank.ai/assets/generated/web-tag-catalog.png)

```bash
docbank tag create taxes
docbank tag assign taxes /taxes/2026/w2.pdf
docbank tag assign taxes /taxes/2026/return.pdf
docbank tag nodes taxes
docbank tag rename taxes "tax archive"
```

`tag list` shows definitions and assignment counts. `tag show`, `tag rename`,
`tag delete`, `tag assign`, `tag unassign`, and `tag nodes` accept either the
exact current name or the tag UUID. Assignment and definition changes increment
the tag revision and the revisions of affected nodes. Rename and delete apply
only if the tag revision still matches the one inspected, so a stale decision
fails instead of overwriting newer metadata. CLI assignment paths resolve in the
same transaction as the change, so an ancestor move cannot make the command tag
a node that has already left the requested path. Assigning an already assigned
tag or removing an absent assignment changes nothing.

Docbank always reads a selector in canonical UUID form as a tag ID. To address a
tag whose display name looks like a UUID, use its generated ID.

Deleting a tag removes all of its assignments without deleting any node or
document content. A tag recreated under the same name gets a new UUID. Trashed
nodes keep their tag assignments and appear as `trashed` in `tag nodes`, while
path-based assignment commands address live nodes only. When `trash empty`
permanently deletes tagged nodes, each affected tag revision advances before
those assignments are removed.

## Tag a selected set atomically

To tag up to 1,000 selected documents at once in the web app:

1. Select the document checkboxes and choose **Tag selected…**.
2. Pick one tag.
3. Choose **Add** or **Remove**.
4. Press **Apply**.

If any target is missing, trashed, or has changed since selection, the whole
operation fails without changing assignments. Documents whose assignment is
already correct keep their node revisions, and actual changes record the normal
audit events.

If the result is uncertain, choose **Check tag results** to inspect each
selected document. Review current membership, then choose whether to retry
readable documents that still need the change; the retry uses their current
revisions. After a confirmed retry, check again to include documents that could
not be read earlier. After an uncertain change, Docbank refreshes the view when
you close the dialog. If the initial change is refused because a document is
stale, close the dialog, refresh, and select the documents again.

API clients call `POST /api/v1/batch/tags` with one tag ID, an operation UUID,
an assignment choice, and node/revision pairs. Docbank keeps receipts
indefinitely, including after tag or node deletion, and they survive backup and
restore when the backup checkpoint includes them. Receipts contain identities
and revisions rather than filenames or tag names. Replaying a request confirms
the original outcome, not current membership. See the
[batch tag contract](../architecture/http-api.md#batch-tag-assignment).

## Atomic bulk reorganization

When a reorganization must either happen completely or leave the tree untouched,
use `docbank document move batch`. The command reads a JSON plan from a file, or
from standard input with `-`:

```json
{
  "moves": [
    {"source": "/inbox/final.pdf", "destination": "/filed/draft.pdf"},
    {"source": "id:42", "destination": "/inbox/final.pdf"}
  ]
}
```

```bash
docbank document move batch reorganization.json
```

Docbank resolves every source against the tree at the start of the transaction.
Each batch destination is the exact final path, and an existing directory is not
shorthand for moving into that directory. To move a document into `/filed` and
keep the name `a.pdf`, give `/filed/a.pdf` as the destination. That full-path
rule keeps file and directory swaps unambiguous. Destination parents resolve in
the planned final tree, so one item can move beneath a directory that another
item moves in the same batch.

Before changing any entry, Docbank checks the complete proposed tree for missing
parents, duplicate names within a folder, and cycles. If any selector, revision,
or final path is invalid, nothing moves.

A path source targets the node at that coordinate when the transaction runs. An
`id:N` source targets that exact node; the CLI resolves it before submission and
binds the plan to its current revision. Receipts preserve plan order and return
each node's stable ID, prior path, final path, and resulting revision. Plans
accept at most 1,000 moves so validation and responses remain bounded.

Repeated `docbank document move` commands run as independent transactions. Use
`docbank document move batch` when partial completion is not acceptable.

## Document validity

Declare a replacement and the dates a document is in force:

```bash
docbank document supersede /leases/lease-2025.pdf --replaces /leases/lease-2024.pdf
docbank document effective /leases/lease-2025.pdf --from 2025-03-01 --to 2026-02-28
docbank document validity /leases/lease-2024.pdf --as-of 2025-06-01
```

Dates are inclusive calendar dates. An undated successor takes effect after the predecessor's own end date, or at every inspection date if that end is open. Validity reports that uncertainty. Use `supersede --remove`
to remove a link. Omit `--note` to keep an existing note; pass `--note ""` to
clear it. Use `effective --clear` to clear a window. Select trashed files by `id:<positive-decimal>` when removing a link or clearing a window; paths resolve only live nodes. These declarations preserve document content. [Processing search](search.md#search-by-effective-date) uses them to rank documents in force first and explain out-of-force matches.
Links are retained when a successor is trashed and take effect again on restore.
Audited vaults reject declaration changes until replayable audit support exists.

Next: find what you filed with [Searching](searching.md), or manage deletion and
recovery with [Trash, garbage collection, repack, and verify](trash-and-gc.md).
