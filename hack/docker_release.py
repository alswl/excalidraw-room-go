"""Protect version images and promote the highest published stable release."""

import argparse
import json
import re
import subprocess
import sys
from urllib.error import HTTPError
from urllib.parse import quote, urlencode
from urllib.request import Request, urlopen

from release_audit import CHECK_ERRORS, IMAGE, MANIFEST_MEDIA_TYPES, retry
from release_version import check_tag, newest_stable, version_key

DIGEST = re.compile(r"sha256:[0-9a-f]{64}")


def manifest_digest(tag):
    """Return the manifest digest, or None only on a registry 404."""
    query = urlencode({"service": "registry.docker.io", "scope": f"repository:{IMAGE}:pull"})
    with urlopen(f"https://auth.docker.io/token?{query}", timeout=15) as response:
        token = json.load(response)["token"]

    request = Request(
        f"https://registry-1.docker.io/v2/{IMAGE}/manifests/{quote(tag, safe='')}",
        headers={"Accept": MANIFEST_MEDIA_TYPES},
        method="HEAD",
    )
    request.add_unredirected_header("Authorization", f"Bearer {token}")
    try:
        with urlopen(request, timeout=15) as response:
            digest = response.headers.get("Docker-Content-Digest", "")
    except HTTPError as error:
        if error.code == 404:
            return None
        raise
    if not DIGEST.fullmatch(digest):
        raise ValueError(f"Docker Hub returned an invalid manifest digest for {tag}")
    return digest


def version_image_exists(tag, event):
    if event == "workflow_dispatch":
        try:
            version_key(tag)
        except ValueError:
            # Explicit latest and other manual aliases remain writable.
            return False
    else:
        check_tag(tag)
    return manifest_digest(tag) is not None


def is_highest(tag):
    highest = newest_stable()
    if highest == tag:
        return True
    if version_key(highest) > version_key(tag):
        print(f"Skipping {tag}; {highest} is the highest published stable release.", file=sys.stderr)
        return False
    raise ValueError(f"Waiting for {tag} to appear as a published stable release")


def resolve_digest(tag, attempts=12):
    try:
        version_key(tag)
    except ValueError:
        print(f"Skipping promotion for non-stable tag {tag!r}.", file=sys.stderr)
        return None

    def resolve():
        if not is_highest(tag):
            return None
        digest = manifest_digest(tag)
        if digest is None:
            raise ValueError(f"Waiting for Docker image {IMAGE}:{tag}")
        return digest

    return retry("Docker promotion readiness", resolve, attempts)


def promote(tag, digest):
    version_key(tag)
    if not DIGEST.fullmatch(digest):
        raise ValueError("Expected a SHA-256 image manifest digest")
    # Another stable release may have been published during registry setup.
    if retry("Docker promotion eligibility", lambda: is_highest(tag), 3):
        subprocess.run(
            ["docker", "buildx", "imagetools", "create", "--prefer-index=false",
             "--tag", f"{IMAGE}:latest", f"{IMAGE}@{digest}"],
            check=True,
            timeout=120,
        )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation", choices=("exists", "resolve", "promote"))
    parser.add_argument("--tag", required=True)
    parser.add_argument("--digest", default="")
    parser.add_argument("--event", choices=("push", "workflow_dispatch"), default="push")
    args = parser.parse_args()
    try:
        if args.operation == "exists":
            print("true" if version_image_exists(args.tag, args.event) else "false")
        elif args.operation == "resolve":
            print(resolve_digest(args.tag) or "")
        else:
            promote(args.tag, args.digest)
    except (*CHECK_ERRORS, KeyError) as error:
        print(error, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
