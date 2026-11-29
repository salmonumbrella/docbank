---
last_edited: 2026-11-29
title: People
description: Browse people and their photos, rename or merge people, link them to Msgvault contacts, and manage canonical records through the API and CLI.
---

# People

Docbank keeps one canonical person record for each person in your vault. You can
list, search, create, rename, retire, merge, and split these records with the
daemon API or CLI, link them to Msgvault contacts, and MCP can find and read
them. Whenever you edit an existing person, you pass the revision returned by
the preceding read.

## People in Photos

To browse the people in your visible photos, open **Photos → People**. The grid
loads 24 cards at a time, and each card shows an assigned face along with how
many Library photos depict that person. Multiple faces of the same person on one
image, or paired RAW and JPEG files, count as a single photo. When no readable
assigned face is available, the card displays a person icon instead. People with
no visible photos, such as email contacts, do not appear here.

Select a card to open that person's Library photos, or their Hidden photos if
they have none in Library. While Hidden is unlocked, a separate Hidden count
lets you open that person's Hidden photos directly, and Hidden-only people
appear in the grid until Hidden locks or expires. For the card portrait, Docbank
uses a readable key face, including a Hidden one while Hidden is unlocked.
Otherwise, Docbank prefers assigned Library faces over Hidden faces, then a
ready preview, and then the largest face box.

