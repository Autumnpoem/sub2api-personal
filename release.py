"""Create a self-contained Linux archive from this checkout. Requires Python 3 and Go."""
import argparse
import gzip
import hashlib
import io
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile

VERSION = "1.0.2"
RUNTIME = "s2portal install.sh uninstall.sh sub2-personal.service sub2-personal-edge.service personal.nft Caddyfile".split()
SOURCES = ("README.md LICENSE LICENSE-Go docs/user.png docs/admin.png docs/grant.png "
           "main.go subapi.go accounts.go members.go gateway.go gateway_test.go go.mod "
           "sidebar.css sidebar.js index.html portal.css portal.js verify.py check_portal.py "
           "browser.cjs mock_sub.py test_tunnel.py release.py").split()


def release(arch, output):
    root = Path(__file__).resolve().parent
    label = f"sub2-personal-{VERSION}-linux-{arch}"
    files = {f: (root / f).read_bytes() for f in RUNTIME[1:] + SOURCES}
    with tempfile.TemporaryDirectory(dir=root) as temp:
        target = Path(temp) / "s2portal"
        subprocess.run(["go", "build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w",
                        "-o", str(target), "."], check=True, cwd=root,
                       env=dict(os.environ, GOOS="linux", GOARCH=arch, CGO_ENABLED="0"))
        files["s2portal"] = target.read_bytes()
    files["SHA256SUMS"] = "".join(f"{hashlib.sha256(files[name]).hexdigest()}  {name}\n"
                                  for name in RUNTIME).encode()
    dest = output / (label + ".tar.gz")
    with dest.open("wb") as stream, gzip.GzipFile(filename="", fileobj=stream, mode="wb", mtime=0) as gz:
        with tarfile.open(fileobj=gz, mode="w") as archive:
            for name in sorted(files):
                data = files[name]
                header = tarfile.TarInfo(label + "/" + name)
                header.size = len(data)
                header.mode = 0o755 if name == "s2portal" or name.endswith(".sh") else 0o644
                archive.addfile(header, io.BytesIO(data))
    print(hashlib.sha256(dest.read_bytes()).hexdigest(), dest.name, sep="  ")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--arch", choices=("amd64", "arm64"), default="amd64")
    parser.add_argument("--output", type=Path, default=Path.cwd())
    options = parser.parse_args()
    release(options.arch, options.output)
