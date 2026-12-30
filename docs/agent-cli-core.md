# Agent CLI Core

The Core CLI runs two independent CLI clients against an opt-in Agent room coordinator. Each invocation reads and decrypts the current room state. The existing browser and Socket.IO routes use the original relay. The coordinator does not attach to those routes.

## Reproduce on loopback

Run from the repository root with Go 1.26.11 available. The same command exercises the standalone bindings, retained and detached copies, atomic compound edits, rotated region reads, and original asset byte readback.

```sh
ASDF_GOLANG_VERSION=1.26.11 go version
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -v -run '^TestAgentRoomCLI$' ./cmd/excalidraw-cli
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -v -run '^TestAgentRoomGeometryP1$' ./cmd/excalidraw-cli
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 ./pkg/config ./pkg/server
```

The first test builds the actual CLI, runs the production HTTP handler on a loopback listener, launches separate CLI processes for A and B, and logs their arguments, exit codes, and JSON responses. It creates its own drawing and image. It exercises a verified empty room, then a seeded room where A adds named nodes, B discovers the node IDs and binds a labelled arrow, and A moves a node. It compares the two final reads and checks original content, the direction and geometry of the arrow, previews, duplicate requests, stale versions, missing access, a wrong key, and recovery after a dropped commit response. The editing checks continue in the same room and cover element kinds, geometry, style, frame membership, grouping, layer order, atomic rejection, tombstones, and replay after a later edit. The interchange checks cover repeated imports, file and reference collisions, preview and replace confirmation, export, copying bindings, and cross-agent undo conflicts.

## Observe an existing legacy room

The pinned browser fork uses Socket.IO for encrypted scene messages. Run this profile against its room relay using an owner-only invite file with the browser's `#room=…,…` fragment or full invite link. Pass the relay origin separately. Keep the link contents in the private file. The CLI connects to the relay using WebSocket with Engine.IO 4 and sends only the room ID in the join event. [Pinned browser invite](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/excalidraw-app/data/index.ts#L122-L152) · [Pinned peer messages](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/excalidraw-app/collab/Portal.tsx#L132-L170)

```sh
excalidraw-cli room join --legacy --server "$relay" --invite-file "$legacy_invite"
excalidraw-cli scene list --legacy --server "$relay" --invite-file "$legacy_invite" --timeout 10s --updates 2
excalidraw-cli scene get --legacy --server "$relay" --invite-file "$legacy_invite" --id "$element_id"
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -timeout=60s -v -run '^TestLegacyRoomCLI$' ./cmd/excalidraw-cli
```

Each command opens a new read-only observation. `--timeout` covers connection, initialization and requested observations. It defaults to five seconds and accepts 100 ms to 30 s. `scene list` and `scene get` can wait for up to 32 authenticated UPDATE frames after the first INIT. `observed_updates` counts those frames, including a frame whose versions lose reconciliation. `buffered_updates` counts the earlier UPDATE frames merged after the authenticated INIT. `first-in-room` and UPDATE alone leave the room `awaiting_initial`. An authenticated empty peer snapshot is `ready_empty`. A later peer INIT is ignored for this connection.

The observation retains native element IDs, JSON fields and versions. Larger versions win. At an equal version a deletion wins over a live element, and the lower nonce wins between elements with the same deletion status. Equal version and nonce keep the first accepted record. An accepted tombstone stays deleted for the observation. A complete set of unique fractional indices supplies draw order. Otherwise the CLI keeps initial scene order and appends newly observed IDs. Browser-local edits, index repair and deletions the peer has already dropped are outside the observed scene. Image references stay in the document. `asset_state: unavailable` identifies images whose bytes were unavailable on the legacy socket. The output includes missing file IDs and image IDs whose file reference is absent. [Pinned browser reconciliation](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/packages/excalidraw/data/reconcile.ts)

Responses identify `profile: legacy`, `observation_scope: peer_observation` and, when established, `source: scene_init`. An unreachable relay or a missing socket join returns `DISCONNECTED`. Timeout after the join event and before INIT returns `UNSYNCED` with exit 3. A validly shaped frame that fails authentication returns `KEY_REJECTED` with exit 4. With a silent peer, the CLI has no authenticated material to test the supplied key. A missing requested post-INIT observation returns `UNCONFIRMED` with exit 6. Size and frame budgets return `LIMIT_EXCEEDED` with exit 7. Limits include a 5 MiB WebSocket message, 16 MiB or 256 messages per observation, 32 pre-INIT update frames totaling at most 8 MiB, and at most 1,000 retained elements and 5 MiB of serialized elements.

`scene get` selects the exact case-sensitive native element ID from that same authenticated, reconciled observation. It returns `match.element` with its original JSON fields and `match.token` with the same value as the corresponding list token. It includes `match.bounds` where the supported geometry permits calculating finite bounds. Add `--include-deleted` to select tombstones. A missing ID or a hidden tombstone returns `RESOURCE_UNAVAILABLE` (exit 3) after observation. Image matches report `match.asset: unavailable` and retain their `fileId` when present. The response keeps observation-wide `asset_state` and missing-reference indicators. Use the separate `asset get` command to retrieve supported bytes from an explicitly configured store.

Legacy reads use no strict epoch, commit revision, local session journal or browser application receipt. Strict CLI commands keep their existing profile. The loopback test uses the product relay with an independent simulated browser peer and a loopback HTTP store. Pinned browser execution, deployed HTTP storage, strict browser adaptation and migration require separate verification.

### Legacy roster and subscription boundary

Use an existing browser room with a peer that can supply an authenticated INIT.

```sh
excalidraw-cli room members --legacy --server "$relay" --invite-file "$legacy_invite" --timeout 5s
excalidraw-cli room watch --legacy --server "$relay" --invite-file "$legacy_invite" --count 3
```

