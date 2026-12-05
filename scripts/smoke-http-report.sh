#!/usr/bin/env bash
set -euo pipefail

image=${1:?pass the locally built http-report image}
container=''
cleanup() {
  if [[ -n $container ]]; then docker rm -f "$container" >/dev/null; fi
}
trap cleanup EXIT

# This credential is a fixture. The listener is exposed to local test clients only.
token=test-only-0123456789abcdef0123456789
container=$(docker run -d --read-only --cap-drop=ALL --security-opt=no-new-privileges \
  --cpus=1 --memory=256m --pids-limit=64 --tmpfs /tmp:rw,noexec,nosuid,nodev,size=64m,mode=1777 \
  -p 127.0.0.1::8080 -e REPORT_RENDERER_TOKEN="$token" "$image")
address=http://$(docker port "$container" 8080/tcp)
for _ in $(seq 1 20); do
  if docker exec "$container" /bin/typst-report-renderer healthcheck; then break; fi
  sleep 1
done
docker exec "$container" /bin/typst-report-renderer healthcheck

python3 - "$address" "${2:-}" <<'PY'
import base64
import json
from pathlib import Path
import struct
import sys
from urllib.error import HTTPError
from urllib.request import Request, urlopen
import zlib

address, output = sys.argv[1:]
route = address + "/v1/reports/cove-restore-v1"
try:
    urlopen(Request(route, method="POST"), timeout=5).close()
except HTTPError as error:
    assert error.code == 401, error.code
else:
    raise AssertionError("unauthenticated render was accepted")

report = {
    "site": "Synthetic test site",
    "server": "LAB-SERVER",
    "restore_at": "2026-11-28T00:41:00Z",
    "checked_at": "2026-12-02",
    "verdict": "Needs review",
    "summary": "The test copy started. One check needs review.",
    "checks": [{"label": "Service", "result": "Fail", "detail": "The sample service was stopped."}],
}
def chunk(kind, data):
    return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))

width, height = 480, 240
header = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
line = b"\0" + bytes([0, 35, 60]) * width
pixels = chunk(b"IDAT", zlib.compress(line * height))
png = base64.b64encode(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", header) + pixels + chunk(b"IEND", b"")).decode()
payload = {"report": report, "screenshots": [{"caption": "Synthetic evidence", "image": png}]}
headers = {"Authorization": "Bearer test-only-0123456789abcdef0123456789", "Content-Type": "application/json"}
for reviewer, name in (("", "draft"), ("Sample reviewer", "reviewed")):
    report["reviewed_by"] = reviewer
    if reviewer:
        report["summary"] = "\n".join([f"Summary line {number}." for number in range(1, 81)])
        report["records"] = [
            {"label": "Source check", "detail": "synthetic-request-id"},
            {"label": "Approved at", "detail": "2026-12-03T10:30:00Z"},
            {"label": "Approval override", "detail": (
                "Synthetic override noted by technician. " * 100 + "End of synthetic override."
            )},
        ]
    request = Request(route, json.dumps(payload).encode(), headers)
    with urlopen(request, timeout=35) as response:
        assert response.status == 200 and response.headers.get_content_type() == "application/pdf"
        pdf = response.read()
    assert pdf.startswith(b"%PDF-")
    if output:
        (Path(output) / f"{name}.pdf").write_bytes(pdf)
PY
[[ $(docker inspect --format '{{.Config.User}}' "$container") == 'nonroot:nonroot' ]]
printf 'Authenticated synthetic PDF rendered. Read-only root, non-root user and unauthenticated rejection verified.\n'
