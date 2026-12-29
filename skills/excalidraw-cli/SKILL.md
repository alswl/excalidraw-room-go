---
name: excalidraw-cli
description: Inspect, edit, and verify shared Excalidraw drawings with excalidraw-cli. Use for strict Agent rooms with conditional edits and exports, or for explicitly identified legacy browser rooms with authenticated reads, watch, peer-observed edits, and image archives.
---

# Excalidraw collaboration

Confirm `excalidraw-cli version` and consult `excalidraw-cli --help`. Use the user's stated room type, relay URL and owner-only invite file. For a strict Agent room, use its CLI invite. For a legacy browser room, use its browser invite in a private file and add `--legacy` explicitly. If the profile or required input is ambiguous, ask before connecting. Never probe both profiles or fall back after an error. Pass paths only. Keep invite contents, keys, session files, provisioning tokens, attempt records and undo history out of evidence.

## Strict Agent room

Use an independent private session file and history for each Agent. Use the same `--server "$relay" --invite-file "$invite"` throughout. After joining, pass your own `--session-file "$session"` on strict `scene apply`, `scene undo` and `request status`. These requests belong to your actor in the current room epoch. Commands without a session file use the separate room ledger. Existing room-scoped requests keep their original scope.

1. Join with `excalidraw-cli room join --server "$relay" --invite-file "$invite" --session-out "$session"`. If reusing a session file, use `room reconnect --session-file "$session"` with the same server and invite flags.
2. To stay online or watch changes, run `session serve --session-file "$session"` with the server and invite flags in the foreground. A watch event identifies a revision to read. If watch reports a gap, reread the current scene before planning further changes.
3. Use `scene list` with the same server and invite flags. Wait for a verified room state. Discover element IDs and current tokens from the returned document and token map. Preserve unrelated objects and embedded files.

### Edit and verify

- Prepare one JSON batch with `protocol: 1`, a fresh request `id`, `ops`, and an `expect` map containing the current tokens for existing elements the operations read or change. Passing the whole token map from the read is valid. Refer to newly created elements in that same batch by operation handles.
- Create named nodes with `rectangle` and `text` using the node handle as `container`. For a directed connector use `arrow` with `start` and `end` set to the node IDs or handles. A label is a `text` operation with the arrow as its `container`. Use `move` with an absolute position to move a node and let the CLI update the attached arrow.
- To change an existing binding, use `bind` or `unbind` with `id` and the `start`, `end`, or `container` slot. A bind also takes `target`. Verify the old and new reverse references. Use `copy` with explicit `external: "retain"` only when the request calls for keeping outside endpoints or frame membership.
- Preview with `scene apply --session-file "$session" --input "$batch" --dry-run`. Inspect affected IDs and dependencies. For ordinary Agent collaboration, apply the same batch with `--session-file "$session" --confirm room`. Add `--history "$history"` to the commit only when tracking undo.
- After commit, run `scene list` again and check geometry, labels, endpoint direction and unaffected IDs and resources. A room receipt confirms the committed room revision.
- For actor recovery, use `request status --session-file "$session" --id "$request"` or `room reconnect --session-file "$session" --request-id "$request" --request-scope actor`. For an existing room-scoped request, query status without a session file, or use `--request-scope room` when reconnecting. Keep the original request ID and scope.
- Exit 5 with `decision: rejected` records a finalized conflict at `checked_revision`. Report the returned conflict details. Reread before proposing a new intent and use a new request ID only for that revalidated intent. A preview conflict has no stored decision. Exit 6 `UNCONFIRMED` leaves the requested outcome unresolved. Preserve the batch, request ID and scope, query status, and report remaining uncertainty before any further edit.

`scene import` merges by default. Replacement requires a fresh preview, approval covering the exact replacement, and the issued confirmation token. Import and strict asset staging use the room ledger. Use `scene export --output PATH` and select `excalidraw`, `png`, or `svg` with `--format`. For your latest tracked actor edit, use `scene undo --session-file "$session" --history "$history" --id "$undo_request" --confirm room`. Resolve a conflict without overwriting another participant's edit. To end presence, use `room leave --session-file "$session"`.

