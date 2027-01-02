import base64
from pathlib import Path
from tempfile import TemporaryDirectory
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
            {"tag_name": "v4.0.0", "draft": True, "prerelease": False,
             "published_at": "2027-01-01T00:00:00Z"},
            {"tag_name": "v3.0.0", "draft": False, "prerelease": True,
             "published_at": "2027-01-01T00:00:00Z"},
            {"tag_name": "v5.0.0", "draft": False, "prerelease": False, "published_at": None},
            {"tag_name": "v2.9.1", "draft": False, "prerelease": False,
             "published_at": "2027-01-01T00:00:00Z"},
        ], [
            {"tag_name": "v2.10.0", "draft": False, "prerelease": False,
             "published_at": "2027-01-01T00:00:00Z"},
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
            with self.subTest(tag=tag), patch.object(audit, "newest_stable", return_value="v0.2.0"), \
                    patch.object(audit, "curl", return_value='{"token":"public-pull"}'), \
                    patch.object(audit, "docker_digest", side_effect=lambda requested, _: "stable" if requested in ("latest", "v0.2.0") else "other") as digest:
                audit.audit_docker(tag)
                expected = ["v0.2.0", "latest"] if tag == "v0.2.0" else ["v0.2.0", tag, "latest"]
                self.assertEqual([call.args[0] for call in digest.call_args_list], expected)
                digest.side_effect = lambda requested, _: requested
                with self.assertRaisesRegex(ValueError, "does not match"):
                    audit.audit_docker(tag)

    def test_published_older_or_prerelease_audit_checks_only_its_image(self):
        for tag in ("v0.2.1", "v0.4.0-rc.1"):
            with self.subTest(tag=tag), patch.object(audit, "newest_stable", return_value="v0.3.0"), \
                    patch.object(audit, "curl", return_value='{"token":"public-pull"}'), \
                    patch.object(audit, "docker_digest") as digest:
                audit.audit_docker(tag, published_event=True)
                digest.assert_called_once_with(tag, "public-pull")

    def test_published_highest_stable_audit_still_detects_latest_drift(self):
        with patch.object(audit, "newest_stable", return_value="v0.3.0"), \
                patch.object(audit, "curl", return_value='{"token":"public-pull"}'), \
                patch.object(audit, "docker_digest", side_effect=["current", "older"]) as digest:
            with self.assertRaisesRegex(ValueError, r"highest published stable release v0\.3\.0"):
                audit.audit_docker("v0.3.0", published_event=True)
            self.assertEqual([call.args[0] for call in digest.call_args_list], ["v0.3.0", "latest"])

    @staticmethod
    def backport_release_api(endpoint, *_args):
        # The older patch was published later and wrongly marked GitHub Latest.
        older = {"tag_name": "v0.2.1", "draft": False, "prerelease": False,
                 "published_at": "2027-01-02T00:00:00Z"}
        higher = {"tag_name": "v0.3.0", "draft": False, "prerelease": False,
                  "published_at": "2027-01-01T00:00:00Z"}
        if endpoint == "releases/latest":
            return older
        if endpoint == "releases?per_page=100":
            return [[older], [higher]]
        raise AssertionError(endpoint)

    def test_docker_latest_and_github_latest_can_both_point_to_the_wrong_backport(self):
        digests = {"v0.2.1": "backport", "v0.3.0": "higher", "latest": "backport"}
        with patch.object(audit, "api", side_effect=self.backport_release_api), \
                patch.object(version, "api", side_effect=self.backport_release_api), \
                patch.object(audit, "curl", return_value='{"token":"public-pull"}'), \
                patch.object(audit, "docker_digest", side_effect=lambda tag, _: digests[tag]) as digest:
            with self.assertRaisesRegex(ValueError, r"highest published stable release v0\.3\.0"):
                audit.audit_docker("v0.2.1")
            self.assertEqual([call.args[0] for call in digest.call_args_list],
                             ["v0.3.0", "v0.2.1", "latest"])
            digests["latest"] = "higher"
            audit.audit_docker("v0.2.1")

    def test_readme_audit_runs_the_installer_and_checks_the_installed_binary(self):
        readme = f"### Install the latest stable release\n\n```sh\n{audit.INSTALL}\n```\n"
        real_popen = audit.subprocess.Popen
        for installed in ("v0.2.1", "v0.3.0"):
            with self.subTest(installed=installed), TemporaryDirectory() as work, \
                    patch.object(audit, "api", side_effect=self.backport_release_api), \
                    patch.object(version, "api", side_effect=self.backport_release_api), \
                    patch.object(audit, "curl", return_value=readme), \
                    patch.object(audit.subprocess, "Popen") as process:

                def fixture_popen(command, **options):
                    if command[:2] != ["bash", "-o"]:
                        return real_popen(command, **options)
                    self.assertEqual(command, ["bash", "-o", "pipefail", "-c", audit.INSTALL])
                    binary = Path(options["env"]["HOME"]) / ".local/bin/excalidraw-cli"
                    binary.parent.mkdir(parents=True)
                    binary.write_text(f"#!/bin/sh\nprintf '%s\\n' 'excalidraw-cli {installed} (abcdef0)'\n")
                    binary.chmod(0o755)
                    return real_popen(["true"], **options)

                process.side_effect = fixture_popen
                if installed == "v0.2.1":
                    with self.assertRaisesRegex(ValueError, r"should install v0\.3\.0.*v0\.2\.1"):
                        audit.audit_installer(Path(work))
                else:
                    audit.audit_installer(Path(work))
                self.assertEqual(process.call_count, 2)

    def test_readme_audit_rejects_a_changed_primary_command_left_in_another_section(self):
        readme = ("### Install the latest stable release\n\n"
                  "```sh\ncurl -fsSL https://example.invalid/install.sh | sh\n```\n\n"
                  f"### Old commands\n\n```sh\n{audit.INSTALL}\n```\n")
        with TemporaryDirectory() as work, patch.object(audit, "api", side_effect=self.backport_release_api), \
                patch.object(version, "api", side_effect=self.backport_release_api), \
                patch.object(audit, "curl", return_value=readme), patch.object(audit.subprocess, "Popen") as process:
            with self.assertRaisesRegex(ValueError, "public README.*installer command"):
                audit.audit_installer(Path(work))
            process.assert_not_called()

    def test_audit_reports_installer_and_docker_failures_in_one_run(self):
        with patch("sys.argv", ["release_audit.py", "--tag", "v0.2.1", "--attempts", "1"]), \
                patch.object(audit, "api", return_value={"draft": False, "published_at": "2027-01-02"}), \
                patch.object(audit, "audit_assets") as assets, \
                patch.object(audit, "audit_installer", side_effect=ValueError("old CLI")) as installer, \
                patch.object(audit, "audit_docker", side_effect=ValueError("old image")) as docker:
            with self.assertRaisesRegex(ValueError, "Public README installer, Docker manifests"):
                audit.main()
            assets.assert_called_once()
            installer.assert_called_once()
            docker.assert_called_once_with("v0.2.1", published_event=False)

    def test_transient_failure_is_retried_but_persistent_failure_fails(self):
        with patch.object(audit, "sleep"), patch.object(audit, "docker_digest", side_effect=[OSError("not yet"), "ready"]):
            self.assertEqual(audit.retry("fixture", lambda: audit.docker_digest("latest", ""), 2), "ready")
        with patch.object(audit, "sleep"), patch.object(audit, "docker_digest", side_effect=OSError("unavailable")):
            with self.assertRaisesRegex(OSError, "unavailable"):
                audit.retry("fixture", lambda: audit.docker_digest("latest", ""), 2)


if __name__ == "__main__":
    unittest.main()