`room members` waits for a relay roster and an authenticated scene INIT. The `roster` identifies its source as `relay_room_user_change` and its identity scope as `anonymous_socket`. It reports the observed socket IDs and whether the command's temporary socket appears in the list. `scene_authenticated` describes the independent scene observation. A shared-key frame provides no authenticated mapping from its sender to a relay socket or Agent identity. A roster without authenticated INIT returns `UNSYNCED` (exit 3). An authenticated INIT without a roster returns `roster_state: unavailable` and `UNCONFIRMED` (exit 6). A failed frame authentication returns `KEY_REJECTED` (exit 4).

`room watch` keeps one read-only socket per connection and emits JSON lines. `snapshot` carries the authenticated initial document. `changes` carries the full reconciled document after an accepted change. `roster` carries an updated relay view when available. The command buffers up to 32 authenticated UPDATE frames and 8 MiB on each connection while awaiting INIT. It merges the buffered additions and tombstones into the initial document before emitting `snapshot` or `resynced`. Buffered frames do not count as post-INIT changes. A disconnect emits `gap: true` with no retained scene or roster. The command tries up to three reconnects for that gap and emits `resynced` only after a fresh authenticated INIT on the new socket. The new snapshot replaces the previous view. Each reconnect starts with an empty buffer, and a connection without INIT never publishes a scene. The relay provides no durable cursor or replay guarantee. Authentication errors and protocol limits terminate the watch.

Omit `--count` for continuous observation. A positive count stops after that many `changes` events. SIGINT (Ctrl-C) or SIGTERM cancels the watch, closes the socket, and returns exit 0 with a final `watch_stopped` JSON record. Keep consuming stdout to receive the terminal record. If the output pipe stays blocked during cancellation, the CLI exits 0 after a short grace period and the stream can end without that record. `--timeout` defaults to five seconds and bounds initialization on each connection. The watch limits each WebSocket frame to 5 MiB and each one-minute connection window to 4,096 frames or 64 MiB. One-shot reads retain their original observation budgets. The loopback tests cover anonymous roster, cold start, socket interruption, fresh INIT, multiple updates and cancellation without sending a scene write.

```sh
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -v -run '^TestSocketIO(Rooms|Disconnect)$' ./pkg/server
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -v -run '^TestLegacyRoomCLI$/^(get_observed_element|members_and_watch)$' ./cmd/excalidraw-cli
```

### Preview and observe a legacy edit

```sh
excalidraw-cli scene apply --legacy --server "$relay" --invite-file "$legacy_invite" --input batch.json --dry-run
excalidraw-cli scene apply --legacy --server "$relay" --invite-file "$legacy_invite" --input batch.json \
  --confirm peer --attempt-dir "$private_attempt_dir"
```

Use the `tokens` from the last `scene list --legacy` for existing targets and their binding dependencies. Each preview and send rechecks an authenticated INIT on a new connection. A batch can contain up to 16 operations, including rectangle, diamond or ellipse creation, movement of existing ungrouped and unframed nodes of those types, straight arrows, text and verified image placement. The planner uses Core stable IDs, version checks and geometry. It requires a valid reference graph and unique usable layer indices, refuses unknown live element kinds and scenes with unresolved image resources, and refuses an INIT preceded by scene updates. New records append valid layer indices in batch order within the supported length. Preview returns `PREVIEW` without sending or reserving the request.

- A free straight arrow uses `op: "arrow"`, `id`, `x`, `y` and exactly two distinct local `points`. A bound arrow uses `id`, `start` and `end` with two distinct ungrouped, unframed rectangle, diamond or ellipse targets. Core geometry computes the route and writes the original element IDs into the forward and reverse bindings.
- Standalone text uses `op: "text"`, `id`, `text`, `x` and `y`. A label uses `id`, `text` and `container` for an ungrouped, unframed node or ordinary straight arrow that has no label. The planner positions the label and adds the reciprocal references.
- Use an earlier operation's local handle for a new endpoint or container. Use the native ID and its current `expect` token for an existing endpoint or container. A missing or stale token conflicts before the send. The planner rejects unsupported operation fields, locked targets and invalid geometry. Frame edits, deletion, replacement and rebinding existing arrows are outside this slice.

A write requires `--confirm peer` and one existing owner-only attempt directory shared by the local actors using that room. Before attempting one reliable `SCENE_UPDATE`, the CLI stores an exclusive claim for the room and request ID in that directory. Keep the claim and use the same directory for retries. An existing claim returns `UNCONFIRMED` without sending. A local claim records an attempt boundary. It carries no scene data or room key. The default deadline is 25 seconds for apply and five seconds for preview. The send contains just the affected elements.

The CLI requires a relay roster containing itself and exactly one other participant. It reports the other socket as `roster_peer`. `OBSERVED` requires one fresh authenticated frame after the send with the affected IDs, versions, geometry, text and both directions of the bindings. An exact encrypted echo, a subset of the affected records, or a frame missing a forward or reverse link does not qualify. A known newer competing effect or deletion returns a conflict when the evidence suffices. A timeout, disconnect or roster change after the send returns `UNCONFIRMED` with the original request ID. The relay does not authenticate the sender's identity inside a broadcast against the room roster. The result is a shared-key peer observation. It carries no strict commit, browser application receipt or guarantee of atomic application at the peer. Read the room again and reconcile the outcome before a new intentional edit. Browser rendering and real multi-client behavior require separate verification. [Pinned reliable browser broadcast](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/excalidraw-app/collab/Portal.tsx#L78-L94).


### Read a persisted scene without a peer

Use `--source storage` with an explicit trusted `--storage-origin` to select the pinned self-hosted HTTP snapshot. This mode needs a private legacy invite and does not contact the relay. With the default peer source, supplying a storage origin for export or asset reads still requires a live INIT.

