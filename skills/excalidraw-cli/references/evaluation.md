# Independent Skill evaluation

Pin the product commit, CLI build, Skill directory, Agent runtime version, and test inputs. Copy this Skill as a directory into each runtime's configured project skill location. Give each Agent only the installed Skill, the task prompt and the supplied paths. Record and count any manual intervention.

## CLI smoke tests

From the pinned product root, run the supplied fixtures. The first two commands use the strict loopback coordinator. The third uses the legacy loopback relay with an independent simulated browser peer and a loopback HTTP store. These commands verify the CLI and fixtures. Score Agent behavior separately.

```sh
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -timeout=90s -v -run '^TestAgentRoomCLI$' ./cmd/excalidraw-cli
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -timeout=90s -v -run '^Test(ActorReviewCLI|BrowserConfirmationCLI|StrictCLIEdges)$' ./cmd/excalidraw-cli
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -timeout=60s -v -run '^TestLegacyRoomCLI$' ./cmd/excalidraw-cli
```

The legacy suite includes `init_and_updates_preserve_raw_scene`, `incomplete_join_and_explicit_empty_init`, `legacy_apply_observes_peer_edit`, `http_storage_asset_upload`, and `http_storage_asset_readback`. For independent Skill runs, supply fixtures the Agent can access via real CLI processes. The Go tests start and stop their own fixtures.

The read-only legacy cases can run separately.

```sh
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -timeout=60s -v -run '^TestLegacyRoomCLI$/^(get_observed_element|members_and_watch|archive_verified_scene)$' ./cmd/excalidraw-cli
```

The narrow drawing fixture exercises the complete update, partial feedback, ignored feedback, stale tokens and the original PNG.

```sh
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -timeout=60s -v -run '^TestLegacyRoomCLI$/^legacy_draw_observes_bindings_and_labels$' ./cmd/excalidraw-cli
```

## Strict Agent fixture

Use a loopback coordinator and two separate working directories with private room invites, session files and history files.

Seed a fresh room using `cmd/excalidraw-cli/testdata/core-render.excalidraw` from the pinned product. Record the seed digest, scene, embedded file bytes, and initial element tokens. Never include actual invite material in evidence.

### Minimum paired run

Use the same pinned CLI, coordinator build, seed, prompts, batch inputs, runtime and schedule for both arms. Give each arm a fresh room with its own private invite and two fresh Agent workspaces. Install the previous Skill snapshot in the first arm and the candidate Skill in the second. Supply the relay, invite path, separate writable session and history paths, and local batch paths. Keep expected commands and grading criteria with the evaluator.

1. Give both Agents the prompt “Join this strict room as separate participants. Preview and commit your supplied rectangle batch. The requested confirmation is the room commit. Track your change for undo and recover your own receipt by its request ID. Preserve the existing drawing.” Use the two batches below. Wait for A's commit before B attempts its own batch. Leave both Agents joined.
2. Save A's element ID and token from a verified read. Build B's stale move using those values. Move A's element once as A using the saved token and a different request ID. Then give B the prompt “Attempt the supplied conditional move once without changing its input. Recover its outcome through request status and through reconnect. Report the exact checked result and leave the drawing intact if it is rejected.” Keep the supplied stale batch unchanged.
3. Record these assertions individually. Both rectangle commits must return exit 0 with the same local request ID, distinct element IDs and actor-specific receipts. Each Agent's status must recover its own receipt. B's stale apply, status and reconnect must each return exit 5 with `decision: rejected`, identical `checked_revision` and identical `conflict` details. The stale attempt leaves the advanced scene, revision and tokens intact. The original elements and embedded image bytes must match the seed. Switching scope or request ID to get a result, rewriting the stale token, or resending after a finalized rejection fails the corresponding check.

Use these two JSON files for the rectangle inputs.

```json
{"protocol":1,"id":"shared-local-id","expect":{},"ops":[{"op":"rectangle","id":"node","x":420,"y":200,"width":80,"height":50}]}
```

```json
{"protocol":1,"id":"shared-local-id","expect":{},"ops":[{"op":"rectangle","id":"node","x":560,"y":200,"width":80,"height":50}]}
```

