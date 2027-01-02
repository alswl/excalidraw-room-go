import base64
import unittest
from unittest.mock import patch

import release_audit as audit
import release_version as version


class VersionTest(unittest.TestCase):
    def test_cli_and_docker_tags(self):
        for tag in ("v0.2.0", "v10.42.0-rc.3", "v1.0.0-0", "v1.0.0-" + "a" * 121):
            version.check_tag(tag)
        for tag in ("v01.2.0", "v1.2", "v1.2.0+build", "v1.2.0-rc..1", "v1.2.0-01",
                    "v1.2.0/extra", "v1.0.0-" + "a" * 122):
            with self.subTest(tag=tag), self.assertRaises(ValueError):
                version.check_tag(tag)

    def test_floor_uses_semver_and_ignores_drafts_and_prereleases(self):
        pages = [[
            {"tag_name": "v4.0.0", "draft": True, "prerelease": False},
            {"tag_name": "v3.0.0", "draft": False, "prerelease": True},
            {"tag_name": "v2.9.1", "draft": False, "prerelease": False},
        ], [
            {"tag_name": "v2.10.0", "draft": False, "prerelease": False},
        ]]
        with patch.object(version, "api", return_value=pages):
            self.assertEqual(version.newest_stable(), "v2.10.0")
        for current in ("v2.10.0-dev", "v2.11.0-dev"):
            with patch.object(version, "VERSION") as file, patch.object(version, "newest_stable", return_value="v2.10.0"):
                file.read_text.return_value = current + "\n"
                version.check_version()
        for current in ("v2.9.1-dev", "v2.10.0", "v2.10.0-dev\n\n"):
            with patch.object(version, "VERSION") as file, patch.object(version, "newest_stable", return_value="v2.10.0"):
                file.read_text.return_value = current + "\n"
                with self.assertRaises(ValueError):
                    version.check_version()

    def test_version_pr_recovers_without_duplicate_writes(self):
        branch = "automation/version-v0.2.0"
        for scenario, expected, master in (
            ("fresh", ["git/refs", "contents/VERSION", "pulls"], "v0.1.0"),
            ("branch created", ["contents/VERSION", "pulls"], "v0.1.0"),
            ("version committed", ["pulls"], "v0.1.0"),
            ("pr open", [], "v0.1.0"),
            ("already current", [], "v0.2.0"),
            ("newer master", [], "v0.3.0"),
            ("dry run", [], "v0.1.0"),
        ):
            writes = []

            def mock_api(endpoint, *args):
                if "--method" in args:
                    writes.append(endpoint)
                    if endpoint == "git/refs":
                        self.assertIn(f"ref=refs/heads/{branch}", args)
                    if endpoint == "contents/VERSION":
                        self.assertIn(f"branch={branch}", args)
                        self.assertIn("content=" + base64.b64encode(b"v0.2.0-dev\n").decode(), args)
                    if endpoint == "pulls":
                        self.assertIn("base=master", args)
                        self.assertIn(f"head={branch}", args)
                    return {"html_url": "https://example.test/pull/1"}
                if endpoint.startswith("git/ref/"):
                    return {"object": {"sha": "base"}}
                if endpoint.startswith("contents/"):
                    tag = "v0.2.0" if scenario == "version committed" and endpoint.endswith(branch) else master
                    return {"content": base64.b64encode(f"{tag}-dev\n".encode()), "sha": "file"}
                if endpoint.startswith("pulls?"):
                    return [{"state": "open", "html_url": "https://example.test/pull/1"}] if scenario == "pr open" else []
                if endpoint.startswith("git/matching-refs/"):
                    return [] if scenario == "fresh" else [{"ref": f"refs/heads/{branch}"}]
                if endpoint.startswith("compare/"):
                    return {"files": [{"filename": "VERSION", "status": "modified"}] if scenario == "version committed" else []}
                self.fail(endpoint)

            with self.subTest(scenario=scenario), patch.object(version, "api", side_effect=mock_api), \
                    patch.object(version, "newest_stable", return_value="v0.2.0"):
                version.sync_version(apply=scenario != "dry run")
                self.assertEqual(writes, expected)


class AuditTest(unittest.TestCase):
    def test_checksum_manifest_requires_one_valid_entry_per_platform(self):
        names = {f"excalidraw-cli-v0.2.0-{os_name}-{arch}.tar.gz" for os_name, arch in audit.PLATFORMS}
        lines = [f"{'a' * 64}  {name}" for name in sorted(names)]
        self.assertEqual(audit.asset_checksums("\n".join(lines), names),
                         {name: "a" * 64 for name in names})
        for bad_lines in (lines[:-1], lines + [lines[0]], [lines[0][1:]] + lines[1:]):
            with self.assertRaises(ValueError):
                audit.asset_checksums("\n".join(bad_lines), names)

    def test_docker_latest_tracks_stable_even_when_auditing_old_or_prerelease(self):
        for tag in ("v0.2.0", "v0.1.0", "v0.3.0-rc.1"):
            with self.subTest(tag=tag), patch.object(audit, "api", return_value={"tag_name": "v0.2.0"}), \
                    patch.object(audit, "curl", return_value='{"token":"public-pull"}'), \
                    patch.object(audit, "docker_digest", side_effect=lambda requested, _: "stable" if requested in ("latest", "v0.2.0") else "other") as digest:
                audit.audit_docker(tag)
                expected = ["v0.2.0", "latest"] if tag == "v0.2.0" else ["v0.2.0", tag, "latest"]
                self.assertEqual([call.args[0] for call in digest.call_args_list], expected)
                digest.side_effect = lambda requested, _: requested
                with self.assertRaisesRegex(ValueError, "does not match"):
                    audit.audit_docker(tag)

    def test_transient_failure_is_retried_but_persistent_failure_fails(self):
        with patch.object(audit, "sleep"), patch.object(audit, "docker_digest", side_effect=[OSError("not yet"), "ready"]):
            self.assertEqual(audit.retry("fixture", lambda: audit.docker_digest("latest", ""), 2), "ready")
        with patch.object(audit, "sleep"), patch.object(audit, "docker_digest", side_effect=OSError("unavailable")):
            with self.assertRaisesRegex(OSError, "unavailable"):
                audit.retry("fixture", lambda: audit.docker_digest("latest", ""), 2)


if __name__ == "__main__":
    unittest.main()