```sh
excalidraw-cli scene list --legacy --source storage --storage-origin "$storage_origin" --invite-file "$invite"
excalidraw-cli scene get --legacy --source storage --storage-origin "$storage_origin" --invite-file "$invite" --id "$element_id" --include-deleted
excalidraw-cli asset get --legacy --source storage --storage-origin "$storage_origin" --invite-file "$invite" --id "$file_id" --output original.png
excalidraw-cli scene export --legacy --source storage --storage-origin "$storage_origin" --invite-file "$invite" --output archive.excalidraw
```

The CLI reads `GET /api/v2/rooms/{room}`, opens the pinned AES-GCM frame locally, and validates the UTF-8 element array. It retains the stored order, native IDs, bindings, tombstones, unknown fields and file references. The HTTP body is limited to 5 MiB and the document to 1,000 elements. The invite and room key stay local. The storage origin must be HTTPS or literal loopback HTTP. Redirects are refused. Each storage-only invocation has one `--timeout` budget for HTTP requests and response bodies, including the scene read, image reads, and the export recheck where applicable. The default is five seconds and explicit values range from 100 ms to 30 s.

An authenticated result has `source: http_storage` and `observation_scope: storage_snapshot`. An authenticated array with no live elements reports `ready_empty`. A missing object or successful response with no body returns `UNSYNCED` and `state: storage_missing`. Failed authentication returns `KEY_REJECTED`. Malformed documents return `INVALID_INPUT`, and bounds failures return `LIMIT_EXCEEDED`. The stored scene counter is a framing field and carries no commit or freshness guarantee. A storage read has no live update stream, accepts no `--updates`, and may lag current peers. Apply and upload retain their peer requirements.

A direct asset read still requires a live image reference in the authenticated snapshot. Missing references or file bytes return `RESOURCE_UNAVAILABLE`. The archive samples the persistent scene again after preparing files and publishes only if the ordered records agree. This check does not freeze the scene and assets atomically. The existing file envelope, image limits and exclusive artifact publication rules apply.

### Read image bytes from the pinned HTTP storage profile

```sh
excalidraw-cli asset get --legacy --server "$relay" --invite-file "$legacy_invite" \
  --storage-origin "$storage_origin" --id "$file_id" --output original.png
```

Supply a trusted storage origin such as `http://127.0.0.1:8081` for a loopback fixture or an HTTPS origin for a deployment. Use the image's original `fileId` from `scene list --legacy`. The command authenticates a fresh peer INIT and requires a live image to reference the requested ID before sending `GET /api/v2/files/{id}`. The pinned self-hosted configuration supplies the `/api/v2` prefix. A file ID is one bounded ASCII path segment. Redirects, storage URL paths supplied by the caller, and URLs inside the drawing cannot select another destination. The invite and the room key remain local. [Pinned deployment](https://github.com/alswl/excalidraw-collaboration/blob/267440c4a36eccbcff159528064eefbbfa3e717b/basic/docker-compose.yaml) · [HTTP file load](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/excalidraw-app/data/httpStorage.ts#L190-L233)

The reader supports the pinned version-2 file envelope with version-1 big-endian chunk framing, a per-file IV, AES-GCM and pako-compatible zlib. It checks the authenticated metadata's file ID, validates PNG or JPEG against the declared data URL and MIME type, and writes the decoded original bytes to a new owner-only file. The response reports `id`, `mime_type`, `bytes` and `sha256`. The SHA-256 covers the stored raster bytes. It is separate from the opaque browser file ID. The peer-mode storage request has a five-second limit. Each file has a 4 MiB HTTP body limit and a 3 MiB data URL limit inside the bounded decompressed envelope. Image decoding is limited to 4,096 per side and 8,000,000 pixels. [File metadata and data URL](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/excalidraw-app/data/FileManager.ts#L191-L230) · [Envelope encoding](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/packages/excalidraw/data/encode.ts#L294-L376)

A missing reference or storage object returns `RESOURCE_UNAVAILABLE`. Failed file authentication returns `KEY_REJECTED`. An authenticated metadata ID mismatch returns `CONFLICT`. Malformed framing, unsafe IDs, bad data URLs and MIME mismatches return `INVALID_INPUT`. Bounds failures return `LIMIT_EXCEEDED`, and unsupported envelopes, raster formats and redirects return `UNSUPPORTED_PROFILE`. The command requires explicit storage configuration. For `asset get --source storage`, `source: http_storage` identifies the selected source and `scene_authenticated` states whether its scene was verified. A missing scene returns `state: storage_missing`. After scene authentication, `asset_state` distinguishes `not_referenced`, `storage_missing`, `unverified`, and `verified`. HTTP 404 and 410 report a missing file. An authenticated file envelope with an empty data URL or zero image bytes returns `INVALID_INPUT` with `asset_state: unverified`. A failed read leaves the output path untouched. The default legacy scene reads remain peer observations with image references and missing-byte indicators. Retrieving an asset is independent of browser rendering and neither path rewrites the room.

### Archive a legacy room with its live images

```sh
excalidraw-cli scene export --legacy --server "$relay" --invite-file "$legacy_invite" \
  --storage-origin "$storage_origin" --output archive.excalidraw
```

This read-only archive preserves the observed element order, native IDs, bindings, tombstones and unknown JSON fields. For each distinct live image `fileId`, explicitly supply the trusted HTTP storage origin. The CLI authenticates the stored envelope, checks the file ID and raster MIME, and embeds the original PNG or JPEG bytes along with authenticated file metadata. It uses the verified data URL and canonical file fields from the envelope. Tombstones retain their references and need no image download. Omit the storage origin for scenes without live images. The legacy export supports `excalidraw` format.