### Confirm application at a named browser target

Select `--confirm browser --browser-target "$target"` on strict `scene apply` only when the task requires browser application and the user supplies an operator-authorized target for this room and epoch. Use the target's exact name and keep the edit's original room or actor scope. If the target is missing, ask before submitting an edit with that confirmation requirement. An explicit `--timeout` must be 100 ms through 30 s. Omitting it uses five seconds.

Check for `confirmation: browser` and `browser_confirmation.state: confirmed` for the exact target and original commit. When resources are required, the target must report verified readiness. Exit 6 can still include a room `receipt` with `confirmation: room`. Report the room commit and unresolved target application separately. Query `request status --id "$request" --browser-target "$target"` using the same session file for an actor request or none for a room-scoped request. Reconnect can recover the actor decision. Use named status to recover target evidence without submitting the edit again. A fresh read can check the canvas, while only matching target evidence establishes that target's application.

## Legacy browser room

Use `--legacy --server "$relay" --invite-file "$invite"` on each legacy command. Perform only the reads, observation, archive or edits the user requested. Work against the supplied existing room and relay.

### Join and read

Use `room join` to join and inspect an existing room, `scene list` for the full drawing, or `scene get --id "$element_id"` for an exact, case-sensitive native ID. Each opens a fresh observation. Use a scene only after authenticated `SCENE_INIT` (`source: scene_init`). An authenticated empty scene is `ready_empty`. UPDATE before INIT and a first-in-room notification alone do not establish an empty canvas. `DISCONNECTED` or `UNSYNCED` (exit 3) means there is no usable initial observation. `KEY_REJECTED` (exit 4) requires checking the supplied invite with the user. Stop when INIT is unavailable.

Read the original record from `match.element` and its token from `match.token` on `scene get`. Add `--include-deleted` only when the requested read includes tombstones. An absent ID or a hidden tombstone returns `RESOURCE_UNAVAILABLE` after observation. Keep native element IDs, tombstones and unknown fields. `asset_state: unavailable` means image references were read without their bytes.

### Observe anonymous sockets or scene changes

- For a current roster, use `room members`. Report the anonymous socket IDs, source `relay_room_user_change`, and whether `roster.includes_self` is true for the CLI's temporary socket. `scene_authenticated` describes a separate shared-key scene observation and establishes no authenticated Agent identity. A roster without INIT is `UNSYNCED` (exit 3). If INIT is authenticated and the roster is unavailable, report `UNCONFIRMED` (exit 6) for membership.
- For ongoing observation, use `room watch`. Its JSON lines use `snapshot` for the authenticated initial document, `changes` for the reconciled document, and `roster` for an updated relay view. A `gap` invalidates the old view. Wait for `resynced` with fresh authenticated INIT before using the new document. A gap has no durable cursor or replay guarantee. Use `--count N` to stop after N `changes` events or Ctrl-C to stop an open watch.

### Archive the observed room locally

When asked to make a local archive, run `scene export --output "$archive"` with the legacy flags and a new output path. Include `--storage-origin "$storage"` for live images. Use only an explicitly supplied trusted HTTP storage origin, with HTTPS or literal loopback HTTP and no path, query or fragment. The archive contains the original ordered element records and all verified live PNG/JPEG bytes by their original file IDs. Tombstones keep their references.

Require `OK` and matching `element_sha256` and `rechecked_element_sha256` for the full observed element list. The check compares authenticated observations around asset retrieval. The legacy protocol supplies no atomic freeze or recovery of invisible history. A changed fingerprint, missing live bytes, failed authentication, exceeded limit or occupied path fails the export. A failed export creates no partial archive and leaves any existing output intact. Report the failure explicitly.

The local `.excalidraw` can be passed as `--seed` to `room create` for a separate new strict room only when the user also authorizes that creation and supplies its provisioning inputs. Archiving does not authorize room creation, migration or edits to the source room.

### Preview and send a bounded edit

