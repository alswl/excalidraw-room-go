import io
import json
import subprocess
import unittest
from contextlib import redirect_stderr, redirect_stdout
from unittest.mock import MagicMock, patch
from urllib.error import HTTPError, URLError

import docker_release as docker


TAG = "v0.3.0"
DIGEST = "sha256:" + "a" * 64


def response(body=b"", headers=None):
    result = MagicMock()
    result.__enter__.return_value = result
    result.read.return_value = body
    result.headers = headers or {}
    return result


def release(tag, draft=False, prerelease=False):
    return {
        "tag_name": tag,
        "published_at": "2027-01-01",
        "draft": draft,
        "prerelease": prerelease,
    }


class DockerReleaseTests(unittest.TestCase):
    def test_manifest_lookup_uses_public_pull_token_and_head(self):
        token = response(json.dumps({"token": "public-pull"}).encode())
        with patch.object(docker, "urlopen", side_effect=[
            token, response(headers={"Docker-Content-Digest": DIGEST}),
        ]) as request:
            self.assertEqual(docker.manifest_digest(TAG), DIGEST)
        auth_url = request.call_args_list[0].args[0]
        head = request.call_args_list[1].args[0]
        self.assertIn("scope=repository%3Aalswl%2Fexcalidraw-room-go%3Apull", auth_url)
        self.assertEqual(head.get_method(), "HEAD")
        self.assertTrue(head.full_url.endswith(f"/manifests/{TAG}"))
        self.assertEqual(head.get_header("Authorization"), "Bearer public-pull")
        self.assertIn("application/vnd.oci.image.index.v1+json", head.get_header("Accept"))

    def test_missing_registry_manifest_allows_first_push_but_rerun_skips(self):
        token = response(b'{"token":"public-pull"}')
        missing = HTTPError("", 404, "manifest unknown", {}, None)
        present = response(headers={"Docker-Content-Digest": DIGEST})
        with patch.object(docker, "urlopen", side_effect=[token, missing, token, present]), \
                patch("sys.argv", ["docker_release.py", "exists", "--tag", TAG]), \
                redirect_stdout(io.StringIO()) as output:
            self.assertEqual(docker.main(), 0)
            self.assertEqual(docker.main(), 0)
        self.assertEqual(output.getvalue(), "false\ntrue\n")

    def test_manual_release_tags_use_the_same_image_guard(self):
        for tag in (TAG, "v3.11.0-rc.3"):
            args = ["docker_release.py", "exists", "--tag", tag, "--event", "workflow_dispatch"]
            with self.subTest(tag=tag), patch("sys.argv", args), \
                    patch.object(docker, "manifest_digest", side_effect=[
                        DIGEST, None, URLError("network unavailable"),
                    ]) as manifest, redirect_stdout(io.StringIO()) as output, redirect_stderr(io.StringIO()):
                self.assertEqual(docker.main(), 0)
                self.assertEqual(docker.main(), 0)
                self.assertEqual(docker.main(), 1)
                self.assertEqual(output.getvalue(), "true\nfalse\n")
                self.assertEqual([call.args for call in manifest.call_args_list], [(tag,)] * 3)

    def test_manual_latest_and_custom_aliases_remain_writable(self):
        with patch.object(docker, "manifest_digest") as manifest:
            self.assertFalse(docker.version_image_exists("latest", "workflow_dispatch"))
            self.assertFalse(docker.version_image_exists("preview", "workflow_dispatch"))
        manifest.assert_not_called()

    def test_inconclusive_lookup_never_allows_push(self):
        token = response(b'{"token":"public-pull"}')
        for replies in (
            [HTTPError("", 404, "token endpoint missing", {}, None)],
            [token, HTTPError("", 401, "unauthorized", {}, None)],
            [token, HTTPError("", 429, "rate limited", {}, None)],
            [token, HTTPError("", 503, "unavailable", {}, None)],
            [token, URLError("network unavailable")],
            [token, response(headers={"Docker-Content-Digest": "invalid"})],
        ):
            with self.subTest(replies=replies), patch.object(docker, "urlopen", side_effect=replies), \
                    patch("sys.argv", ["docker_release.py", "exists", "--tag", TAG]), \
                    redirect_stdout(io.StringIO()) as output, redirect_stderr(io.StringIO()):
                self.assertEqual(docker.main(), 1)
                self.assertEqual(output.getvalue(), "")

    def test_highest_stable_rule_excludes_drafts_and_prereleases(self):
        pages = [[release("v0.4.0", draft=True)], [release("v0.5.0-rc.1", prerelease=True), release(TAG)]]
        with patch("release_version.api", return_value=pages), \
                patch.object(docker, "manifest_digest", return_value=DIGEST) as manifest:
            self.assertEqual(docker.resolve_digest(TAG), DIGEST)
        manifest.assert_called_once_with(TAG)

    def test_older_patch_and_prerelease_allow_audit_without_a_promotion(self):
        with patch.object(docker, "newest_stable", return_value="v0.10.0"), \
                patch.object(docker, "manifest_digest") as manifest, redirect_stderr(io.StringIO()):
            self.assertIsNone(docker.resolve_digest("v0.9.1"))
            self.assertIsNone(docker.resolve_digest("v0.10.0-rc.1"))
        manifest.assert_not_called()

    def test_published_event_can_arrive_before_metadata_and_version_image(self):
        with patch.object(docker, "newest_stable", side_effect=["v0.2.0", TAG, TAG]), \
                patch.object(docker, "manifest_digest", side_effect=[None, DIGEST]) as manifest, \
                patch("release_audit.sleep") as sleep, redirect_stderr(io.StringIO()):
            self.assertEqual(docker.resolve_digest(TAG, 3), DIGEST)
        self.assertEqual(manifest.call_count, 2)
        self.assertEqual(sleep.call_count, 2)

    def test_missing_version_exhausts_wait_and_blocks_audit(self):
        with patch.object(docker, "newest_stable", return_value=TAG), \
                patch.object(docker, "manifest_digest", return_value=None), \
                patch("release_audit.sleep"), redirect_stderr(io.StringIO()):
            with self.assertRaisesRegex(ValueError, "Waiting for Docker image"):
                docker.resolve_digest(TAG, 2)

    def test_promotion_checks_latest_again_and_uses_the_version_digest(self):
        with patch.object(docker, "newest_stable", side_effect=["v0.4.0", TAG]), \
                patch.object(docker.subprocess, "run") as command, redirect_stderr(io.StringIO()):
            docker.promote(TAG, DIGEST)
            command.assert_not_called()
            docker.promote(TAG, DIGEST)
        command.assert_called_once_with(
            ["docker", "buildx", "imagetools", "create", "--prefer-index=false",
             "--tag", f"{docker.IMAGE}:latest", f"{docker.IMAGE}@{DIGEST}"],
            check=True,
            timeout=120,
        )

    def test_failed_manifest_write_is_reported(self):
        with patch.object(docker, "newest_stable", return_value=TAG), \
                patch.object(docker.subprocess, "run", side_effect=subprocess.CalledProcessError(1, "docker")):
            with self.assertRaises(subprocess.CalledProcessError):
                docker.promote(TAG, DIGEST)
