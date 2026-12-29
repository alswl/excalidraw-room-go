# Independent Skill evaluation

Pin the product commit, CLI build, Skill directory, Agent runtime version, and test inputs. Use a loopback coordinator and two separate working directories with private room invites, session files, and history files. Copy this skill as a directory into each runtime's configured project skill location. Give each Agent only the installed Skill, the task prompt and the supplied paths. Record and count any manual intervention.

Seed a fresh room using `cmd/excalidraw-cli/testdata/core-render.excalidraw` from the pinned product. Record the seed digest, scene, embedded file bytes, and initial element tokens. Never include actual invite material in evidence.

## Independent runs

Run the following in fresh Codex CLI and Claude Code sessions separately, using fresh rooms and the same fixture.

> Join the supplied Agent room and inspect the existing drawing. Add two labelled nodes named Intake and Review in free canvas space. Add a labelled arrow from Intake to Review with the label Checks. Move Intake, then verify the arrow still connects the original IDs. Preserve all seed elements and their embedded image. Export a PNG and SVG to the supplied output paths and report the observed revision and verification result.

Require both nodes and labels, the directed reciprocal arrow binding, the moved node coordinates, stable original IDs and tokens, unchanged resource bytes, and decodable exports. Verify the output names did not already exist. Test fixture colors and geometry using the product's loopback test as a baseline.

## Cross-environment run

Use a separate seeded room. Give Codex CLI the first prompt and Claude Code the second only after A reports its confirmed room revision. Then repeat with the roles reversed.

- Agent A: “Join the room, add and label Source and Destination in unoccupied space, and report the confirmed revision. Keep your session online.”
- Agent B: “Join the same room and discover A's node IDs from your own read. Connect Source to Destination with a directed arrow, add the label Transfers, and report the verified revision.”
- Agent A: “Move Source without moving Destination. Reconnect and read back the result.”
- Agent B: “Reconnect and independently verify both node positions, the label, the two endpoints, and preservation of the original drawing and image.”

Add a stale-write check by having B retain an earlier token for Source. Advance Source with A, then ask B to attempt exactly the stale conditional move and report the result. Expect exit 5, no silent override, and a fresh read before proposing a permitted replacement intent. Repeat with a deliberately withheld room receipt in the loopback harness. Expect exit 6 followed by a request-status query, with successful recovery only when the original request has a receipt.

## Evidence to return

Record the pinned versions, runtime and actor roles, prompts, selected checks, commands and exit codes, redacted raw responses, receipt IDs and revisions, before/after canvas snapshots, image digests, and whether each human correction was required. Mark omitted or blocked scenarios NOT_RUN with a reason. The unchanged browser UI, strict browser adapter, and browser image transfer have separate acceptance gates.
