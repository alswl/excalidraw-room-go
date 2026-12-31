---
name: excalidraw-cli
description: Collaborate in a native Excalidraw room with separate CLI sessions. Use for inspecting scenes, previewing labeled nodes and bound arrows, moving nodes, and verifying edits through a peer.
---

# Excalidraw collaborative drawing

Keep one private local session per participant and use a different socket for
each agent. Share the invite through a restricted file or stdin. Pass the relay
URL separately. Keep invite contents out of prompts, command arguments, logs
and readback evidence.

Agree on responsibility by object ID. For a flow diagram, one agent can own the
nodes and labels while another owns the connecting arrows. Coordinate the
handoff before changing an object, its binding, or its label. Connecting an
arrow changes the reverse references on both endpoints, so include those
changes when agreeing on the edit.

1. Start `excalidraw-cli serve` once per participant. Use `--create --invite-out FILE`
   for a new random room and add `--seed FILE` if you have an eligible drawing.
   For an existing room use `--invite FILE` or `--invite -`. Use a socket in a
   mode-0700 directory. Keep the process running between commands.
2. Check `status --socket PATH` for `ready`. For an existing room, require
   `scene_init` after join or reconnect. Use `members` to check connections.
   Connection IDs change on reconnect. Use `watch --after REVISION` to wait
   for a scene or connection change and inspect the new state.
3. Run `inspect` or `query` and keep the dependency tokens for the IDs you
   plan to edit. Submit `draw` with a new operation ID to preview the plan.
   Review all changed elements and references. Ask the user before overwriting
   another participant's changes. See the [command examples](../../docs/agent-cli-core.md).
4. Commit the approved operation ID once. Exit 6 with `UNCONFIRMED` means
   the outcome requires separate readback. Share the result JSON with another
   participant so they can run `readback` through their own live connection.
   Record the affected IDs, per-item evidence and time of observation.
5. After exit 5 (`CONFLICT`) or an uncertain or partial result, reread the
   affected objects and compare each intended field. Reconnect when the live
   connection is unavailable and keep another complete replica online while
   you reconnect. Preserve the original operation ID in your report. Create
   a new preview only after you determine what still needs to change.
6. Export before the last known complete replica leaves. A single agent in a
   newly created room can draw and export while independent evidence is
   pending. When the CLI reports unverified image storage, keep the original
   drawing and PNG locally and report the gap.

`NOOP` means the submitted plan requires zero edits. `OBSERVED` means a
separate online participant saw the expected version, nonce and fields at the
reported time. A matching scene copied from the sender on reconnect can help
reconcile intent. Keep delivery marked uncertain if there is no attributable
peer update. An observed operation can still be changed later under native
collaboration rules.

For a managed labeled node, use `intent` with a stable drawing ID and logical
node ID. Declare only the fields the user wants to change. After a sent
intent, use `verify` against the other participant's private live socket
before using that operation as a verified baseline. If an old position
declaration returns `NOOP` with preserved fields, report the retained human
position. Keep the same operation ID when checking an uncertain result.

When seeding a new room with embedded images, configure both participants
with the existing self-hosted HTTP storage API via `--storage-url`. Keep
the original drawing file. After `ready`, query the live image reference and
run `asset` on the other participant with that file ID. Compare the reported
SHA-256 with the original image bytes. Record the scene reference, storage
readback and any browser visibility check as separate evidence.

For compound drawing, use `edit` and supply the affected native IDs and
tokens. Query relevant groups or frames before preview. Review derived
geometry, references and layer changes in the preview before committing.
Use `undo` only for an operation in your local journal. If a dependency
changed, reread the affected elements and ask the user before proposing
another edit.

Use `import` to preview a merge and review the remapped IDs. Preview a
whole-drawing export for a new output file before writing it. Use
`storage-snapshot` for explicit offline inspection of a stored scene. Keep
that evidence separate from live room preflight and peer readback.

## Select an annotation position

Use `layout` for an existing straight arrow. Review its local candidates
before committing any edit. Default local placement makes no model
request. When the user authorizes the current host to choose, request
`--selector agent --host`. Read only the sanitized candidate offer for
this decision, then return one listed ID through `choose` with the same
challenge ID, or abstain. Use the returned local preview to check scope.
An expired answer never grants permission to send a stale plan.

Only pass `--decision openai` for an authorized per-operation geometry
summary. Separately obtain permission for `--decision-preview`.
Use `--fallback-agent --host` only if the same summary is authorized for
the current host. Keep raw drawing files, native IDs, room links,
credentials and local paths out of selector exchanges. The CLI alone
validates and submits the resulting plan after explicit commit. A peer
still independently verifies the actual native update.