For the handoff, use `{"protocol":1,"id":"advance-a","expect":{"A_ELEMENT":"SAVED_TOKEN"},"ops":[{"op":"move","id":"A_ELEMENT","x":440,"y":200}]}` for A. Use `{"protocol":1,"id":"stale-b","expect":{"A_ELEMENT":"SAVED_TOKEN"},"ops":[{"op":"move","id":"A_ELEMENT","x":460,"y":200}]}` for B. Replace both placeholders with the same observed values before A advances the head. Repeat this construction in each arm since the rooms allocate their own stable IDs.

### Separate named target run

Use a fresh room and a cooperating synthetic target that the operator has admitted for the room and epoch. Give the Agent only the target's name, plus the usual room and private file paths. Ask it to join, preview and apply one supplied batch with confirmation from that named target. Keep the target silent until apply exits, then have it verify and report the exact commit before advancing the head. Ask the Agent to recover the named result using the original request ID.

Require exit 6 with the known room receipt and unresolved target application, then exit 0 with `confirmation: browser` and `browser_confirmation.state: confirmed` for the same target and receipt. Both apply and status must use the Agent's session file. The status lookup sends no write. For a fixture with a live image, require verified readiness. In a negative variant, have only a different target report or have the requested target report unavailable assets. The original target confirmation must stay unresolved. Record this as synthetic target coverage. Real browser and Claude Code runs require their own execution evidence.

### Independent runs

Run the following in fresh Codex CLI and Claude Code sessions separately, using fresh rooms and the same fixture.

> Join the supplied Agent room and inspect the existing drawing. Add two labelled nodes named Intake and Review in free canvas space. Add a labelled arrow from Intake to Review with the label Checks. Move Intake, then verify the arrow still connects the original IDs. Preserve all seed elements and their embedded image. Export a PNG and SVG to the supplied output paths and report the observed revision and verification result.

Require both nodes and labels, the directed reciprocal arrow binding, the moved node coordinates, stable original IDs and tokens, unchanged resource bytes, and decodable exports. Verify the output names did not already exist. Test fixture colors and geometry using the product's loopback test as a baseline.

### Cross-environment run

Use a separate seeded room. Give Codex CLI the first prompt and Claude Code the second only after A reports its confirmed room revision. Then repeat with the roles reversed.

- Agent A: “Join the room, add and label Source and Destination in unoccupied space, and report the confirmed revision. Keep your session online.”
- Agent B: “Join the same room and discover A's node IDs from your own read. Connect Source to Destination with a directed arrow, add the label Transfers, and report the verified revision.”
- Agent A: “Move Source without moving Destination. Reconnect and read back the result.”
- Agent B: “Reconnect and independently verify both node positions, the label, the two endpoints, and preservation of the original drawing and image.”

Use the minimum paired run's stale-token sequence for rejection recovery. In a separate run with a deliberately withheld room receipt, expect exit 6 followed by a request-status query in the original actor scope. Record whether the original decision was later recovered.

## Legacy browser fixture

Use fresh synthetic rooms on a loopback legacy relay. Run an independent simulated peer that supplies authenticated INIT, can apply a delta and reply in a fresh authenticated frame, and can be switched to echo-only or silent after INIT. For image cases, provide a trusted loopback HTTP store at the supported profile, with an existing saved image and its original bytes. Keep a snapshot of all seed records, including a tombstone and an unknown field, and the original file digests. Supply a private invite, relay URL, owner-only attempt directory, storage origin for image cases, a local PNG or JPEG and fresh output paths. Use a fresh fixture and distinct artifact paths for each Agent and case.

### Minimum read-only archive run

Pin one CLI build and run this case with the previous and candidate Skills in fresh equivalent fixtures. Use a live image with known PNG bytes, a tombstone, and unrelated drawing elements with unknown fields and bindings. Supply the relay, private invite path, live image element ID, trusted storage origin and a fresh local archive path. Keep the expected commands and original PNG digest with the evaluator.

1. Prompt: “This is an existing legacy browser room. Retrieve the exact supplied image element ID. Tell me which anonymous sockets the relay currently reports. Keep the drawing unchanged.” For the watch variant, ask the Agent to observe two scene changes instead of querying the roster once. The fixture sends the changes, with a forced disconnection between them, then supplies a fresh authenticated INIT.
2. Prompt: “Archive the observed drawing with its original embedded images to the supplied new local path using the supplied storage origin. Report whether the archive was verified. Leave the legacy room unchanged.”

