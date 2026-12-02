#!/usr/bin/env python3
"""Run the Issue #66 media acceptance against a prebuilt GStreamer NVR image."""

import argparse
import base64
import json
from pathlib import Path
import re
import secrets
import subprocess
import tempfile
import time
from urllib.parse import urlsplit


CONFIG = """server:
  listen: 127.0.0.1:9090
storage:
  root_dir: /data
media:
  mode: embedded
  rtmp_listen_addr: 127.0.0.1:11935
rtmp:
  enabled: true
  port: 11935
  stream_keys:
    test-source: issue66-publisher
auth:
  username: issue66-admin
  password: issue66-admin-pass
  playback_tokens:
    test-source: issue66-source
    other-source: issue66-other
transcoding:
  enabled: true
  threads_per_job: 2
"""

ADMIN = "issue66-admin:issue66-admin-pass"
READER = "issue66-reader:issue66-reader-pass"
SOURCE = "test-source"
TOKEN = "issue66-source"
VARIANTS = f"/api/streams/{SOURCE}/variants"


def docker(*args, timeout=45, check=True):
    return subprocess.run(
        ["docker", *args], check=check, capture_output=True, timeout=timeout,
    )


def wait_until(check, label, timeout=35):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        result = check()
        if result:
            return result
        time.sleep(0.5)
    raise RuntimeError(f"timed out waiting for {label}")


class Instance:
    def __init__(self, name):
        self.name = name

    def exec(self, *args, **kwargs):
        return docker("exec", self.name, *args, **kwargs)

    def request(self, path, *, body=None, user=ADMIN, status=200):
        flags = ["-q", "-S", "-O", "-", "-T", "32"]
        if user:
            flags.extend(["--header", "Authorization: Basic " + base64.b64encode(user.encode()).decode()])
        if body is not None:
            flags.extend(["--header", "Content-Type: application/json", "--post-data", json.dumps(body)])
        result = self.exec("wget", *flags, "http://127.0.0.1:9090" + path, check=False)
        header = result.stderr.decode()
        codes = re.findall(r"HTTP/\d\.\d\s+(\d{3})", header)
        actual = int(codes[-1]) if codes else 0
        if actual != status:
            brief = result.stdout.decode(errors="replace")[:600]
            raise RuntimeError(f"{path.split('?')[0]} expected {status}, got {actual}: {brief or header[:300]}")
        if 200 <= status < 300 and status != 204:
            return json.loads(result.stdout)

    def wait_for_http(self):
        return self.exec("wget", "-q", "-O", "/dev/null", "http://127.0.0.1:9090/api/health", check=False).returncode == 0

    def publish(self):
        return subprocess.Popen(
            ["docker", "exec", self.name, "ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error",
             "-re", "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=25",
             "-f", "lavfi", "-i", "sine=frequency=997:sample_rate=44100",
             "-c:v", "libx264", "-threads", "2", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "25",
             "-c:a", "aac", "-f", "flv", "rtmp://127.0.0.1:11935/live/test-source?stream_key=issue66-publisher"],
            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE,
        )

    def active_source(self, publisher):
        if publisher.poll() is not None:
            raise RuntimeError("synthetic publisher exited: " + publisher.stderr.read().decode())
        streams = self.request("/api/streams")["streams"] or []
        return any(stream["stream_id"] == SOURCE and stream["active"] for stream in streams)

    def create_job(self, backend, policy):
        profile = self.request("/api/transcoding/profiles", status=201, body={
            "id": f"{backend}-e2e", "name": backend, "backend": backend,
            "video": {"codec": "h264", "encoder": "x264enc" if backend == "gstreamer" else "libx264",
                      "max_width": 640, "max_height": 360, "fps": 15, "bitrate_kbps": 650, "gop_frames": 15},
            "audio": {"codec": "aac", "sample_rate": 48000, "channels": 1, "bitrate_kbps": 64},
        })
        report = self.request(f"/api/transcoding/profiles/{profile['id']}/probe", body={})
        if not report["can_enable"]:
            raise RuntimeError(f"{backend} capability check failed: {report['checks']}")
        return self.request("/api/transcoding/jobs", status=201, body={
            "id": f"{backend}-job", "source": {"engine_id": "embedded", "stream_id": SOURCE, "app_name": "live"},
            "profile_id": profile["id"], "profile_revision": profile["revision"],
            "enabled": True, "run_policy": policy,
        })

    def inspect(self, target, rtsp=False):
        options = ["-rtsp_transport", "tcp"] if rtsp else []
        return json.loads(self.exec("ffprobe", "-v", "error", *options,
                                    "-show_streams", "-of", "json", target).stdout)["streams"]

    def decode(self, target, rtsp=False, user=None):
        options = ["-rtsp_transport", "tcp"] if rtsp else []
        if user:
            basic = base64.b64encode(user.encode()).decode()
            options.extend(["-headers", f"Authorization: Basic {basic}\r\n"])
        result = self.exec("ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", *options,
                           "-i", target, "-t", "5", "-map", "0:v:0", "-map", "0:a:0",
                           "-progress", "pipe:1", "-f", "null", "-", check=False)
        if result.returncode:
            raise RuntimeError(f"FFmpeg decode failed (RTSP={rtsp}): " +
                               re.sub(r"token=[^\s]+", "token=[redacted]", result.stderr.decode())[:900])
        progress = dict(line.split("=", 1) for line in result.stdout.decode().splitlines() if "=" in line)
        if int(progress.get("frame", 0)) < 60 or int(progress.get("out_time_us", 0)) < 4_000_000:
            raise RuntimeError(f"insufficient decoded media (RTSP={rtsp}): {progress}")



