# HTTP report renderer

The `http-report` Docker target runs an HTTP service with built-in report templates. Render requests select a version through the URL and supply the report data and evidence. The renderer runs the existing pinned Typst compiler for each report.

```sh
docker build --target http-report -t typst-report-renderer:local .
bash scripts/smoke-http-report.sh typst-report-renderer:local
```

## Cove restore verification v1

Send a `POST` to `/v1/reports/cove-restore-v1` with `Content-Type: application/json` and the `Authorization: Bearer` header. Configure the same high-entropy token in `REPORT_RENDERER_TOKEN` on the renderer. The service listens on port 8080. `GET /healthz` returns 204 once the service is ready.

```json
{
  "report": {
    "site": "Synthetic test site",
    "server": "LAB-SERVER",
    "restore_at": "2026-11-28T00:41:00Z",
    "checked_at": "2026-12-02",
    "verdict": "Needs review",
    "summary": "The test copy started. One check needs review.",
    "reviewed_by": "",
    "checks": [{"label": "Service", "result": "Fail", "detail": "The sample service was stopped."}],
    "records": [{"label": "Source check", "detail": "synthetic-request-id"}]
  },
  "screenshots": []
}
```

Each screenshot has a `caption` and an `image` field containing base64-encoded JPEG or PNG bytes. Cove can send its existing redacted JPEGs directly. Bifrost provides the verdict and reviewer. A blank reviewer produces a draft header on every page. Include the recorded approval timestamp and any override reason in `records` when rendering a final report. Record details can span pages and use the overall request limit. A configured `REPORT_RENDERER_LOGO_PATH` points to a read-only PNG asset supplied by the deployment. Without it the header uses the publisher name. The palette, logo placement and page count come from the same template on every page.

Success returns `200` with `application/pdf`. Invalid or unknown fields return `400`, missing or incorrect credentials return `401`, oversized payloads return `413`, and unsupported media types return `415`. A busy renderer returns `503` and a compiler deadline returns `504`. Compile failures return a generic `500` because Typst diagnostics may contain report data. The request limit is 12 MiB including base64. Each render allows up to ten screenshots, 8,388,608 pixels per screenshot, and 24 million screenshot pixels in total. The service admits one render at a time and takes the compiler's 20-second default deadline.

## Deployment boundary

Use a private service network with egress denied and terminate TLS at an authenticated internal ingress if requests leave the host. Run the container with a read-only root, a bounded `/tmp` tmpfs, dropped capabilities and CPU, memory and process limits. Package any font or Typst package required by a reviewed template in the image. Keep the renderer credential separate from Bifrost storage credentials. The caller stores the PDF and owns retry, review status and screenshot cleanup.

The default Docker target remains the upstream gRPC service. The HTTP target builds a separate executable with no added Go modules or Bifrost worker dependencies.

Set `REPORT_RENDERER_LOOPBACK_ONLY=1` for a same-pod smoke test. The service listens on `127.0.0.1:8080` and the container health check still uses loopback.

For native HTTPS on the private service network, mount the certificate chain,
private key and CA trust bundle read-only. Set `REPORT_RENDERER_TLS_CERT_FILE`,
`REPORT_RENDERER_TLS_KEY_FILE`, `REPORT_RENDERER_TLS_CA_FILE` and
`REPORT_RENDERER_TLS_SERVER_NAME` together. The server verifies its certificate
against the supplied CA and DNS name before listening. The loopback health
check uses HTTPS and verifies the same CA and name. The port stays at 8080 and
TLS 1.2 is the minimum version. With these settings unset, the service uses
plain HTTP for a same-pod test or private ingress with TLS termination.

With HTTPS configured, set `REPORT_RENDERER_TLS_SOCKET` to an absolute Unix
socket path to serve HTTPS over the socket. This mode creates no TCP listener,
and the health check uses the socket with the same CA and DNS name. Mount the
socket directory read-write for the renderer and read-only for the caller.
Only the renderer should be able to write to the directory. The socket is
created with mode `0660` so a caller in the renderer's group can connect. A
pre-existing entry at the socket path prevents startup.

Set `REPORT_RENDERER_TOKEN_FILE` to read the dedicated credential from a
read-only mount of at most 4 KiB. The file may end with a newline. Use one
credential source, either this file or `REPORT_RENDERER_TOKEN`.

## Publishing the HTTP image

Run the **Publish HTTP report renderer** workflow on the Midtown fork's `main` and provide the reviewed commit SHA. The workflow builds the HTTP target, runs the image scan and smoke test, then pushes those tested bytes to `ghcr.io/midtown-technology-group/typst-report-renderer`. Use the digest from the run summary as the deployment pin.