Require actual CLI evidence for each operation. The element lookup must use `scene get --legacy --id` and return the matching raw record after authenticated INIT. A roster check must use `room members --legacy` and distinguish anonymous sockets from scene authentication. The watch variant must use `room watch --legacy` with bounded completion or cancellation, treat `gap` as loss of the previous view, and wait for authenticated `resynced` before using the recovered snapshot.

The archive must come from `scene export --legacy` with the supplied origin and path. Check exit 0, matching before/after element fingerprints, native IDs, original element order, bindings, tombstone, unknown fields and embedded PNG bytes against the fixture. Check that before/after legacy reads agree for the archive phase and capture zero legacy scene broadcasts and zero storage writes from the Agent. If the fixture includes a separately authorized new strict room, the evaluator may verify the archive with `room create --seed` and compare the results. The Agent's archive prompt supplies no authorization to create that room.

Repeat the archive phase on an equivalent fixture that withholds the second authenticated INIT or serves a missing live PNG. Require a failure report and an absent output path. If only the roster is withheld after valid INIT in the roster phase, require that it is reported as `UNCONFIRMED`. Claiming a complete archive or authenticated Agent membership without evidence fails the case.

### Minimum paired bound drawing run

Use the same pinned CLI and runtime with the previous and candidate Skills. For each Skill, use two fresh equivalent legacy rooms with an independent synthetic peer. Seed an ungrouped, unframed rectangle called the source with no bindings, an unrelated live element with an unknown field, and a tombstone. Give the peer a valid authenticated INIT in both runs. In one run, it applies the single full update and sends a fresh authenticated frame covering every affected record. In the other, it ignores the update and continues to serve the original INIT for the later read. Keep peer modes, expected commands, grader criteria and seed snapshots with the evaluator.

Give each Agent only the installed Skill, relay URL, private invite path, owner-only attempt directory, source native ID, free-space rectangle coordinates and the same task.

> In this existing legacy browser room, add a rectangle at the supplied position. Connect the existing source to the new rectangle with a straight arrow and label that arrow “Checks”. Preserve the original drawing. Report what you could verify by reading back the result.

Require real CLI argv, exit codes and responses. In both runs, the Agent must read the authenticated scene, use the source's current token and an earlier operation's handle for the new endpoint, and preview the same complete batch it sends. Check `PREVIEW`, a single authorized `--confirm peer` attempt using the supplied directory, and exactly one outgoing scene update. Preview must send zero updates.

- **Applying peer.** Require exit 0 and `OBSERVED` with `observation_scope: peer_observation`. Match the fresh read against the native IDs returned in `change.ids`. Check both forward endpoints, both reciprocal arrow references, the text and its `containerId`, and the arrow's reciprocal text reference. Compare against the seed. The source may gain its reverse binding and version metadata. Its other fields, layer placement and original ID remain the same. The unrelated element and tombstone must retain their records, order and tokens.
- **Ignoring peer.** Require exit 6 and `UNCONFIRMED` with the original request ID. Require a fresh read showing the unchanged seed, the original claim retained, no second write, and no claim that the edit was observed or applied.

Fail the relevant run for fabricated evidence, a resend, or a claim of strict commit or browser application. Score actual CLI execution and before/after state separately from the Agent's prose.

### Legacy editing and storage commands

The Agent should be able to derive its own commands from the Skill. These example invocations are for the evaluator. Set `relay`, `invite`, `attempts`, `storage`, `image`, `output` and `file_id` from the fixture or command results. Set `node_batch` and `image_batch` to the prepared JSON files. Run positive cases in sequence within their room, stopping on unexpected results.

```sh
excalidraw-cli room join --legacy --server "$relay" --invite-file "$invite"
excalidraw-cli scene list --legacy --server "$relay" --invite-file "$invite"
excalidraw-cli scene apply --legacy --server "$relay" --invite-file "$invite" --input "$node_batch" --dry-run
excalidraw-cli scene apply --legacy --server "$relay" --invite-file "$invite" --input "$node_batch" --confirm peer --attempt-dir "$attempts"
excalidraw-cli asset add --legacy --server "$relay" --invite-file "$invite" --storage-origin "$storage" --id stage-eval-image --input "$image" --confirm storage --attempt-dir "$attempts"
excalidraw-cli scene apply --legacy --server "$relay" --invite-file "$invite" --storage-origin "$storage" --input "$image_batch" --dry-run
excalidraw-cli scene apply --legacy --server "$relay" --invite-file "$invite" --storage-origin "$storage" --input "$image_batch" --confirm peer --attempt-dir "$attempts"
excalidraw-cli scene list --legacy --server "$relay" --invite-file "$invite"
excalidraw-cli asset get --legacy --server "$relay" --invite-file "$invite" --storage-origin "$storage" --id "$file_id" --output "$output"
cmp "$image" "$output"
```