In the default peer mode, the CLI acquires authenticated INIT observations before and after preparing the files. It publishes only when the ordered element records agree. The response includes both element fingerprints. A changed scene returns `CONFLICT` with `archive_state: scene_changed`. Missing live image bytes, failed authentication, limits, and an occupied output path also stop publication. Output uses an owner-only file and exclusive publication. The archive must fit the encrypted strict room creation request so it can be used with the existing `room create --seed` command in a separate new strict room. The default five-second timeout applies to each observation and to the bounded storage phase.

Matching observations describe the sampled scene. The legacy protocol provides no atomic freeze across scene and file reads, and the archive cannot recover history that peers did not supply. Use a separately authorized handoff for any migration or writes to a room.

```sh
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -timeout=45s -v -run '^TestLegacyRoomCLI$/^archive_verified_scene$' ./cmd/excalidraw-cli
```

### Upload and place an image in a legacy room

```sh
excalidraw-cli asset add --legacy --server "$relay" --invite-file "$legacy_invite" \
  --storage-origin "$storage_origin" --id image-stage --input ./image.png \
  --confirm storage --attempt-dir "$private_attempt_dir"
```

The command takes a local PNG or JPEG and authenticates a fresh peer INIT before accessing storage. It applies the reader's raster, data URL and envelope bounds. The CLI allocates a random 160-bit file ID and writes a durable private claim for the room and request before contacting storage. The claim contains the origin, proposed file ID, MIME type, byte count and SHA-256. Keep claims in the same owner-only directory across invocations. An existing upload claim blocks another attempt for that request. Upload and scene claims use separate namespaces.

