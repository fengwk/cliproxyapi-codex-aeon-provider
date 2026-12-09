"""Pack a locally built native plugin without contacting the store or publishing a release."""
import hashlib
import json
import os
import pathlib
import re
import subprocess
import sys
import zipfile

ROOT = pathlib.Path(__file__).resolve().parents[1]
PLUGIN = "cliproxyapi-codex-aeon-provider"


def git(*args):
    return subprocess.check_output(["git", *args], cwd=ROOT, text=True).strip()


def main():
    version = os.environ.get("VERSION", "")
    if not re.fullmatch(r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-dev)?", version):
        sys.exit("Set VERSION through make package (expected X.Y.Z or X.Y.Z-dev)")
    goos, goarch = subprocess.check_output(["go", "env", "GOOS", "GOARCH"], text=True).split()
    ext = {"linux": "so", "darwin": "dylib", "freebsd": "so", "windows": "dll"}[goos]
    lib = ROOT / "dist" / goos / goarch / f"{PLUGIN}.{ext}"
    if not lib.is_file():
        sys.exit("Missing native library; run make build first")
    out = ROOT / "dist" / "pkg"
    out.mkdir(parents=True, exist_ok=True)
    archive = out / f"{PLUGIN}_{version}_{goos}_{goarch}.zip"
    sdk = subprocess.check_output(["go", "list", "-m", "github.com/router-for-me/CLIProxyAPI/v8"],
                                  cwd=ROOT, text=True).strip()
    metadata = {"id": PLUGIN, "version": version, "goos": goos, "goarch": goarch,
                "sdk": sdk, "commit": git("rev-parse", "HEAD")}
    with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as z:
        for path in (lib, ROOT / "LICENSE", ROOT / "NOTICE", ROOT / "README.md", ROOT / "config.example.yaml"):
            z.write(path, path.name)
        z.write(ROOT / "docs" / "architecture.svg", "docs/architecture.svg")
        z.writestr("metadata.json", json.dumps(metadata, indent=2) + "\n")
    with archive.open("rb") as f:
        digest = hashlib.sha256()
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            digest.update(chunk)
    (out / (archive.name + ".sha256")).write_text(f"{digest.hexdigest()}  {archive.name}\n", encoding="ascii")
    print(archive)


if __name__ == "__main__":
    main()
