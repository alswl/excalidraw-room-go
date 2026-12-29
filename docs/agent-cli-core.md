# Agent CLI Core

The Core CLI runs two independent CLI clients against an opt-in Agent room coordinator. Each invocation reads and decrypts the current room state. The existing browser and Socket.IO routes use the original relay. The coordinator does not attach to those routes.

## Reproduce on loopback

Run from the repository root with Go 1.26.11 available.

```sh
ASDF_GOLANG_VERSION=1.26.11 go version
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -v -run '^TestAgentRoomCLI$' ./cmd/excalidraw-cli
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 ./pkg/config ./pkg/server
```

The first test builds the actual CLI, runs the production HTTP handler on a loopback listener, launches separate CLI processes for A and B, and logs their arguments, exit codes, and JSON responses. It creates its own drawing and image. It exercises a verified empty room, then a seeded room where A adds named nodes, B discovers the node IDs and binds a labelled arrow, and A moves a node. It compares the two final reads and checks original content, the direction and geometry of the arrow, previews, duplicate requests, stale versions, missing access, a wrong key, and recovery after a dropped commit response. The editing checks continue in the same room and cover element kinds, geometry, style, frame membership, grouping, layer order, atomic rejection, tombstones, and replay after a later edit. The interchange checks cover repeated imports, file and reference collisions, preview and replace confirmation, export, copying bindings, and cross-agent undo conflicts.

## Run the CLI

Build with `go build ./cmd/excalidraw-cli` or use `go run ./cmd/excalidraw-cli`. For a fixed candidate, set `pkg/version.Commit` to the checked-out SHA with the linker flag used by the loopback test. Run `excalidraw-cli --help` for commands. Start the existing Go server with the process-scoped `AGENT_ROOM_CREATE_TOKEN_FILE` set to a private regular file containing a random 32-byte token encoded as unpadded base64url. With the option unset, the coordinator routes are disabled. For local use set the CLI server URL to the loopback IP and the server's configured port. Remote CLI endpoints require HTTPS.

```sh
excalidraw-cli room create --server "$relay" --create-token-file "$provision_file" --invite-out "$invite_a"
excalidraw-cli room join --server "$relay" --invite-file "$invite_b"
excalidraw-cli scene list --server "$relay" --invite-file "$invite_b"
excalidraw-cli scene apply --server "$relay" --invite-file "$invite_a" --input "$batch" --dry-run
excalidraw-cli scene apply --server "$relay" --invite-file "$invite_a" --input "$batch" --confirm room
excalidraw-cli request status --server "$relay" --invite-file "$invite_a" --id node-request
```

Use an explicit private invite copy for the second client. Creation writes a new invite file with mode `0600` before submitting the encrypted room. A definitive rejection removes only the invite created by that call and reports `invite_state: rejected`. An unknown result retains the private file with `invite_state: pending`. Use `room status` on that invite to recover a committed room. If another process replaced the path, the CLI reports a conflict and preserves that file. The invite binds to the specified server origin and carries both the room capability and the locally used scene key. Keep provisioning and invite files out of served directories and shared evidence. The CLI rejects group/world-readable credential files. A room can start empty or use `room create --seed` to load one local document including its embedded files.

An example input batch creates a node and binds text to it.

```json
{
  "protocol": 1,
  "id": "node-request",
  "ops": [
    {"op": "rectangle", "id": "node", "x": 20, "y": 30, "width": 120, "height": 60},
    {"op": "text", "id": "name", "container": "node", "text": "Input"}
  ]
}
```

## Install and keep a session online

Install into the Go install directory with `ASDF_GOLANG_VERSION=1.26.11 go install ./cmd/excalidraw-cli` or build a local executable with `ASDF_GOLANG_VERSION=1.26.11 go build -o ./excalidraw-cli ./cmd/excalidraw-cli`. These commands expect an available Go toolchain. Run the executable with `--help` for the command contract.

Use a distinct private session file for each Agent. The invite remains a separate credential. Joining without a session path still verifies and reads the room without advertising presence.

```sh
excalidraw-cli room join --server "$relay" --invite-file "$invite_a" --session-out "$session_a"
excalidraw-cli session serve --server "$relay" --invite-file "$invite_a" --session-file "$session_a"
excalidraw-cli room members --server "$relay" --invite-file "$invite_b"
excalidraw-cli room reconnect --server "$relay" --invite-file "$invite_a" --session-file "$session_a" --request-id node-request
excalidraw-cli room leave --server "$relay" --invite-file "$invite_a" --session-file "$session_a"
```

