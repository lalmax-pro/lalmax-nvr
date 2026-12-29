"""Check local fnpack 1.3.4 V1 archives against a trusted developer certificate.
Does not check online revocation, platform trust or app ownership.
"""
import argparse
import base64
import hashlib
import json
from pathlib import Path
import subprocess
import tarfile
import tempfile


def check(ok, message):
    if not ok:
        raise ValueError(message)


def openssl(*args, data):
    return subprocess.run(["openssl", *args], input=data, stdout=subprocess.PIPE, check=True).stdout


def verify(package, certificate):
    trusted_der = openssl("x509", "-outform", "DER", data=certificate)
    fingerprint = hashlib.sha256(trusted_der).hexdigest()
    with tarfile.open(package, "r:gz") as archive, tempfile.TemporaryDirectory() as tmp:
        files = {}
        for member in archive:
            if member.isdir():
                continue
            check(member.isfile() and member.name not in files, f"Unexpected entry: {member.name}")
            files[member.name] = member

        def read(name):
            with archive.extractfile(files[name]) as stream:
                return stream.read()

        metadata = {"META-INF/developer.crt", "META-INF/checksums.json", "META-INF/signature.json"}
        check(metadata.issubset(files), "Unsigned package or incomplete signature metadata")
        der = openssl("x509", "-outform", "DER", data=read("META-INF/developer.crt"))
        check(der == trusted_der, "Unexpected signing certificate")
        sig = json.loads(read("META-INF/signature.json"))
        check(sig["version"] == 1 and sig["algorithm"] == "RSA-SHA256", "Unknown signature format")
        check(sig["certificate_sha256"] == fingerprint, "Wrong certificate fingerprint")
        raw = read("META-INF/checksums.json")
        # The checksum JSON must be kept byte-for-byte, including any whitespace.
        signed = b"FNPACK-SIGNATURE-V1\n" + fingerprint.encode("ascii") + b"\n" + raw
        pub = Path(tmp, "public.pem")
        pub.write_bytes(openssl("x509", "-pubkey", "-noout", data=certificate))
        signature = Path(tmp, "signature.bin")
        signature.write_bytes(base64.b64decode(sig["signature"], validate=True))
        result = openssl("dgst", "-sha256", "-verify", str(pub), "-signature", str(signature), data=signed)
        sums = json.loads(raw)
        check(sums["version"] == 1 and sums["hash"] == "sha256", "Unknown checksum format")
        expected = {item["path"]: item["sha256"] for item in sums["files"]}
        check(len(expected) == len(sums["files"]), "Duplicate checksum entries")
        check(set(expected) == set(files) - metadata, "File list mismatch")
        for name, member in files.items():
            if name in metadata:
                continue
            digest = hashlib.sha256()
            with archive.extractfile(member) as stream:
                for chunk in iter(lambda: stream.read(1024 * 1024), b""):
                    digest.update(chunk)
            check(digest.hexdigest() == expected[name], f"Checksum mismatch: {name}")
        print(f"{package.name}: {result.decode().strip()}, {len(expected)}/{len(expected)} SHA-256 OK")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("certificate", type=Path, help="Trusted developer.crt (PEM)")
    parser.add_argument("packages", type=Path, nargs="+")
    args = parser.parse_args()
    try:
        certificate = args.certificate.read_bytes()
    except OSError as exc:
        parser.error(str(exc))
    for package in args.packages:
        try:
            verify(package, certificate)
        except (OSError, EOFError, tarfile.TarError, ValueError, KeyError, TypeError,
                subprocess.CalledProcessError) as exc:
            parser.exit(1, f"{package.name}: FPK verification failed: {exc}\n")
