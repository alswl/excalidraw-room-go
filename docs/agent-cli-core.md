# Native collaborative drawing CLI

The CLI uses an ordinary Excalidraw room connection. Each participant keeps its
own live replica. The relay forwards encrypted scene messages.

## Validation inputs

| Input | Revision or profile |
| --- | --- |
| Go relay | `083f238` |
| Go toolchain for product self-tests | `go1.26.11`, with `GOTOOLCHAIN=local` |
| Upstream browser | [65d0ecd](https://github.com/excalidraw/excalidraw/tree/65d0ecd9010eb5aaba3e504ca7c5bf851e36489e) |
| Official relay | [03ff435](https://github.com/excalidraw/excalidraw-room/tree/03ff435860b508d7cd9e005cfc90f7977ae2a593) |
| Existing browser fork | [704168cd](https://github.com/alswl/excalidraw/tree/704168cd) |
| Reuse review | [83b0bee](https://github.com/alswl/excalidraw-room-go/tree/83b0bee) |
| Storage | In-memory room for the Go-relay self-test. Browser-configured remote storage and image cold reads require separate qualification. |

The Go draft supplied the bounded WebSocket transport, ordered Socket.IO
decoding and native scene envelope. The reconciliation vectors use the
upstream version, nonce and index rules. The draft's deletion-first merge
would diverge on both newer live revisions and equal-version nonce ties.

Use disposable rooms and synthetic inputs for A01–A18. The collaboration
fixture combines unrelated text and shapes with an opaque extension field.
The image variant requires a PNG with a recorded SHA-256 digest and a
compatible storage backend. Derive race fixtures from the same scene using
fixed version, nonce, index and deletion combinations. Use synthetic geometry
and labels for selector and Skill evaluation. Record the storage, fixture
revision and actual participant versions for each qualification run.

Pinned source review covers the [browser handshake](https://github.com/excalidraw/excalidraw/blob/65d0ecd9010eb5aaba3e504ca7c5bf851e36489e/excalidraw-app/collab/Portal.tsx),
[reconciliation](https://github.com/excalidraw/excalidraw/blob/65d0ecd9010eb5aaba3e504ca7c5bf851e36489e/packages/excalidraw/data/reconcile.ts),
and [official relay forwarding](https://github.com/excalidraw/excalidraw-room/blob/03ff435860b508d7cd9e005cfc90f7977ae2a593/src/index.ts).
Runtime compatibility requires a separate recorded run for each combination.