`session serve` and `room watch` are the same foreground command. They renew a 15-second lease and emit JSON lines for the initial snapshot and batches of presence or committed revision events. `--count N` stops after N change batches. Stop with Ctrl-C, then leave explicitly or let the lease expire. Explicit leave ends that session ID. Create a fresh private session file to join again. An expired lease can reconnect with the original file within the live epoch. Member IDs represent leases rather than user identities. The room retains up to 256 session IDs and the latest 128 events. If a cursor falls outside retention or the subscription goes offline, the next snapshot carries a gap flag. Authenticated scene reads remain available in separate CLI invocations.

On an explicit compare-and-swap rejection, the client can reread and recheck the original element preconditions up to twice. Different-object writes can both commit. A stale or same-object loser returns a conflict. A transport failure before or after submitting a write returns `UNCONFIRMED`; resolve it with the original request ID. An identical in-epoch replay receives the original receipt or submits the still-uncommitted intent against a fresh snapshot. Reconnect with a request ID returns `UNCONFIRMED` when the old room or its outcome cannot be established. A restarted in-memory coordinator cannot supply old results.


### Editing operations

Use keys from the most recent `scene list` in `expect`. Tokens cover existing targets and the binding, group, frame, and order dependencies of a batch. Sending the entire token map is valid. Operations in the same batch can refer to earlier creation handles. The service compares the room head at commit. A newer head returns `HEAD_MOVED`, and a stale token returns `CONFLICT` with expected and current values. Read again before planning a new request.

| Command in `ops` | Inputs and effect |
| --- | --- |
| `rectangle`, `diamond`, `ellipse`, `frame` | Use `x`, `y`, `width`, `height`. Frames accept an optional `text` name. |
| `line`, `polyline`, `freedraw` | Use `x`, `y`, and relative `points` pairs. A line has two points. Freehand accepts optional per-point `pressures` in the range 0–1. |
| `arrow` | Bind both endpoints with `start` and `end` on nodes, or use `x`, `y`, and two points for an unbound arrow. |
| `text`, `set-text` | Use `text` and either a position or a node or arrow `container` at creation. Edit existing text with `set-text`. |
| `image` | Use a position, dimensions and `fileId` from the existing document's embedded files. Image creation uses the preserved asset bytes. |
| `move`, `resize`, `rotate` | Use absolute `x`/`y`, `width`/`height`, or `angle` in radians. Bound arrows and text follow their geometry dependencies. Moving a frame moves only its boundary. Bound arrows and labels derive their geometry from their bindings. |
| `style`, `lock`, `unlock` | A `style` object can set stroke and fill color, fill and stroke style, stroke width, roughness, opacity, and text font size, font family, or alignment. Use `unlock` before editing locked elements. |
| `group`, `ungroup`, `layer` | Group two or more element IDs in `members`, then use the returned group ID to ungroup. Layer moves a single element using `direction` of `front`, `back`, `forward`, or `backward`. |
| `copy` | Supply selected element IDs in `members` and an operation handle in `id`. Optional `x`/`y` are displacement, with a default of 20 on each axis. Copies get fresh IDs and groups and retain existing file IDs. Internal bindings, labels and frames are remapped. External references are detached. |
| `set-frame`, `delete` | Set a frame ID in `frame`, or omit it to detach. Delete creates a tombstone, removes live references, tombstones owned labels, detaches only affected arrow endpoints, and clears frame membership when deleting a frame. |

Successful mutations return `COMMITTED` with a room receipt. On a submit, the coordinator uses HTTP 201 for a first commit and HTTP 200 for a replay. Both return the recorded receipt and the fingerprint of the exact encrypted proposal that landed. The CLI reports the fingerprint as `receipt.proposal` and replay as `repeated: true`. A lost receipt returns `UNCONFIRMED` and exit 6. Query the original request ID before retrying. During the same live epoch, an identical request returns its prior receipt and a changed intent under that ID is rejected. Exits 2, 3, 4, 5, and 7 report invalid input, unavailable state/profile, key/access failure, conflict or attempted edits of a tombstone, and I/O/size limits respectively.

## Import, export, and replacement

```sh
excalidraw-cli scene import --server "$relay" --invite-file "$invite_a" --id merge-one --input drawing.excalidraw --dry-run
excalidraw-cli scene import --server "$relay" --invite-file "$invite_a" --id merge-one --input drawing.excalidraw --confirm room
excalidraw-cli scene export --server "$relay" --invite-file "$invite_b" --output readback.excalidraw
```

Merge allocates fresh IDs on element, group, and file collisions and updates their known references. Ambiguous duplicate IDs inside the input or invalid known references are rejected before commit. Live frame memberships must point to live frames and be acyclic. Known text and arrow bindings must use compatible live targets and match their reverse bindings. Tombstones may retain historical links. Binding types follow the [pinned editor](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/packages/excalidraw/element/typeChecks.ts). Original embedded data URLs are retained without resampling. Existing metadata stays active on merge and colliding source metadata is retained under an import-specific key. Unknown element and file fields remain opaque. Export writes an owner-only snapshot to a new path and rejects an existing destination. All export formats return `RESOURCE_UNAVAILABLE` for a live image with missing embedded bytes. A deleted image does not require the old bytes.

