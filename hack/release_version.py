"""Check VERSION and reconcile the stable release into a version-only PR."""

import argparse
import base64
import json
import os
from pathlib import Path
import re
import subprocess
import sys

REPO = os.environ.get("GITHUB_REPOSITORY", "alswl/excalidraw-room-go")
BASE = "master"
VERSION = Path(__file__).resolve().parent.parent / "VERSION"
NUMBER = r"(?:0|[1-9][0-9]*)"
STABLE = rf"v({NUMBER})\.({NUMBER})\.({NUMBER})"
IDENTIFIER = r"(?:0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*)"
# Keep this rule and length limit aligned with the CLI and Docker tag jobs.
MAX_TAG_LENGTH = 128
TAG = re.compile(rf"{STABLE}(?:-{IDENTIFIER}(?:\.{IDENTIFIER})*)?", re.ASCII)


def version_key(tag):
    match = re.fullmatch(STABLE, tag, re.ASCII)
    if not match or len(tag) > MAX_TAG_LENGTH:
        raise ValueError(f"Expected a stable version tag such as v0.2.0, got {tag!r}")
    return tuple(map(int, match.groups()))


def check_tag(tag):
    # Docker tags are limited to 128 ASCII characters and cannot contain '+'.
    if len(tag) > MAX_TAG_LENGTH or not TAG.fullmatch(tag):
        raise ValueError(f"Expected a CLI and Docker compatible version tag, got {tag!r}")


def api(endpoint, *args):
    output = subprocess.check_output(
        ["gh", "api", f"repos/{REPO}/{endpoint}", *args], text=True
    )
    return json.loads(output)


def newest_stable():
    pages = api("releases?per_page=100", "--paginate", "--slurp")
    stable = [
        release["tag_name"]
        for page in pages
        for release in page
        if release["published_at"] and not release["draft"] and not release["prerelease"]
        and len(release["tag_name"]) <= MAX_TAG_LENGTH
        and re.fullmatch(STABLE, release["tag_name"], re.ASCII)
    ]
    if not stable:
        raise ValueError("No published stable version tags were found")
    return max(stable, key=version_key)


def development_version(content):
    match = re.fullmatch(rf"({STABLE})-dev\n?", content, re.ASCII)
    if not match:
        raise ValueError("VERSION must contain a stable version followed by -dev")
    return match[1]


def check_version():
    current = development_version(VERSION.read_text(encoding="ascii"))
    stable = newest_stable()
    if version_key(current) < version_key(stable):
        raise ValueError(f"VERSION is {current}-dev; update it to at least {stable}-dev")
    print(f"VERSION {current}-dev covers latest stable {stable}")


def read_version(ref):
    file = api(f"contents/VERSION?ref={ref}")
    return development_version(base64.b64decode(file["content"]).decode("ascii")), file["sha"]


def sync_version(apply):
    stable = newest_stable()
    base_sha = api(f"git/ref/heads/{BASE}")["object"]["sha"]
    current, _ = read_version(base_sha)
    if version_key(current) >= version_key(stable):
        print(f"{BASE} already has {current}-dev for latest stable {stable}")
        return

    branch = f"automation/version-{stable}"
    target = f"{stable}-dev"
    title = f"Update VERSION to {target}"
    print(f"{BASE} has {current}-dev; {branch} would set VERSION to {target}")
    if not apply:
        return

    prs = api(f"pulls?state=all&base={BASE}&head={REPO.split('/')[0]}:{branch}")
    if prs:
        if prs[0]["state"] != "open":
            raise ValueError(f"Version PR already closed: {prs[0]['html_url']}. Review it before retrying.")
        print(f"Version PR already open: {prs[0]['html_url']}")
        return

    ref = f"refs/heads/{branch}"
    refs = api(f"git/matching-refs/heads/{branch}")
    if not any(item["ref"] == ref for item in refs):
        api("git/refs", "--method", "POST", "-f", f"ref={ref}", "-f", f"sha={base_sha}")

    files = api(f"compare/{base_sha}...{branch}")["files"]
    branch_version, file_sha = read_version(branch)
    if files and ([(file["filename"], file["status"]) for file in files] != [("VERSION", "modified")]
                  or branch_version != stable):
        raise ValueError(f"Unexpected changes on {branch}; review the branch before retrying.")
    if branch_version != stable:
        if branch_version != current:
            raise ValueError(f"{branch} has an unexpected VERSION; review the branch before retrying.")
        content = base64.b64encode(f"{target}\n".encode("ascii")).decode("ascii")
        api("contents/VERSION", "--method", "PUT", "-f", f"branch={branch}",
            "-f", f"message={title}", "-f", f"sha={file_sha}", "-f", f"content={content}")

    pr = api("pulls", "--method", "POST", "-f", f"base={BASE}", "-f", f"head={branch}",
             "-f", f"title={title}", "-f",
             f"body=Set VERSION to `{target}` after the stable `{stable}` release. "
             "Approve workflow runs if GitHub requests approval for this automated PR.")
    print(pr["html_url"])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    subcommands = parser.add_subparsers(dest="command", required=True)
    subcommands.add_parser("check")
    subcommands.add_parser("tag").add_argument("tag")
    subcommands.add_parser("sync").add_argument("--apply", action="store_true")
    args = parser.parse_args()
    if args.command == "check":
        check_version()
    elif args.command == "tag":
        check_tag(args.tag)
        print(f"Valid release tag: {args.tag}")
    else:
        sync_version(args.apply)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