- Start from the latest authenticated read. Prepare one JSON batch with `protocol: 1`, one stable request `id`, `expect` with current tokens for existing targets and dependencies, and up to 16 `ops`. Give each new element a local handle in its operation's `id`. In later operations in the same batch, use that handle to refer to the new element. For an existing element, use its exact native ID and include its latest token under that ID in `expect`.
- Create rectangles, diamonds or ellipses with numeric `x`, `y`, `width` and `height`. To move an existing ungrouped, unframed node of those types, use `op: "move"`, its native `id` and absolute destination `x` and `y`. Include its existing binding dependencies so the CLI can preserve the links.
- Use `op: "arrow"` with `start` and `end` for a new straight, directed connector between distinct ungrouped, unframed rectangle, diamond or ellipse nodes. For a free straight arrow, supply `x`, `y` and exactly two distinct local `points` instead. Use `op: "text"` with `text` and `x`, `y` for standalone text. For a label, supply `text` and `container` for an ungrouped, unframed node or ordinary straight arrow with no label. The CLI positions bound arrows and labels. Rebinding or unbinding existing elements, creating complex arrows, deletion, replacement and frame edits are outside this legacy profile.
- Run `scene apply --input "$batch" --dry-run` with the legacy flags. Check `PREVIEW`, affected IDs and dependencies. For an authorized write, send the identical complete batch once with `--confirm peer --attempt-dir "$attempts"`. Use one existing owner-only attempt directory (for example mode `0700`) shared by the local actors for that room. Retain its claims. The CLI requires exactly one other participant and a usable current scene. On `CONFLICT` or `TOMBSTONED` (exit 5), reread before proposing a new intent. If the reference graph is invalid or resources are missing, preserve the current scene. For a drawing with live images, both preview and apply need the explicit trusted storage origin.
- `OBSERVED` requires one fresh authenticated frame matching the complete effect. Use `change.ids` to resolve new handles, then reread with `scene list`. Check the arrow's directed `startBinding` and `endBinding` and each endpoint's reciprocal `boundElements` entry. Check each label's text and `containerId` and the container's reciprocal entry. Verify unrelated elements and resources are preserved. A send, echo, partial match or ignored batch cannot establish the outcome.
- On `UNCONFIRMED` (exit 6), keep the exact batch, request ID and directory. Read the room again and reconcile the visible outcome with the user before any new intent. Do not delete the claim, switch IDs or directories to resend, or use strict `request status` or reconnect to query a legacy result.

### Upload, place and read back an image

Use only a user-supplied trusted storage origin for the supported self-hosted HTTP profile. Pass it separately from the relay as `--storage-origin "$storage"`, with no path, query or fragment. Use HTTPS or literal loopback HTTP. If the origin is missing, ask before accessing storage. Never take it from the canvas.

1. For an authorized local PNG or JPEG upload, run `asset add --id "$upload_request" --input "$image" --confirm storage --attempt-dir "$attempts"` with the legacy flags and storage origin. Save the returned `id`, `mime_type`, `bytes` and `sha256` only on `VERIFIED`. That code requires authenticated storage readback with matching ID, MIME and original bytes. The pinned backend provides no atomic create-only guarantee. If upload is uncertain, keep the request and claim. Do not place it or upload again blindly.
2. With a separate scene request ID, preview and apply an operation with `op: "image"`, a new operation handle in `id`, the verified storage ID in `fileId`, and numeric `x`, `y`, `width`, `height`. Pass the same explicit storage origin to preview and apply. Every live scene image and proposed file must authenticate and be available. If resources are missing or invalid, stop without stripping images, replacing the scene or bypassing checks.
3. Check `OBSERVED` separately from upload. Read the scene again and verify the placed element's `fileId` and position. Then run `asset get --id "$file_id" --output "$new_path"` with the same legacy flags and origin. Use the live image's `fileId`, compare the recovered file with the local original, and verify existing artwork and image references are preserved. An unreferenced staged file cannot be fetched via this command.

A strict room receipt confirms a committed revision. Legacy `OBSERVED` confirms the shared-key peer observation, and `VERIFIED` confirms the storage readback at that time. Browser rendering and browser application receipts require separate evidence.

For an independent evaluator, see [the evaluation scenarios](references/evaluation.md).