For replacement, redo import with `--replace --dry-run` and pass the resulting `change.replace_token` as `--confirm` with the same source and request ID. The token binds the room epoch, revision and input. A different revision requires a fresh preview. The new document becomes active and the old elements become tombstones. Prior extension metadata and embedded files remain in the exported document.

## PNG and SVG

Use `scene export --format png` or `scene export --format svg` with a new output path. The file is made from one authenticated room revision. The result includes dimensions and any approximations reported for that drawing. To reproduce, use the same room flags as above, seed a fresh room with `cmd/excalidraw-cli/testdata/core-render.excalidraw`, and export both formats. The loopback test uses the actual CLI and checks PNG dimensions and distinct shape, line, text, and image pixels. It also parses the SVG and verifies the label and exact embedded original PNG data.

The two formats share geometry for rectangular, diamond and elliptical shapes, frame edges, linear paths, arrowheads, text glyphs and embedded PNG/JPEG images. PNG is rasterized with 2× supersampling. SVG contains vector paths and local data URLs. Neither format fetches remote assets. Both preserve the drawing order, basic stroke and fill colors, and supported transforms. Text uses a built-in 5×7 display alphabet, maps lower case to upper-case geometry and reports unsupported characters with a visible substitute. Sketch roughness, pattern fills, specialized arrowheads, frame clipping, and browser font metrics have approximate or limited fidelity. Cropped images, unsupported visible element types and unsupported image MIME types produce an explicit error. Export limits bound decoded image dimensions and render size. Use `.excalidraw` when raw document and resource round-trip fidelity matters.


## Undo a tracked batch

```sh
excalidraw-cli scene apply --server "$relay" --invite-file "$invite_a" --input "$batch" --history "$history_a" --confirm room
excalidraw-cli scene undo --server "$relay" --invite-file "$invite_a" --history "$history_a" --id undo-node-request --confirm room
```

Use a separate private history path per Agent and room. A tracked batch records its inverse and exact encrypted proposal in this owner-only encrypted journal before sending the commit. The journal keeps the previous confirmed undo entry until it can reconcile the pending proposal with the receipt. If another process won a same-ID race, its receipt leaves the replaying process's earlier undo entry intact. A retry of a still-pending tracked batch uses the same sealed submission until the coordinator reports a result or rejects its stale head. Entries from older builds without proposal fingerprints cannot establish undo ownership. On platforms with kernel file locking, the history lock file stays in place and its lock is released on process exit. A live holder returns `HISTORY_BUSY`. Older lock directories have no owner evidence and also return `HISTORY_BUSY`.

Undo uses the latest tracked batch's receipt, gives restored elements new versions, and leaves unrelated changes intact. If another batch modified any affected element, undo returns a conflict. Undo of a frame change also checks the resulting membership links. It returns a conflict if a live member would lose its frame or if restored membership would point to a missing, deleted, or cyclic frame. Undo of a reorder checks the order observed immediately after the tracked batch. Preview writes neither a room revision nor a history file. A shared invite does not identify a person. Ownership for this CLI command is defined by access to the private local history file, which must stay with the original Agent. Only tracked `scene apply` batches enter that history. Resolve an unconfirmed tracked commit by its original request ID before moving on.

## Scope and limits

The coordinator stores only encrypted roots, capability hashes, and receipt metadata in server memory. One server instance holds up to 32 rooms and 256 committed requests per room, with a 1 MiB API request limit including JSON and encoding overhead, and up to 1,000 scene elements. A saturated coordinator rejects new work and keeps existing receipts. A server restart discards rooms and receipts, so old invites fail access rather than creating empty rooms. This slice uses one shared room capability and a room-wide request ID namespace. It provides room commit confirmation. Clients are trusted to construct semantically valid edits.

A1–A4 remain the Core target. The CLI covers synchronous join/status and independent reads, the element kinds and edit operations above, tombstones with reference cleanup, preview and room receipts, and preservation of seeded assets and unknown content. The foreground session serves membership and subscription while scene commands continue to authenticate each request independently. Remaining work includes keeping external bindings on copy, standalone binding and retargeting, broader compound geometry and layer behavior, durable recovery across coordinator restarts, browser-side collaboration and image transfer, browser render fidelity, and independent evaluations of the [English Skill](../skills/excalidraw-cli/SKILL.md) in both Agent runtimes. The original browser UI gate and the later mock review still apply. Browser adaptation, migration, browser receipts, dual runtime Skill evaluation, and independent verification are separate gates.
