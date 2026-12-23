"""Build Windows x64 and both Mac archives from an explicit file list."""
from pathlib import Path
import hashlib
import os
import subprocess
import sys
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parent
DOCS = [
    "README.md", "LICENSE", "THIRD_PARTY.txt", "docs/install.md",
    "docs/for-codex.md", "docs/how-it-works.md",
]
SOURCE = DOCS + [
    ".gitattributes", ".gitignore", "build.py", "go.mod", "go.sum",
    "install-macos.sh", "install-windows.ps1", "bridge_test.go",
    "compat_test.go", "convert.go", "dashboard.go", "dashboard.html",
    "main.go", "media_test.go", "metrics.go", "pair.go", "platform_unix.go",
    "platform_windows.go", "proxy.go", "review_test.go", "search.go",
    "service_log.go", "transport.go", "ttl.go", "video.go",
]


def go(*args, env=None):
    subprocess.run(["go", *args], cwd=ROOT, env=env, check=True)


def build(target, arch, path, quiet=False):
    env = dict(os.environ, GOOS=target, GOARCH=arch, CGO_ENABLED="0")
    flags = "-s -w" + (" -H=windowsgui" if quiet else "")
    go("build", "-buildvcs=false", "-trimpath", "-ldflags=" + flags,
       "-o", str(path), ".", env=env)


def archive(dest, files):
    if dest.suffix == ".zip":
        with zipfile.ZipFile(dest, "w", compression=zipfile.ZIP_DEFLATED) as z:
            for name, path in files:
                z.write(path, name)
    else:
        with tarfile.open(dest, "w:gz") as t:
            for name, path in files:
                info = t.gettarinfo(str(path), "CodexFix/" + name)
                info.uid = info.gid = 0
                info.uname = info.gname = ""
                info.mode = 0o755 if name in ("CodexFix", "install-macos.sh") else 0o644
                with path.open("rb") as stream:
                    t.addfile(info, stream)
    print(dest.name, flush=True)
    return dest


def main():
    out = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else ROOT / "dist"
    out.mkdir(parents=True, exist_ok=True)
    for name in SOURCE:
        path = ROOT / name
        if not path.is_file() or path.resolve() != path:
            raise ValueError("Missing or linked source: " + name)
    go("mod", "verify")
    go("test", "-count=1", "./...")
    go("vet", "./...")
    docs = [(n, ROOT / n) for n in DOCS]
    results = []
    with tempfile.TemporaryDirectory() as tmp:
        stage = Path(tmp)
        win, quiet = stage / "CodexFix.exe", stage / "CodexFix-quiet.exe"
        build("windows", "amd64", win)
        build("windows", "amd64", quiet, True)
        results.append(archive(out / "CodexFix-windows-amd64.zip", [
            (win.name, win), (quiet.name, quiet),
            ("install-windows.ps1", ROOT / "install-windows.ps1"),
        ] + docs))
        for arch in ("arm64", "amd64"):
            mac = stage / "CodexFix"
            build("darwin", arch, mac)
            results.append(archive(out / f"CodexFix-macOS-{arch}.tar.gz", [
                (mac.name, mac), ("install-macos.sh", ROOT / "install-macos.sh"),
            ] + docs))
    results.append(archive(out / "CodexFix-source.zip",
                           [("CodexFix/" + n, ROOT / n) for n in SOURCE]))
    with (out / "SHA256SUMS.txt").open("w", encoding="ascii", newline="\n") as f:
        for path in sorted(results):
            f.write(hashlib.sha256(path.read_bytes()).hexdigest() + "  " + path.name + "\n")


if __name__ == "__main__":
    main()
