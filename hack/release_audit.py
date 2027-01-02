"""Read-only checks for the public installer, CLI assets, and Docker Hub tags."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
from tempfile import TemporaryDirectory
from time import sleep

from release_version import REPO, api, check_tag, newest_stable

IMAGE = "alswl/excalidraw-room-go"
RAW = f"https://raw.githubusercontent.com/{REPO}/master"
INSTALL = f"curl -fsSL {RAW}/install.sh | sh"
PLATFORMS = [(os_name, arch) for os_name in ("darwin", "linux") for arch in ("amd64", "arm64")]
MANIFEST_MEDIA_TYPES = ", ".join((
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.v2+json",
))
SHA256 = re.compile(r"[0-9a-f]{64}")
CHECK_ERRORS = (OSError, ValueError, subprocess.SubprocessError)


def curl(url, *args):
    return subprocess.check_output(
        ["curl", "-fsSL", "--connect-timeout", "10", "--max-time", "120", *args, url],
        text=True,
    )


def retry(label, operation, attempts):
    for attempt in range(1, attempts + 1):
        try:
            return operation()
        except CHECK_ERRORS as error:
            if attempt == attempts:
                raise
            print(f"{label} attempt {attempt}/{attempts} failed: {error}; retrying in 20s",
                  file=sys.stderr, flush=True)
            sleep(20)


def asset_checksums(manifest, names):
    checksums = {}
    for line in manifest.splitlines():
        fields = line.split()
        if len(fields) < 2 or fields[1] not in names:
            continue
        digest, name = fields
        if name in checksums or not SHA256.fullmatch(digest):
            raise ValueError(f"Invalid or duplicate SHA-256 entry for {name}")
        checksums[name] = digest
    missing = names - checksums.keys()
    if missing:
        raise ValueError(f"Missing SHA-256 entries: {', '.join(sorted(missing))}")
    return checksums


def audit_assets(tag, work):
    base = f"https://github.com/{REPO}/releases/download/{tag}"
    names = {f"excalidraw-cli-{tag}-{os_name}-{arch}.tar.gz" for os_name, arch in PLATFORMS}
    checksums = asset_checksums(curl(f"{base}/checksums.txt"), names)
    for name, expected in sorted(checksums.items()):
        archive = work / name
        curl(f"{base}/{name}", "--output", str(archive))
        with archive.open("rb") as stream:
            actual = hashlib.file_digest(stream, "sha256").hexdigest()
        if actual != expected:
            raise ValueError(f"SHA-256 mismatch for {name}: expected {expected}, got {actual}")
        print(f"{name}: SHA-256 {actual} OK", flush=True)


def documented_install_command(readme):
    section = re.search(r"^### Install the latest stable release[ \t]*\n(.*?)(?=^#{1,3} |\Z)",
                        readme, re.MULTILINE | re.DOTALL)
    example = section and re.search(r"^```([^\n]*)\n(.*?)^```[ \t]*$",
                                    section[1], re.MULTILINE | re.DOTALL)
    # Execute only the expected public entry point. Any change to the primary
    # example needs review, even if the old command still appears elsewhere.
    if not example or example[1].strip() != "sh" or example[2].strip() != INSTALL:
        raise ValueError("The public README's latest stable install section changed its installer command")
    return example[2].strip()


def audit_installer(work):
    stable = newest_stable()
    install = documented_install_command(curl(f"{RAW}/README.md"))
    home = work / "home"
    home.mkdir(exist_ok=True)
    # The installer and released binary need no GitHub token or Actions credentials.
    env = {"HOME": str(home), "PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "TMPDIR": str(work)}
    binary = home / ".local" / "bin" / "excalidraw-cli"
    binary.unlink(missing_ok=True)
    proxy_keys = ("http_proxy", "https_proxy", "all_proxy", "no_proxy")
    installer_env = env | {key: os.environ[key] for proxy in proxy_keys
                           for key in (proxy, proxy.upper()) if key in os.environ}
    command = ["bash", "-o", "pipefail", "-c", install]
    with subprocess.Popen(command, env=installer_env, start_new_session=True) as installer:
        try:
            result = installer.wait(timeout=180)
        except subprocess.TimeoutExpired:
            # Stop the whole curl | sh pipeline before the next retry.
            os.killpg(installer.pid, signal.SIGKILL)
            raise
    if result:
        raise subprocess.CalledProcessError(result, command)
    actual = subprocess.check_output([binary, "--version"], env=env, text=True, timeout=30).strip()
    if not re.fullmatch(rf"excalidraw-cli {re.escape(stable)}(?: \([0-9a-f]+\))?", actual):
        raise ValueError(f"The public README installer should install {stable}; got {actual!r}")
    print(f"Public README installer: {actual}", flush=True)


def docker_digest(tag, token):
    # Pass the public pull token over stdin so curl errors never print it.
    config = f'header = "Authorization: Bearer {token}"\n'
    output = subprocess.check_output(
        ["curl", "-fsSI", "--connect-timeout", "10", "--max-time", "30", "--config", "-",
         "--header", f"Accept: {MANIFEST_MEDIA_TYPES}",
         f"https://registry-1.docker.io/v2/{IMAGE}/manifests/{tag}"],
        input=config, text=True,
    )
    for line in output.splitlines():
        header, _, value = line.partition(":")
        if header.lower() == "docker-content-digest" and re.fullmatch(r"sha256:[0-9a-f]{64}", value.strip()):
            print(f"Docker Hub {IMAGE}:{tag} {value.strip()}", flush=True)
            return value.strip()
    raise ValueError(f"Docker Hub returned no manifest digest for {tag}")


def audit_docker(tag, *, published_event=False):
    stable = newest_stable()
    token = json.loads(curl(f"https://auth.docker.io/token?service=registry.docker.io"
                            f"&scope=repository:{IMAGE}:pull"))["token"]
    if published_event and tag != stable:
        # The new highest stable release can be waiting in the promotion queue.
        docker_digest(tag, token)
        return
    stable_digest = docker_digest(stable, token)
    if tag != stable:
        docker_digest(tag, token)
    latest_digest = docker_digest("latest", token)
    if stable_digest != latest_digest:
        raise ValueError(f"Docker latest digest does not match the highest published stable release {stable}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tag", default="", help="Published release to audit (default: highest published stable)")
    parser.add_argument("--attempts", type=int, default=6)
    parser.add_argument("--published-event", action="store_true",
                        help="Check Docker latest only for the highest stable release")
    args = parser.parse_args()
    if args.attempts < 1:
        parser.error("--attempts must be at least 1")
    tag = args.tag or retry("Highest published stable release", newest_stable, args.attempts)
    check_tag(tag)
    release = retry("Release metadata", lambda: api(f"releases/tags/{tag}"), args.attempts)
    if release["draft"] or not release["published_at"]:
        raise ValueError(f"{tag} is not a published release")

    with TemporaryDirectory(prefix="release-audit-") as temporary:
        work = Path(temporary)
        failures = []
        checks = (
            ("Release assets", lambda: audit_assets(tag, work)),
            ("Public README installer", lambda: audit_installer(work)),
            ("Docker manifests", lambda: audit_docker(tag, published_event=args.published_event)),
        )
        for label, check in checks:
            try:
                retry(label, check, args.attempts)
            except CHECK_ERRORS as error:
                failures.append(label)
                print(f"{label}: {error}", file=sys.stderr, flush=True)
        if failures:
            raise ValueError(f"Release audit failed: {', '.join(failures)}")


if __name__ == "__main__":
    try:
        main()
    except CHECK_ERRORS as error:
        sys.exit(str(error))
