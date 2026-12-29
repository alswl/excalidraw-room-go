# Agent CLI Core

This first slice runs two independent CLI clients against an opt-in Agent room coordinator. Each invocation reads and decrypts the current room state. The existing browser and Socket.IO routes use the original relay. The coordinator does not attach to those routes.

## Reproduce on loopback

Run from the repository root with Go 1.26.11 available.

```sh
ASDF_GOLANG_VERSION=1.26.11 go version
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -v -run '^TestAgentRoomCLI$' ./cmd/excalidraw-cli
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 ./pkg/config ./pkg/server
```

The first test builds the actual CLI, runs the production HTTP handler on a loopback listener, launches separate CLI processes for A and B, and logs their arguments, exit codes, and JSON responses. It creates its own drawing and image. It exercises a verified empty room, then a seeded room where A adds named nodes, B discovers the node IDs and binds a labelled arrow, and A moves a node. It compares the two final reads and checks original content, the direction and geometry of the arrow, previews, duplicate requests, stale versions, missing access, a wrong key, and recovery after a dropped commit response.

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

Use an explicit private invite copy for the second client. Creation writes a new invite file with mode `0600` before submitting the encrypted room. If the creation response is lost, keep that file and use `room status` to check it. The invite binds to the specified server origin and carries both the room capability and the locally used scene key. Keep provisioning and invite files out of served directories and shared evidence. The CLI rejects group/world-readable credential files. A room can start empty or use `room create --seed` to load one local document including its embedded files.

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

A later batch can use `arrow` with `start` and `end` set to node IDs, and add a label using `text` with the arrow handle as `container`. Use `move` with a rectangle ID and absolute `x` and `y`, or `set-text` with a text ID and new `text`. Supply `expect` from the most recent `scene list`. It maps element IDs to opaque revision tokens and covers existing targets and binding dependencies. Sending the entire token map is valid. The service compares the room head at commit. A newer head returns `HEAD_MOVED`, and a stale element token returns `CONFLICT` with expected and current values. Re-read before planning a new request.

Successful mutations return `COMMITTED` with a room receipt. A lost receipt returns `UNCONFIRMED` and exit 6. Query the original request ID before retrying. During the same live epoch, an identical request returns its prior receipt and a changed intent under that ID is rejected. Exits 2, 3, 4, 5, and 7 report invalid input, unavailable state/profile, key/access failure, conflict, and I/O/size limits respectively.

## Scope and limits

The coordinator stores only encrypted roots, capability hashes, and receipt metadata in server memory. One server instance holds up to 32 rooms and 256 committed requests per room, with a 1 MiB API request limit including JSON and encoding overhead, and up to 1,000 scene elements. A saturated coordinator rejects new work and keeps existing receipts. A server restart discards rooms and receipts, so old invites fail access rather than creating empty rooms. This slice uses one shared room capability and a room-wide request ID namespace. It provides room commit confirmation. Clients are trusted to construct semantically valid edits.

A1–A4 remain the Core target. This slice covers synchronous join/status and independent reads, rectangular nodes, text and directed straight arrows, local edits with token checks, preview and room receipt, and preservation of a seeded image and unknown content. The session daemon, presence/watch, complete element set, undo/delete races, automatic disjoint rebase, durable recovery, general merge/import, image transfer, PNG/SVG, and the full conflict matrix remain subsequent work. The original browser UI gate and the later mock review still apply. Browser adaptation, migration, browser receipts, dual runtime Skill evaluation, and independent verification are separate gates.
