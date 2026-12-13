#!/usr/bin/env python3
"""Sync or verify TECHO5's read-only jarvis-speaker module snapshot."""
import argparse
import hashlib
import io
import os
import pathlib
import shutil
import subprocess
import tarfile
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[1]
DESTINATION = ROOT / "echod" / "third_party" / "jarvis-speaker"
ALLOWED = {"core", "go.mod", "go.sum"}


def archive(repository, commit):
    commit = subprocess.run(
        ["git", "-C", repository, "rev-parse", commit + "^{commit}"],
        check=True, text=True, capture_output=True,
    ).stdout.strip()
    if len(commit) != 40:
        raise ValueError("a full commit is required")
    data = subprocess.run(
        ["git", "-C", repository, "archive", commit, "core", "go.mod", "go.sum"],
        check=True, capture_output=True,
    ).stdout
    stage = pathlib.Path(tempfile.mkdtemp(prefix=".jarvis-speaker-", dir=DESTINATION.parent))
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:") as source:
        for member in source.getmembers():
            path = pathlib.PurePosixPath(member.name)
            if path.parts[0] not in ALLOWED or member.issym() or member.islnk():
                raise ValueError("unexpected archive member: " + member.name)
            if member.isdir():
                continue
            if not member.isfile():
                raise ValueError("non-regular archive member: " + member.name)
            target = stage.joinpath(*path.parts)
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(source.extractfile(member).read())
    (stage / "PINNED_COMMIT").write_text(commit + "\n")
    return stage


def hashes(root):
    return {
        str(path.relative_to(root)): hashlib.sha256(path.read_bytes()).hexdigest()
        for path in root.rglob("*") if path.is_file()
    }


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--repository", required=True)
    parser.add_argument("--commit", required=True)
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    stage = archive(args.repository, args.commit)
    try:
        if args.check:
            if hashes(stage) != hashes(DESTINATION):
                raise SystemExit("jarvis-speaker snapshot differs from the pinned source")
            print("jarvis-speaker snapshot matches " + (stage / "PINNED_COMMIT").read_text().strip())
            return
        if DESTINATION.exists():
            shutil.rmtree(DESTINATION)
        os.replace(stage, DESTINATION)
        print("jarvis-speaker snapshot updated to " + (DESTINATION / "PINNED_COMMIT").read_text().strip())
    finally:
        if stage.exists():
            shutil.rmtree(stage)


if __name__ == "__main__":
    main()