If another tab or the CLI changes people or photos while you have the People
page open, the page updates in place and keeps your search, loaded cards, and
selection. See [Live refresh](photos.md#live-refresh).

To change a person's name, choose **Rename**. The list reloads from its first
page and reapplies your current search. If the new name no longer matches, that
person disappears from the results.

To merge two people:

1. Check **Select** on both cards. Your selection stays active while you search,
   so you can pick people from different searches.
2. Choose **Merge**.
3. Under **Person to keep**, choose the **Keep \<name\>** option for the person
   you want to keep.
4. Check **Confirm merge**, then choose **Merge**.

The surviving person keeps their name and receives the other person's records,
and the list reloads its first page with current counts. When both people have
the same name and the same detail, the dialog also shows each person ID. Person
filters chosen from a card or the face list follow renames and merges, while a
`person:` name typed in search keeps the old name, so update the search.

If someone else changes or removes either person first, the list reloads its
first page; review the current cards and select again. A rejected name keeps
your selection, and a failed merge keeps both people selected. If a merge result
is uncertain, the list also reloads so you can see whether it completed.

A merge can stop when a face assigned to one person was rejected for the other.
The error lists each visible conflicting face with its content version. Review
it with the CLI or an API key; the browser cannot withdraw a rejection:

1. Read the face with `docbank photos faces list <content-version-id>`.
2. Withdraw the rejection with `docbank photos faces withdraw-rejection <content-version-id> --face <face-id> --person <rejected-person-id> --revision <face-revision>`.
3. Select both people again and retry the merge.

If either person has Hidden photos while Hidden is locked, the browser refuses
the merge. Unlock Hidden and retry. Browser sessions receive merge receipts with
zero moved-evidence counts and an empty absorbed name.

Conflicts involving locked Hidden, excluded, or trashed photos return notices
without face IDs. To review one of those rejections, unlock, reinclude, or
restore the photo first. Locking Hidden clears your selection and closes the
dialog.

In the inspector, name pickers order people by their newest active, visible
photo assertion, then by name. Namesakes stay grouped together and share their
group's newest assertion time. Naming a person on a new photo moves their group
up, while adding another face or a whole-photo mark for someone already named on
that photo keeps the assertion's time. Merges preserve retained and moved
assertion times.

## Face suggestions

To turn on local face suggestions, run `docbank processing faces`. The command
shows the missing download size before installing the face model. Registration
and ordinary daemon startup only reuse installed files and do not approve
downloads.

The background job embeds detected faces and boxes you draw on current image and
RAW files, including Hidden photos. When JPEG is the display image, a paired RAW
still keeps its own face crops, and each face's box, measurements, and name stay
intact. Faces that the model cannot align remain available for manual naming and
do not appear in suggestions.

In **Photos → People**, **Suggestions** shows likely matches and groups of
similar unnamed faces. Open a card to review its crops:

- For a named group, choose **Not X** on the sheet to reject the group and close
  the sheet. Rejecting a named group keeps that exact group rejected.
- For an unnamed group, choose an existing person or type a new name. Choose
  **Skip** to leave an unnamed face out of this review, or **Dismiss** to keep
  that exact group rejected while its faces remain available for later matches.
- On an individual face, choose **Not X** to keep that face from being suggested
  for the same person again. Rejecting that face closes the sheet. Reopen the
  named group to confirm its remaining faces.

Your decisions survive backup and restore.

When the selected face has a vector, the inspector's name picker puts similar
people first while keeping namesakes together. Faces without a vector keep the
usual ordering. Suggestions, crops, and similarity ranking follow your current
Hidden access scope. When the vault contains Hidden photos, locking Hidden
withholds a named group unless its remaining faces match the named reference
faces currently visible in Library. To review groups supported only by Hidden
references, unlock Hidden.

## List and search

`GET /api/v1/people?query=ada&limit=100` lists active people in folded
display-name order. Search matches the beginning of any word, so `Smith` finds
`John Smith` and `John—Smith`. The CLI equivalent is:

`docbank people list ada`

MCP clients use `find_people`. Cursors bind the query, projection, and ordering.
Invalid or mismatched cursors return `cursor_expired`; restart from the first
page.

## Browser names and visibility

Namesakes share one chooser, including case variants such as `Alex` and `ALEX`.
The chooser displays every candidate with a visible email, phone, or scoped
handle, or their creation date when no identity is available. Each row also
includes the full person ID. Select an existing
person or **New person named …**. **Mark person in photo** also accepts a new
name through **Create person** and saves the person and whole-photo mark
together. If you undo a face's new-name decision through the API or CLI, Docbank
retires the new person unless it was edited or has other evidence. Clearing a
name or a whole-photo mark leaves the person record intact.

To view linked photos for a candidate, choose **Photos**. Docbank loads up to
three linked-photo previews in the current Hidden scope, in timeline order,
which may include the current photo. Opening the chooser loads no previews on
its own, and only one candidate expands at a time. When grid previews are
missing, Docbank prepares them from up to three linked-photo candidates for the
expanded person. Switching candidates cancels the previous requests and clears
their previews.

Previews crop the assigned face from its exact current source version, including
a paired RAW with different framing. Replacing a source member removes its old
face evidence from the chooser and from the person Library filter. When identity
details distinguish the choices, **Whole photo** labels evidence without a face
box. When details tie, only matching face crops appear, and **Preview
unavailable** means no assigned crop could be prepared.

- Browser name search omits people whose only evidence is sensitive document
  actors or blind-copy assertions, even with Hidden unlocked.
- Browser typeahead hides people whose only evidence is in locked Hidden photos
  until you unlock Hidden.
- Browser results require at least one of:
    - A retained depicted-photo assertion on a visible photo.
    - An active non-blind-copy operator assertion or suppression on a visible
      document. These names are searchable before document publication.
    - A published non-sensitive document link.
    - A manually created unlinked person, including imported people.
- Clearing a face name retains its photo evidence. Browser search hides that
  person while its only depicted evidence is in locked Hidden photos and
  restores the same person after unlock.
- Automatically provisioned exact-identifier people stay hidden while processing
  is pending or failed, until a visible assertion or non-sensitive published
  document link supports their name.
- Unlinked people with supplied identities remain searchable with blank
  identity labels.
- When Hidden locks or expires, open name results, identity labels, and namesake
  previews clear.
- API-key, CLI, and MCP name searches include all active people, including people
  whose only photo evidence is Hidden.
- The picker explains that omitted people may share the typed name. You can
  create the person directly and merge a duplicate after unlock.

## Create and inspect

To create an operator-owned person, run `docbank people create "Ada Lovelace"`.
Read it with `docbank people show <person-id>` or
`GET /api/v1/people/by-id/{person_id}`.

The detail response includes identity IDs, external UIDs, the current revision,
`key_face_id`, and up to 1,000 assertion selectors. To continue paging, pass
`assertions_next_cursor` as `people show --assertion-cursor`, and use
`--assertion-limit` to choose a page size. Selectors include document assertions
and retained photo versions, with visibility filtering applied before the page
limit. Hidden photo selectors stay locked until an unlock. The response also
identifies the ID used to reach a merged person, though it does not list the
person's custodian assignments.

Split needs the ID of each custodian assignment it moves. Because assignment IDs
are listed only per package through
`GET /api/v1/packages/by-id/{package_id}/custodians` or
`list_package_custodians` in MCP, split by assignment works only for package
custodian claims.

## Edit people

Always address edits to the person's current `person_id`. Reading through a
merged person's ID returns the survivor, but editing through that ID returns
404. Send the edit to the `person_id` in the read response.

Rename and retire commands require `--revision`, and HTTP clients send the same
value in `If-Match`. A stale value returns `412 stale_revision`. Retirement
removes the person from active list and search results while keeping historical
assertions, and
[unlinks their current Msgvault contacts](#unlink-and-move-a-contact).

For a merge, send the survivor revision in `If-Match` and the absorbed revision
in the request body. Both merge and split require an operation UUID. Retrying
the same request returns its saved receipt, while a different request with the
same UUID returns `person_merge_conflict`.

If a merge would assign a rejected person to a face, it returns
`409 person_merge_conflict`. Review the returned visible face IDs before
retrying. Locked Hidden, excluded, and trashed conflicts return notices without
those face IDs; to fix excluded or trashed evidence, reinclude or restore the
photo first. Rejected matches follow the surviving person.

A merge returns `422 person_merge_too_large` and changes nothing when:

- The merged person would exceed the per-person limit on identities or external
  UIDs.
- The absorbed person has more linked records than one merge receipt holds. One
  receipt holds 256 KiB of moved IDs, about 6,900 identities, custodian
  assignments, document assertions, and open match candidates combined.

Split moves only the identity IDs, assertion IDs, custodian assignment IDs, or
external UIDs listed in the request, and requires a new display name. To move a
document or photo assertion, use `people split --assertion <assertion-id>`. Its
faces and selected key face move to the new person in the same transaction. To
enter the passcode for Hidden evidence, add `--unlock-hidden` to `people show`
or `people split`. The store validates that every selected member belongs to the
source person. A split request larger than 1 MiB returns `413` and changes
nothing.

The split response includes `source_revision_after` and an ETag for that
revision. Send that revision with the next edit to the source person. Replaying
the same split request returns the original revision, even after a later source
edit.

Each successful person edit, including linking or unlinking a contact and
recording an alias that changes a mapping, invalidates the derived links
between documents and people across the whole vault. Person records are
current at once, and the daemon rebuilds the derived links in the background.
Until it reaches a document, people matches derived from that document can be
missing, so [people and role searches](searching.md) can be incomplete. The
documents themselves and direct operator assertions stay available. Repeating
an alias that is already recorded invalidates nothing.

The rebuild has no fixed duration. To follow it, read
`GET /api/v1/people/coverage`, which counts current files:

- `pending`: not yet rebuilt since the latest person edit.
- `failed`: the rebuild failed for the file.
- `unavailable`: the rebuild is blocked by missing or bounded evidence.

See [Coverage and rebuild APIs](../architecture/document-timeline.md#coverage-and-rebuild-apis).

MCP can read people but cannot edit them. Make edits through the CLI or HTTP
API. The CLI and MCP go through the daemon and do not open the vault directly.

## Link Msgvault contacts

[Msgvault](https://msgvault.io) keeps contacts in archives. Each archive has an
archive ID, and each contact has a vCard UID: the identifier Msgvault keeps for
that contact, including after it merges contacts. You can link a Docbank person
to a contact by its archive ID and vCard UID, then ask which person a UID
belongs to. You choose every link. Docbank does not read vCards, compare faces,
or link people automatically.

Only the operator API key can link, unlink, resolve, or record aliases. The CLI
uses it for you, and browser sessions receive `403`. `docbank people show`,
`GET /api/v1/people/by-id/{person_id}`, and MCP person reads list a person's
contacts under `external_identities`, including unlinked and retired ones.

To link a contact and look it up again:

1. Read the person's current revision with `docbank people show <person-id>`.
2. Link the contact:
   `docbank people link <person-id> --archive archive-a1 --uid urn:uuid:contact-1 --revision 3`
3. Resolve the UID:
   `docbank people resolve-external --archive archive-a1 --uid urn:uuid:contact-1`

`--display-name` (`display_name_snapshot` over HTTP) optionally stores the
contact's name as you saw it, up to 200 bytes of UTF-8, so a reviewer can tell
links apart. It is a label, not evidence Docbank checks: lookups and conflicts
never use it, and unlinking leaves it unchanged.

### Revisions

Link and unlink use the person's revision like any other person edit. Pass it
as `--revision`, or over HTTP as a quoted `If-Match` value such as `"3"`. A
missing `If-Match` returns `428 precondition_required`, and a stale one returns
`412 stale_revision`. Each successful change advances the revision by one. The
reply is the saved contact plus the new value as `person_revision`, in both the
CLI output and the HTTP body, and HTTP also returns it as a quoted `ETag` such
as `"4"`. Both come from the same write, so pass either one to the next
`--revision` or `If-Match`.

### Unlink and move a contact

`docbank people unlink <person-id> --archive archive-a1 --uid urn:uuid:contact-1 --revision 4`
marks a current contact `unlinked` on that person. Resolving it then returns
`404 not_found`. Unlink accepts only a current link: a UID that is already
unlinked, retired by an alias, or held by another person returns
`404 not_found` and changes nothing, so a retired UID keeps resolving through
its alias.

Retiring a person unlinks all of their current contacts in the same write, and
their retired UIDs stay retired.

A contact moves to another person only after it is unlinked. Linking an
unlinked contact to a different person moves it, advances both people's
revisions, and names the previous person in `relinked_from`. Read that person
again before editing it. Linking a contact that is still current on someone
else returns `409 person_identity_conflict`, so unlink it from the wrong person
first. Contacts released by retiring a person move the same way when you link
them again.

Linking also returns `409 person_identity_conflict` when:

- The person already has a different current contact in the same archive.
- The person already holds 64 contacts, counting unlinked and retired ones.
- The UID was retired by a recorded alias. Link the surviving UID instead.

### Record Msgvault merges

When Msgvault merges contacts, it keeps one vCard UID and retires the others.
Record only merges Msgvault has already made. Recording an alias tells Docbank
about that merge; it links no person by itself.

```text
docbank people record-aliases --archive archive-a1 --surviving urn:uuid:contact-1 --retired urn:uuid:contact-2
```

Repeat `--retired` for up to 64 UIDs per request. Recording does the following
in one transaction:

- Each retired UID now resolves through its surviving UID.
- A retired UID that was current on a person becomes `retired`, and that
  person's revision advances.
- An unlinked UID stays unlinked and keeps resolving to `404 not_found`.
- A retired UID equal to the survivor returns `422 invalid_person`. A cycle, or
  a chain longer than 32 aliases, returns `409 person_identity_conflict` and
  records nothing.

The reply repeats your request and adds:

- `retired_links`: each UID you sent that is now retired and held by a person
  who is not retired, once each in request order, with its `uid`,
  `person_id`, and that person's current `person_revision`. It is read after the write on every request, including a
  repeat, and follows person merges to the surviving person. If a reply is
  lost, send the same request again to get the owner and revision back.
  Unknown, unlinked, and retired people's UIDs are left out.
- `surviving_person_id`: the person the surviving UID resolves to. It is
  missing when the surviving UID is linked to no one.

When `surviving_person_id` is missing and `retired_links` is not empty, neither
UID resolves until you link the surviving UID yourself, and the CLI says so on
stderr. Docbank does not choose the person. Pick one, and if it is a person in
`retired_links`, use the revision listed there:
`docbank people link <person-id> --archive archive-a1 --uid urn:uuid:contact-1 --revision 5`.
The retired UID then forwards to that person. If several people lost links,
link one and merge the others.

Recording an alias retargets; it never revives. Sending a retired UID with a
different survivor replaces its survivor, and sending the same mapping again
changes nothing. No command removes an alias or makes a retired UID current
again: linking it returns `409 person_identity_conflict`, and unlinking it
returns `404 not_found`, so it keeps forwarding. If Msgvault later splits a
contact and revives a retired UID, Docbank keeps forwarding it to the
survivor. Reconciling Msgvault splits is separate work that is not available
yet.

Recording is the step that lets you merge two Docbank people linked to contacts
Msgvault merged. Before it, a [merge](#edit-people) between people who each
hold a current contact in the same archive returns
`409 person_merge_conflict`. After it, only the survivor's contact is current,
and the merge can proceed.

Resolution reads aliases but never records them. It follows recorded aliases
and Docbank person merges to the current surviving person. The result names
`requested_uid`, the `resolved_uid` it reached, and `forwarded: true` when an
alias was followed. A UID that was never linked, or is unlinked, returns
`404 not_found`.

Contacts and aliases are included in [backup](backup.md) and restore.

### Not yet available

The web app has no contact card or contact controls, MCP cannot resolve a
contact or change links, and Docbank does not compare faces with Msgvault
contact photos.