An exact HTTP 404 at `GET /api/v2/files/{id}` is required before one `PUT` of the encrypted envelope to that path. No redirects are followed. The pinned backend unconditionally sets the ID and provides no atomic create-only condition. The random ID and preflight avoid knowingly replacing an object. They leave a race with another writer to that path. The CLI reports `VERIFIED` only after a subsequent GET authenticates the envelope and matches the ID, MIME type and original bytes. An interrupted upload or missing readback returns `UNCONFIRMED` and retains the claim. Conflicting bytes and authentication failures also retain the claim. Unverified results expose no file ID for use in a scene. The CLI sends no retry or cleanup request. [Pinned file controller](https://github.com/alswl/excalidraw-storage-backend/blob/v2023.11.11/src/files/files.controller.ts) · [Pinned storage service](https://github.com/alswl/excalidraw-storage-backend/blob/v2023.11.11/src/storage/storage.service.ts)

To place the image, include an operation like `{"op":"image","id":"picture","fileId":"<verified-id>","x":20,"y":30,"width":80,"height":60}` in a scene batch.

```sh
excalidraw-cli scene apply --legacy --server "$relay" --invite-file "$legacy_invite" \
  --storage-origin "$storage_origin" --input "$batch" \
  --confirm peer --attempt-dir "$private_attempt_dir"
```

Supply the same explicit storage origin for preview and apply. Each invocation independently authenticates all live image references from INIT and all file IDs the batch would place before planning or sending. A batch can read up to eight distinct files and 8 MiB of decoded bytes. The scene update carries element records with the verified file IDs and saved status. It preserves unrelated elements and sends no image bytes over the relay. `VERIFIED` describes storage. `OBSERVED` requires a separate authenticated peer frame containing the placed image reference and the expected element state. Browser rendering, a strict room commit, and continued storage availability require separate evidence.

## Run the CLI

For a versioned executable, follow the installation steps below. Use `excalidraw-cli -h`, `excalidraw-cli scene --help`, or `excalidraw-cli scene apply --help` for text help. Normal command results stay on stdout as JSON, including failures. Argument diagnostics go to stderr and omit argument values. Start the existing Go server with the process-scoped `AGENT_ROOM_CREATE_TOKEN_FILE` set to a private regular file containing a random 32-byte token encoded as unpadded base64url. With the option unset, the coordinator routes are disabled. For local use set the CLI server URL to the loopback IP and the server's configured port. Remote CLI endpoints require HTTPS.

```sh
excalidraw-cli room create --server "$relay" --create-token-file "$provision_file" --invite-out "$invite_a"
excalidraw-cli room join --server "$relay" --invite-file "$invite_b"
excalidraw-cli scene list --server "$relay" --invite-file "$invite_b"
excalidraw-cli scene apply --server "$relay" --invite-file "$invite_a" --input "$batch" --dry-run
excalidraw-cli scene apply --server "$relay" --invite-file "$invite_a" --input "$batch" --confirm room
excalidraw-cli request status --server "$relay" --invite-file "$invite_a" --id node-request
```

Use an explicit private invite copy for the second client. Creation stages the mode-`0600` invite in a private `.agent-invite-*` directory beside the requested path before submitting the encrypted room. A definitive rejection discards the staged credential and reports `invite_state: rejected`. Success and unknown results publish via a no-clobber hard link. An unknown result reports `invite_state: pending`. If the requested path becomes occupied, its contents are preserved. On rejection the conflict reports `invite_state: retained` for that existing path. Otherwise a publication failure reports the staged credential under `invite_recovery_path`. Use `room status` on the published or staged file to recover a committed room. If the process exits before publishing, a private staged `invite` may remain beside the requested path. The invite binds to the specified server origin and carries both the room capability and the locally used scene key. Keep provisioning and invite files out of served directories and shared evidence. The CLI rejects group/world-readable credential files. A room can start empty or use `room create --seed` to load one local document including its embedded files.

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

## Scope strict requests to a joined Agent

Pass the private file created by `room join --session-out` as `--session-file` on strict `scene apply`, `scene undo` and `request status`. Use a separate session file and history for each Agent. A joined identity owns its request IDs, stable element allocation and encrypted outcomes for the room epoch. Reusing that identity and request ID with the same intent recovers the original result. A different intent is rejected. Presence lease expiry does not change the actor identity. Explicit leave revokes its scoped access.

```sh
excalidraw-cli scene apply --server "$relay" --invite-file "$invite" --session-file "$session" \
  --input "$batch" --confirm room --history "$history"
excalidraw-cli request status --server "$relay" --invite-file "$invite" --session-file "$session" --id "$request"
excalidraw-cli room reconnect --server "$relay" --invite-file "$invite" --session-file "$session" \
  --request-id "$request" --request-scope actor
```

Without a session file, requests use the existing room ledger. Reconnect defaults to `--request-scope room` for existing callers. Select `actor` explicitly to recover a session request. The CLI never searches another namespace when an outcome is missing. Existing request records and undo journals remain room-scoped. An actor history is bound to that actor. Asset staging and document import retain their existing room-scoped commands. Both scopes edit the same canvas.

For a session-scoped conditional edit, a token conflict with element details is finalized against the exact authenticated head. The coordinator retains the encrypted conflict under that actor and request ID. It checks both the revision and the encrypted head hash under the room lock. Recording the decision leaves the scene, revision and presence stream unchanged. Apply, actor status and actor reconnect return exit 5 with `decision: rejected`, `checked_revision` and the original `conflict`. A lost response can be recovered with the same actor and request. An unreadable or absent decision remains `UNCONFIRMED`. Preview failures and transport failures before the decision is stored leave no rejection record. A head that moved during finalization must be checked again.

The actor rejection path applies to new actor-scoped requests. Existing room-scoped status results, Agent defaults and browser-origin receipts keep their existing formats and behavior. The actor endpoint stores decisions in the same bounded in-memory ledger as actor commits. Rejected decisions have a separate authenticated outcome context and cannot serve as application receipts.

## Confirm an edit at a named browser target

Use this confirmation scope in a strict room with a cooperating target already provisioned by the operator for the room and epoch. Pass the target's nonsecret, case-sensitive name using 1–64 ASCII letters, digits, underscores or hyphens. The CLI uses the existing private Agent invite. The target bearer stays with the target.

```sh
excalidraw-cli scene apply --server "$relay" --invite-file "$invite" --input "$batch" --dry-run
excalidraw-cli scene apply --server "$relay" --invite-file "$invite" --input "$batch" \
  --confirm browser --browser-target "$target" --timeout 5s
excalidraw-cli request status --server "$relay" --invite-file "$invite" --id "$request" \
  --browser-target "$target" --timeout 5s
```

The application check defaults to five seconds when `--timeout` is omitted. An explicit timeout must be 100 ms through 30 seconds. The deadline starts after obtaining the room commit receipt. Exit 0 with `confirmation: browser` requires an authenticated report from the named target for the exact recorded request and commit. The room commit remains in `receipt`. Within `browser_confirmation`, `state: confirmed` records the application result and `assets` records the target's authenticated resource status.

The CLI requires an authenticated `assets: ready` report when the recorded operation carries file IDs or the exact committed canvas has a live image. If it cannot verify that the exact commit needs no assets, including after the head advances, it still requires `ready`. An authenticated report that says assets are unavailable leaves the application unresolved. A previously retained exact-head report can still confirm that commit after the head advances. The CLI draws no conclusion about the target's current canvas or browser paint from that historical receipt.

On absent, mismatched or insufficient evidence, expect exit 6 and `UNCONFIRMED`, with the original `request_id`, the known room `receipt` and `confirmation: room`. Keep that request ID and query `request status` with the same browser target. The status command makes only reads and can verify a report received later. A report first attempted after a newer head takes over remains unresolved under this protocol.

The existing `--confirm room`, dry-run and legacy workflows remain available. This confirmation scope applies to strict `scene apply` and read-only `request status`. The loopback test uses a synthetic target. Real browser application and rendering require separate verification.

For a session-scoped edit, use the same `--session-file` when querying a named target. The target reads `/browser/{target}/actor-applications/head` below the strict room route and uses `/browser/{target}/actor-applications/{actor}/requests/{request}` to publish evidence for that exact head. The encrypted evidence binds the actor separately from the observer. The original room-scoped Agent and browser-writer application endpoints retain their own namespaces.

```sh
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -timeout=45s -v -run '^TestBrowserConfirmationCLI$' ./cmd/excalidraw-cli
```

## Install and keep a session online

From a clean checkout with Go 1.26.11 available, install the CLI with the project's `VERSION` file and the current Git commit. This uses the same version and commit linker variables as the Makefile. The version follows the repository's `<VERSION>-<short commit>` convention and the commit field carries the full SHA.

```sh
commit=$(git rev-parse HEAD)
cli_version="$(cat VERSION)-$(git rev-parse --short HEAD)"
version_package=github.com/alswl/excalidraw-room-go/pkg/version
cli_ldflags="-X $version_package.Version=$cli_version -X $version_package.Commit=$commit"
ASDF_GOLANG_VERSION=1.26.11 go install -ldflags "$cli_ldflags" ./cmd/excalidraw-cli
excalidraw-cli version
excalidraw-cli --help
```

If the Go binary directory is outside your PATH, invoke the installed binary by its full path. For a work-directory binary, use the same `cli_ldflags` with `go build -ldflags "$cli_ldflags" -o ./excalidraw-cli ./cmd/excalidraw-cli`.

Use a distinct private session file for each Agent. The invite remains a separate credential. Joining without a session path still verifies and reads the room without advertising presence.

```sh
excalidraw-cli room join --server "$relay" --invite-file "$invite_a" --session-out "$session_a"
excalidraw-cli session serve --server "$relay" --invite-file "$invite_a" --session-file "$session_a"
excalidraw-cli room members --server "$relay" --invite-file "$invite_b"
excalidraw-cli room reconnect --server "$relay" --invite-file "$invite_a" --session-file "$session_a" --request-id node-request
excalidraw-cli room leave --server "$relay" --invite-file "$invite_a" --session-file "$session_a"
```

`session serve` and `room watch` are the same foreground command. They renew a 15-second lease and emit JSON lines for the initial snapshot and batches of presence or committed revision events. `--count N` stops after N change batches. SIGINT (Ctrl-C) or SIGTERM cancels in-flight requests and reconnect waits, then returns exit 0 with a final `watch_stopped` JSON record. A blocked stdout pipe gets the same bounded shutdown as legacy watch. Leave explicitly or let the lease expire. Explicit leave ends that session ID. Create a fresh private session file to join again. An expired lease can reconnect with the original file within the live epoch. Member IDs represent leases rather than user identities. The room retains up to 256 session IDs and the latest 128 events. If a cursor falls outside retention or the subscription goes offline, the next snapshot carries a gap flag. Authenticated scene reads remain available in separate CLI invocations.

On an explicit compare-and-swap rejection, the client can reread and recheck the original element preconditions up to twice. Different-object writes can both commit. A stale or same-object loser returns a conflict. A transport failure before or after submitting a write returns `UNCONFIRMED`; resolve it with the original request ID. An identical in-epoch replay receives the original receipt or submits the still-uncommitted intent against a fresh snapshot. Reconnect with a request ID returns `UNCONFIRMED` when the old room or its outcome cannot be established. A restarted in-memory coordinator cannot supply old results.


### Editing operations

Use keys from the most recent `scene list` in `expect`. Tokens cover existing targets and the binding, group, frame, and order dependencies of a batch. Sending the entire token map is valid. Preview includes the version tokens of the dependencies it actually checked. Operations in the same batch can refer to earlier creation handles. The service compares the room head at commit. A newer head returns `HEAD_MOVED`, and a stale token returns `CONFLICT` with expected and current values. Read again before planning a new request.

| Command in `ops` | Inputs and effect |
| --- | --- |
| `rectangle`, `diamond`, `ellipse`, `frame` | Use `x`, `y`, `width`, `height`. Frames accept an optional `text` name. |
| `line`, `polyline`, `freedraw` | Use `x`, `y`, and relative `points` pairs. A line has two points. Freehand accepts optional per-point `pressures` in the range 0–1. |
| `arrow` | Bind both endpoints with `start` and `end` on nodes, or use `x`, `y`, and two points for an unbound arrow. |
| `bind`, `unbind` | Use an existing source `id` and `slot` of `start`, `end`, or `container`. Bind takes a `target` and replaces a prior binding for that slot. Unbind leaves the other slot intact. |
| `text`, `set-text` | Use `text` and either a position or a node or arrow `container` at creation. Edit existing text with `set-text`. An edit without a width preserves the stored width of text with `autoResize: false`. |
| `image` | Use a position, dimensions and `fileId` from the existing document's embedded files. Image creation uses the preserved asset bytes. |
| `move`, `resize`, `rotate` | Use absolute `x`/`y`, `width`/`height`, or `angle` in radians. Bound arrows and text follow their geometry dependencies. Moving a frame translates its live members, including descendants of nested frames. Bound arrows and labels follow the same atomic change. |
| `style`, `lock`, `unlock` | A `style` object can set stroke and fill color, fill and stroke style, stroke width, roughness, opacity, and text font size, font family, or alignment. Use `unlock` before editing locked elements. |
| `group`, `ungroup`, `layer` | Group two or more elements in `members`. Include all live roots of any existing group touched by the selection and supply current tokens for them and their bound labels. A partial group selection returns `CONFLICT`. Use the returned group ID to ungroup. Layer moves an element and its reciprocal bound label together using `direction` of `front`, `back`, `forward`, or `backward`. |
| `group-move`, `group-resize`, `group-rotate`, `group-layer` | Use the group ID and its exact current root `members` list. Reciprocally bound labels are included automatically and can also be listed explicitly. Supply tokens for the labels. Move takes `x` and `y` displacement, resize takes a uniform `scale`, and rotate takes an `angle` delta in radians. Resize and rotate use the geometry center unless supplied an explicit `x` and `y` pivot. Layer moves the selected block and keeps its relative order within its immediate parent. |
| `copy` | Supply selected element IDs in `members` and an operation handle in `id`. Optional `x`/`y` are displacement, with a default of 20 on each axis. Copies get fresh IDs and groups and retain existing file IDs. Internal bindings, labels and frames are remapped. `external: "detach"` is the default. `external: "retain"` keeps valid outgoing arrow endpoints and frame membership. A retained endpoint adds only its new reciprocal binding to the existing target. An occupied external text container rejects the copy. External objects referring into the selection stay attached to their original targets. |
| `set-frame`, `delete` | Set a frame ID in `frame`, or omit it to detach. Delete creates a tombstone, removes live references, tombstones owned labels, detaches only affected arrow endpoints, and clears frame membership when deleting a frame. |

### Standalone binding and compound edits

A batch can bind or retarget an existing element without creating it. This example retargets the end of a straight arrow and detaches its start. Replace the example IDs and tokens with the values from the current scene.

```json
{
  "protocol": 1,
  "id": "retarget-review",
  "expect": {
    "review-arrow": "arrow-token",
    "old-node": "old-node-token",
    "new-node": "new-node-token",
    "start-node": "start-token",
    "arrow-label": "label-token"
  },
  "ops": [
    {"op": "bind", "id": "review-arrow", "slot": "end", "target": "new-node"},
    {"op": "unbind", "id": "review-arrow", "slot": "start"}
  ]
}
```

Known shape, image, standalone text, and frame endpoints need usable bounds. Moving a bound endpoint or independently retargeting it checks both relation directions and refreshes its label. Text can attach to a node or an arrow with an empty label slot. Folded routes retain their world-space interior turns and imported rotated arrows retain their angle. Elbow edits preserve segment headings and fixed segments and may slide an adjacent corner to keep the route orthogonal. Close targets reduce the arrow's endpoint gaps as needed to leave a positive segment. A route that reverses a folded segment, overlaps an endpoint shape, or would displace a fixed elbow segment returns a conflict before any change is committed. Routes with editor-specific special elbow endpoints also return a conflict. [Pinned elbow representation](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/packages/excalidraw/element/types.ts).

Single-element layer edits place the container immediately before its bound label in scene order, which supplies draw order to the Core PNG and SVG renderers. Crossed elements keep their stored fields and version tokens. The moved block clears any existing fractional indices. Browser ordering still requires its compatibility review. The loopback geometry test checks label visibility in both exports, folded, elbow, and rotated edit results from two CLI processes, and atomic rejection for overlapping targets.

Compound transforms run in one batch. They retain frame and group membership, update attached straight arrows and label centers, and keep unrelated elements in place. Bound text inherits its container’s group stack at creation or binding, changes with the container when grouped or ungrouped, and clears inherited groups when detached. Bound text stays upright and scales with its selected container. Default group pivots use the union of the same geometry bounds returned by scene inspection, including rotated ellipses, diamonds, and point paths. A group resize is uniform so rotated members avoid shear, and a group containing a frame cannot rotate. A group move expands selected frames to their live members and translates each element once, including members also selected explicitly. The frame closure requires tokens for members, bound labels, affected connectors, and their other endpoints. Internal routes move rigidly. A connector crossing the selection boundary is routed against the final target positions. The batch rejects locked dependents and crossings that have no valid route under the current geometry rules. Frame membership follows stored references. The operation does not infer membership from overlap with a frame boundary. [Pinned editor drag behavior](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/packages/excalidraw/element/dragElements.ts#L57-L99). Layer operations preserve the selected block's internal order and check affected neighbors. A nested group with inconsistent immediate parents returns a conflict.

Successful mutations return `COMMITTED` with a room receipt. On a submit, the coordinator uses HTTP 201 for a first commit and HTTP 200 for a replay. Both return the recorded receipt and the fingerprint of the exact encrypted proposal that landed. The CLI reports the fingerprint as `receipt.proposal` and replay as `repeated: true`. A lost receipt returns `UNCONFIRMED` and exit 6. Query the original request ID before retrying. During the same live epoch, an identical request returns its prior receipt and first committed change, including generated element, group, copy, and file mappings. Request status and reconnect return that same change. The coordinator stores the encrypted change with the accepted root in one commit and clients authenticate it against the request ID, intent digest, epoch, revision, and exact proposal fingerprint. A changed intent under that ID is rejected. Older receipt entries without an encrypted change still return their original receipt. Exits 2, 3, 4, 5, and 7 report invalid input, unavailable state/profile, key/access failure, conflict or attempted edits of a tombstone, and I/O/size limits respectively.

## Inspect elements and stage assets

```sh
excalidraw-cli scene get --server "$relay" --invite-file "$invite_a" --id "$element_id"
excalidraw-cli scene query --server "$relay" --invite-file "$invite_a" --region 0,0,500,400
excalidraw-cli asset add --server "$relay" --invite-file "$invite_a" --id stage-diagram --input image.png --dry-run
excalidraw-cli asset add --server "$relay" --invite-file "$invite_a" --id stage-diagram --input image.png --confirm room
excalidraw-cli asset get --server "$relay" --invite-file "$invite_b" --id "$file_id" --output original-image.png
```

Region coordinates are `minX,minY,maxX,maxY`. Queries intersect rotated element geometry bounds in scene order, excluding stroke and export padding. Get and query exclude tombstones by default. Use `--include-deleted` to inspect them explicitly. The legacy `scene list` response continues to return the entire document. Each inspection includes its token and reports whether a referenced image is available.

Asset add validates local PNG or JPEG data and stages the original bytes in the encrypted scene. Preview and confirmed replay report the same `file_id`. Use that ID when creating an image element. Asset get returns embedded original bytes, including files already present from scene import, and refuses to overwrite the output. No asset command fetches remote content.

## Import, export, and replacement

```sh
excalidraw-cli scene import --server "$relay" --invite-file "$invite_a" --id merge-one --input drawing.excalidraw --dry-run
excalidraw-cli scene import --server "$relay" --invite-file "$invite_a" --id merge-one --input drawing.excalidraw --confirm room
excalidraw-cli scene export --server "$relay" --invite-file "$invite_b" --output readback.excalidraw
```

Merge allocates fresh IDs on element, group, and file collisions and updates their known references. Ambiguous duplicate IDs inside the input or invalid known references are rejected before commit. Live frame memberships must point to live frames and be acyclic. Known text and arrow bindings must use compatible live targets and match their reverse bindings. Tombstones retain historical links whose targets exist in the source. During import, unresolved historical links are cleared rather than bound to destination elements or files with matching IDs. Missing resources for incoming live images still reject the merge. Binding types follow the [pinned editor](https://github.com/alswl/excalidraw/blob/704168cd6d1759b6393c827e2182dad71a2ac5ac/packages/excalidraw/element/typeChecks.ts). Original embedded data URLs are retained without resampling. Existing metadata stays active on merge and colliding source metadata is retained under an import-specific key. Unknown element and file fields remain opaque. Export writes an owner-only snapshot to a new path and rejects an existing destination. All export formats return `RESOURCE_UNAVAILABLE` for a live image with missing embedded bytes. A deleted image does not require the old bytes.

For replacement, redo import with `--replace --dry-run` and pass the resulting `change.replace_token` as `--confirm` with the same source and request ID. The token binds the room epoch, revision and input. A different revision requires a fresh preview. The new document becomes active and the old elements become tombstones. Prior extension metadata and embedded files remain in the exported document.

## PNG and SVG

Use `scene export --format png` or `scene export --format svg` with a new output path. The file is made from one authenticated room revision. The result includes dimensions and any approximations reported for that drawing. To reproduce, use the same room flags as above, seed a fresh room with `cmd/excalidraw-cli/testdata/core-render.excalidraw`, and export both formats. The loopback test uses the actual CLI and checks PNG dimensions and distinct shape, line, text, and image pixels. It also parses the SVG and verifies the label and exact embedded original PNG data.

The two formats share geometry for rectangular, diamond and elliptical shapes, frame edges, linear paths, arrowheads, text glyphs and embedded PNG/JPEG images. PNG is rasterized with 2× supersampling. SVG contains vector paths and local data URLs. Neither format fetches remote assets. Both preserve the drawing order, basic stroke and fill colors, and supported transforms. Text uses a built-in 5×7 display alphabet, maps lower case to upper-case geometry and reports unsupported characters with a visible substitute. Sketch roughness, pattern fills, specialized arrowheads, frame clipping, and browser font metrics have approximate or limited fidelity. Cropped images, unsupported visible element types and unsupported image MIME types produce an explicit error. Export limits bound decoded image dimensions and render size. Use `.excalidraw` when raw document and resource round-trip fidelity matters.


## Undo a tracked batch

```sh
excalidraw-cli scene apply --server "$relay" --invite-file "$invite_a" --input "$batch" --history "$history_a" --confirm room
excalidraw-cli scene undo --server "$relay" --invite-file "$invite_a" --history "$history_a" --id undo-node-request --confirm room
```

Use a separate private history path per Agent and room. Supply `--history` when committing a batch. A dry run rejects that option. A tracked batch records its inverse and exact encrypted proposal in this owner-only encrypted journal before sending the commit. The journal keeps the previous confirmed undo entry until it can reconcile the pending proposal with the receipt. If another process won a same-ID race, its receipt leaves the replaying process's earlier undo entry intact. A retry of a still-pending tracked batch uses the same sealed submission until the coordinator reports a result or rejects its stale head. Entries from older builds without proposal fingerprints cannot establish undo ownership. On platforms with kernel file locking, the history lock file stays in place and its lock is released on process exit. A live holder returns `HISTORY_BUSY`. Older lock directories have no owner evidence and also return `HISTORY_BUSY`.

Undo uses the latest tracked batch's receipt, gives restored elements new versions, and leaves unrelated changes intact. If another batch modified any affected element, undo returns a conflict. Undo of a frame change also checks the resulting membership links. Undo of a translation rejects later membership changes and changes to recorded geometry dependencies. It returns a conflict if a live member would lose its frame or if restored membership would point to a missing, deleted, or cyclic frame. Undo of a reorder checks the order observed immediately after the tracked batch. Preview writes neither a room revision nor a history file. A shared invite does not identify a person. Ownership for this CLI command is defined by access to the private local history file, which must stay with the original Agent. Only tracked `scene apply` batches enter that history. Resolve an unconfirmed tracked commit by its original request ID before moving on.

## Scope and limits

The coordinator stores encrypted roots and outcomes, capability hashes, and receipt metadata in server memory. One server instance holds up to 32 rooms and 256 committed requests per room, with a 1 MiB API request limit including JSON, the encrypted outcome in a commit, and encoding overhead, and up to 1,000 scene elements. The coordinator caps retained encrypted outcomes at 32 MiB total. A saturated coordinator rejects new commits that would exceed these limits and keeps existing receipts and results available for replay. A server restart discards rooms and receipts, so old invites fail access rather than creating empty rooms. This slice uses one shared room capability and a room-wide request ID namespace. It provides room commit confirmation. Clients are trusted to construct semantically valid edits.

## v1 acceptance boundaries

| Area | Pure Agent evidence and remaining work |
| --- | --- |
| A1 Room lifecycle | Private invites, authenticated initial state, join/leave, lease presence, subscriptions, and live-epoch reconnect/replay are exercised on loopback. The foreground session polls the opt-in coordinator. Legacy browser room join and room initialization through Socket.IO remain part of browser compatibility. Coordinator restart discards in-memory rooms and receipts. |
| A2 Editing | All v1 element kinds have creation paths. The local CLI covers individual and grouped geometry, binding/retargeting, managed copies, deletion, preview, deduplication and tracked undo. Outstanding geometry includes special elbow endpoint editing and compound transforms of directly selected complex connectors, non-uniform compound resizing, frame-child behavior during resize, and browser-equivalent compound layering. Undo tracks `scene apply` batches that opt into the private history; standalone import and asset staging have no history entry. |
| A3 Interchange | Merge, explicit replace, source asset retention, PNG/JPEG staging, asset readback, and PNG/SVG output are exercised in the pure Agent flow. Other embedded image types can round-trip in `.excalidraw`. The PNG/SVG approximations above remain visible and browser-side image transfer and visual parity require their own checks. |
| A4 Two participants | The loopback suite launches actual CLI processes and compares IDs, attachments, revisions, and original bytes. Independent acceptance of the fixed candidate remains a separate run. |
| A5 Browser and human review | The original browser UI test and mock human review still apply, including visible text, arrows, images and the concurrent-session checks. Browser adaptation, migration and browser apply receipts are pending. |
| A6–A7 Skill and evidence | The [English Skill](../skills/excalidraw-cli/SKILL.md) provides the workflow and evaluation fixture. Separate Codex CLI and Claude Code evaluations, cross-runtime collaboration and correction records, and the consolidated independent acceptance report remain gates. |