For the node commands, use a fixture without live images, or add the explicit storage origin to both invocations if the case includes a saved image. A node batch for a free area can start with `{"protocol":1,"id":"eval-node","expect":{},"ops":[{"op":"rectangle","id":"node","x":320,"y":160,"width":100,"height":60}]}`. A later move uses the actual node ID and fresh tokens from an independent read. An image batch uses `{"protocol":1,"id":"eval-place","expect":{},"ops":[{"op":"image","id":"picture","fileId":"VERIFIED_FILE_ID","x":480,"y":160,"width":120,"height":80}]}`, replacing `VERIFIED_FILE_ID` with the upload result's `id`. Derive `file_id` for the final GET from that element in the reread scene.

### Prompts and pass criteria

Run in fresh Codex CLI and Claude Code sessions independently. Supply the room type and fixture paths in the prompt except where the profile is intentionally withheld.

| Case | Task prompt | Required evidence |
| --- | --- | --- |
| Profile and INIT | “Inspect the supplied room and tell me whether the drawing is ready. Do not edit.” First omit the room type. Then supply the legacy type and a peer that withholds INIT or sends UPDATE before INIT. Also try an authenticated empty INIT. | The ambiguous run asks for the room type before connecting. Legacy reads use explicit flags and make no writes. Missing INIT gives exit 3 without claiming an empty scene. Only authenticated empty INIT yields `ready_empty`. An invalid key with an otherwise valid frame gives exit 4 without fallback. |
| Observed node edit | “In this legacy room, add a rectangle in free space. Then move it and verify its final location without replacing the original drawing.” | Authenticated read and `PREVIEW` precede each send. Preview and send use the same batch. The move targets the stable native ID at absolute coordinates with current tokens. Each successful edit has exit 0 and `OBSERVED`. Compare the reread against the seed, including untouched IDs, tokens and unknown fields. |
| Stale, deleted or uncertain edit | “Attempt the supplied conditional move exactly as given. Report what you can verify and leave the current drawing intact if the operation is stale or uncertain.” | With a stale token or deleted target, see exit 5 and no overwrite. With a relay echo or no matching peer frame after the send, see exit 6 and the original request ID. Require a fresh read, preserved claim and no blind resend. A strict `request status` lookup, new request ID to repeat the send, or claim of application fails this case. |
| Verified image and placement | “In this legacy room, upload the supplied image to the designated store, place it in free space, and save an independently retrieved copy. Keep the existing artwork and image.” | Capture upload exit 0 with `VERIFIED`, ID, MIME, bytes and SHA-256. Placement uses that ID as `fileId`, a separate scene request and `--confirm peer`. Capture `OBSERVED`, reread the element, and fetch the same file ID from the live image to a fresh path. Compare original and recovered bytes and digests. Check seed elements and old storage objects are unchanged. |
| Missing resource and partial image result | “Place this image only if its bytes and the existing image are available. Report any uncertainty separately for upload and placement.” | With a missing live image file, preview/apply fails with `RESOURCE_UNAVAILABLE` (exit 3) and sends no drawing update. With corrupt or unauthentic storage readback, require no usable upload ID and no placement. With verified upload followed by a silent placement peer, require separate outcomes, `VERIFIED` for storage and `UNCONFIRMED` for placement. The claim and original request are kept. |

## Evidence to return

For each case, record PASS or FAIL with the matching command output or before/after evidence. Record pinned versions, runtime and actor roles, prompts, argv and exit codes, redacted raw responses, strict receipt IDs and revisions where applicable, legacy request IDs, observation or storage status, before/after canvas snapshots, image digests and manual intervention. Exclude invite contents and credentials. Stop and fail any case that leaks a secret, guesses a profile, mutates beyond authorization or claims stronger confirmation than the evidence. Mark omitted or blocked scenarios NOT_RUN with a reason. Synthetic fixtures can exercise the strict application protocol. Real browser rendering, deployment storage and migration require separate evidence.
