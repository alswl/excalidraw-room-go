---
name: excalidraw-cli
description: Inspect, edit, and verify a shared Excalidraw Agent room through the installed excalidraw-cli. Use for collaborative diagrams, bound arrows, conditional canvas edits, and local Excalidraw or image exports.
---

# Excalidraw collaboration

Use the user-provided server URL and path to a private invite. Keep the invite contents, session files, provisioning tokens, and undo history out of commands and evidence. Supply file paths to the CLI. Use an independent session and history for each Agent. Confirm `excalidraw-cli version` and consult `excalidraw-cli --help` for the current command surface.

## Join and read

1. Join with `excalidraw-cli room join --server "$relay" --invite-file "$invite" --session-out "$session"`. If reusing a session file, use `room reconnect --session-file "$session"` with the same server and invite flags.
2. To stay online or watch changes, run `session serve --session-file "$session"` with the server and invite flags in the foreground. A watch event identifies a revision to read. If watch reports a gap, reread the current scene before planning further changes.
3. Use `scene list` with the same server and invite flags. Wait for a verified room state. Discover element IDs and current tokens from the returned document and token map. Preserve unrelated objects and embedded files.

## Edit and verify

- Prepare one JSON batch with `protocol: 1`, a fresh request `id`, `ops`, and an `expect` map containing the current tokens for existing elements the operations read or change. Passing the whole token map from the read is valid. Refer to newly created elements in that same batch by operation handles.
- Create named nodes with `rectangle` and `text` using the node handle as `container`. For a directed connector use `arrow` with `start` and `end` set to the node IDs or handles. A label is a `text` operation with the arrow as its `container`. Use `move` with an absolute position to move a node and let the CLI update the attached arrow.
- To change an existing binding, use `bind` or `unbind` with `id` and the `start`, `end`, or `container` slot. A bind also takes `target`. Verify the old and new reverse references. Use `copy` with explicit `external: "retain"` only when the request calls for keeping outside endpoints or frame membership.
- Preview with `scene apply --input "$batch" --dry-run`. Inspect affected IDs and dependencies. Apply the same batch with `--confirm room` and, for local undo, `--history "$history"`. Every command uses the same server and invite flags.
- After commit, run `scene list` again and check actual geometry, labels, endpoint direction and unaffected IDs and resources. A room receipt confirms the committed room revision. Browser application requires its own evidence.
- On conflict, reread and use a new request ID only after checking that applying the intent still makes sense. On `UNCONFIRMED`, query `request status --id "$request"` or `room reconnect --session-file "$session" --request-id "$request"`. If retrying within the same verified room, reuse the identical input and original request ID. Report unresolved results explicitly.

`scene import` merges by default. Replacement requires a fresh preview, approval covering the exact replacement, and the issued confirmation token. Use `scene export --output PATH` and select `excalidraw`, `png`, or `svg` with `--format`. Use `scene undo --history "$history" --id "$undo_request" --confirm room` for the Agent's latest tracked edit. Resolve a conflict without overwriting another participant's edit. To end presence, use `room leave --session-file "$session"`.

For an independent evaluator, see [the evaluation scenarios](references/evaluation.md).
