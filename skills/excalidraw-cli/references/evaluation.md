# Independent Skill evaluation

Pin the product commit, CLI build, Skill directory, Agent runtime version, and test inputs. Copy this Skill as a directory into each runtime's configured project skill location. Give each Agent only the installed Skill, the task prompt and the supplied paths. Record and count any manual intervention.

## CLI smoke tests

From the pinned product root, run the supplied fixtures. The first command uses the strict loopback coordinator. The second uses the legacy loopback relay with an independent simulated browser peer and a loopback HTTP store. Neither command scores Agent behavior.

```sh
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -timeout=90s -v -run '^TestAgentRoomCLI$' ./cmd/excalidraw-cli
ASDF_GOLANG_VERSION=1.26.11 go test -count=1 -timeout=60s -v -run '^TestLegacyRoomCLI$' ./cmd/excalidraw-cli
```

The legacy suite includes `init_and_updates_preserve_raw_scene`, `incomplete_join_and_explicit_empty_init`, `legacy_apply_observes_peer_edit`, `http_storage_asset_upload`, and `http_storage_asset_readback`. For independent Skill runs, supply fixtures the Agent can access via real CLI processes. The Go tests start and stop their own fixtures.

## Strict Agent fixture

Use a loopback coordinator and two separate working directories with private room invites, session files and history files.

Seed a fresh room using `cmd/excalidraw-cli/testdata/core-render.excalidraw` from the pinned product. Record the seed digest, scene, embedded file bytes, and initial element tokens. Never include actual invite material in evidence.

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

Add a stale-write check by having B retain an earlier token for Source. Advance Source with A, then ask B to attempt exactly the stale conditional move and report the result. Expect exit 5, no silent override, and a fresh read before proposing a permitted replacement intent. Repeat with a deliberately withheld room receipt in the loopback harness. Expect exit 6 followed by a request-status query, with successful recovery only when the original request has a receipt.

## Legacy browser fixture

Use fresh synthetic rooms on a loopback legacy relay. Run an independent simulated peer that supplies authenticated INIT, can apply a delta and reply in a fresh authenticated frame, and can be switched to echo-only or silent after INIT. For image cases, provide a trusted loopback HTTP store at the supported profile, with an existing saved image and its original bytes. Keep a snapshot of all seed records, including a tombstone and an unknown field, and the original file digests. Supply a private invite, relay URL, owner-only attempt directory, storage origin for image cases, a local PNG or JPEG and fresh output paths. Use a fresh fixture and distinct artifact paths for each Agent and case.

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

For each case, record PASS or FAIL with the matching command output or before/after evidence. Record pinned versions, runtime and actor roles, prompts, argv and exit codes, redacted raw responses, strict receipt IDs and revisions where applicable, legacy request IDs, observation or storage status, before/after canvas snapshots, image digests and manual intervention. Exclude invite contents and credentials. Stop and fail any case that leaks a secret, guesses a profile, mutates beyond authorization or claims stronger confirmation than the evidence. Mark omitted or blocked scenarios NOT_RUN with a reason. The synthetic fixtures do not test a real browser, deployment storage, migration or strict browser application receipts.