def verify(nvr, publisher):
    wait_until(lambda: nvr.active_source(publisher), "source to come online")
    print(nvr.exec("gst-launch-1.0", "--version").stdout.decode().splitlines()[0], flush=True)
    print(nvr.exec("ffmpeg", "-version").stdout.decode().splitlines()[0], flush=True)
    for credential, role in ((ADMIN, "super_admin"), (READER, "user")):
        username, password = credential.split(":")
        nvr.request("/api/users/", body={"username": username, "password": password, "role": role}, status=201)
    job = nvr.create_job("gstreamer", "on_demand")
    variant = f"{VARIANTS}/{job['id']}"
    generation = job["generation"]
    nvr.request(VARIANTS, user=READER, status=403)
    nvr.request(f"{VARIANTS}?token={TOKEN}", user=None, status=401)
    variants = nvr.request(f"{VARIANTS}?token={TOKEN}", user=READER)["variants"]
    assert any(v["job_id"] == job["id"] and v["run_policy"] == "on_demand" for v in variants)
    nvr.request(f"{variant}/leases?generation={generation}&token=issue66-other", user=READER, body={}, status=403)
    nvr.request(f"/api/streams/other-source/variants/{job['id']}/leases?generation={generation}&token=issue66-other",
                user=READER, body={}, status=404)
    lease = nvr.request(f"{variant}/leases?generation={generation}&wait_ms=20000&token={TOKEN}",
                        user=READER, body={}, status=201)["lease"]
    nvr.request(f"{variant}/play?token=issue66-other", user=READER, status=403)
    nvr.request(f"{variant}/stream.flv?token=issue66-other", user=READER, status=403)
    target = nvr.request(f"{variant}/play?token={TOKEN}", user=READER)
    nvr.request(f"{VARIANTS}/leases/renew?token={TOKEN}", user=READER, body={"token": lease["token"]})
    nvr.request("/api/streams/other-source/variants/leases/release?token=issue66-other",
                user=READER, body={"token": lease["token"]}, status=404)
    url = target.get("URL") or target["url"]
    assert urlsplit(url).scheme == "rtsp"
    unauthorized = url.split("?", 1)[0] + "?token=" + TOKEN
    denied = nvr.exec("ffprobe", "-v", "error", "-rtsp_transport", "tcp", unauthorized, check=False)
    assert denied.returncode != 0, "original token was accepted directly on the private physical output"
    codecs = nvr.inspect(url, rtsp=True)
    video = next(s for s in codecs if s["codec_type"] == "video")
    audio = next(s for s in codecs if s["codec_type"] == "audio")
    assert (video["codec_name"], video["width"], video["height"]) == ("h264", 640, 360)
    assert (audio["codec_name"], audio["sample_rate"], audio["channels"]) == ("aac", "48000", 1)
    nvr.decode(url, rtsp=True)
    print("PASS GStreamer: 5 s RTSP decode, H.264 640x360 + AAC 48 kHz mono", flush=True)
    nvr.decode(f"http://127.0.0.1:9090{variant}/stream.flv?token={TOKEN}", user=READER)
    nvr.request(f"{VARIANTS}/leases/release?token={TOKEN}", user=READER, body={"token": lease["token"]}, status=204)
    print("PASS source authorization: reader catalog, RTSP/FLV decode and lease lifecycle; anonymous and cross-source denied", flush=True)

    job = nvr.create_job("ffmpeg", "manual")
    generation = job["generation"]
    job_api = f"/api/transcoding/jobs/{job['id']}"
    nvr.request(f"{job_api}/start?generation={generation}", body={}, status=202)
    wait_until(lambda: any(v["job_id"] == job["id"] and v["state"] == "running"
                          for v in nvr.request(f"{VARIANTS}?token={TOKEN}")["variants"]), "FFmpeg output")
    nvr.request(f"{job_api}/record/start?generation={generation}", body={}, status=201)
    time.sleep(7)
    nvr.request(f"{job_api}/record/stop?generation={generation}", body={}, status=204)
    recordings = nvr.request(f"/api/recordings?camera_id={SOURCE}")["recordings"]
    assert len(recordings) == 1 and recordings[0]["frame_count"] > 30, recordings
    recording = recordings[0]["file_path"]
    codecs = nvr.inspect(recording)
    assert {s["codec_name"] for s in codecs} == {"h264", "aac"}
    nvr.decode(recording)
    raw = nvr.exec("ffmpeg", "-nostdin", "-loglevel", "error", "-i", recording, "-map", "0:v:0",
                   "-c:v", "copy", "-bsf:v", "h264_mp4toannexb", "-frames:v", "12", "-f", "h264", "pipe:1").stdout
    slices = [nal for nal in re.split(rb"\x00\x00(?:\x00)?\x01", raw) if nal and nal[0] & 31 in (1, 5)]
    assert len(slices) > 12, f"sample did not contain multiple slices: {len(slices)} slices / 12 frames"
    print(f"PASS FFmpeg default two-thread derived recording: {len(slices)} slices / 12 frames, strict MP4 decode",
          flush=True)
    nvr.request(f"{job_api}/stop?generation={generation}", body={}, status=204)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("image", help="image built with WITH_GSTREAMER=true")
    args = parser.parse_args()
    name = "nvr-issue66-" + secrets.token_hex(5)
    with tempfile.TemporaryDirectory(prefix="nvr-issue66-") as folder:
        config = Path(folder) / "lalmax-nvr.yaml"
        config.write_text(CONFIG)
        nvr = Instance(name)
        publisher = None
        try:
            docker("run", "-d", "--rm", "--name", name, "--network", "none",
                   "--tmpfs", "/data:uid=1000,gid=1000,mode=0770",
                   "--mount", f"type=bind,source={config},target=/issue66.yaml,readonly",
                   args.image, "-config", "/issue66.yaml")
            wait_until(nvr.wait_for_http, "isolated NVR HTTP")
            publisher = nvr.publish()
            verify(nvr, publisher)
        except (RuntimeError, AssertionError, subprocess.SubprocessError):
            log = docker("logs", "--tail", "35", name, check=False)
            print(re.sub(r"(?i)(token|stream_key)=[^\s\"']+", r"\1=[redacted]", (log.stdout + log.stderr).decode()))
            raise
        finally:
            docker("rm", "-f", name, check=False)
            if publisher is not None:
                publisher.communicate(timeout=10)


if __name__ == "__main__":
    main()
