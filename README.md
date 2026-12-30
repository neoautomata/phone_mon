# PhoneMon

PhoneMon records screen time, picture-in-picture (PiP) usage, hotspot activity, and locked media playback across Android, Linux, and Windows.
It supplements Google Family Link and Microsoft Family Safety with 5-minute timelines, PiP overlap detection, locked audio tracking, and tamper auditing.

## Architecture

```mermaid
flowchart LR
  Phone["Android App (mTLS PKCS#12)"] -->|"HTTPS + Client Cert"| Proxy["Reverse Proxy (Nginx or Caddy)"]
  Linux["Linux Root Daemon (mTLS PEM)"] -->|"HTTPS + Client Cert"| Proxy
  Win["Windows SYSTEM Service (mTLS PEM)"] -->|"HTTPS + Client Cert"| Proxy
  Proxy -->|"GET/POST /ingest/v1/* + X-Client-Cert-CN"| Server["phonemon-server (:8080)"]
  Browser["Parent Browser"] -->|"HTTPS (OAuth2 or Private LAN)"| Proxy
  Proxy -->|"GET/POST/DELETE / and /api/v1/*"| Server
  Server -->|"SQLite WAL (0600)"| DB["SQLite Database"]
```

PhoneMon runs four components:

1. **Android app (`android/`, `com.neoautomata.phonemon.app`)**: Collects usage events, PiP window overlays, hotspot intervals, and locked media playback into local SQLite storage. It sends signed JSON batches over HTTPS with a PKCS#12 client certificate.
1. **Linux root agent (`desktop/`, `install-linux.sh`)**: Runs as a `root` systemd daemon (`phonemon-agentd`), aggregates multi-session `systemd-logind` state per UID, and monitors only allowlisted Linux UIDs. It embeds GNOME 46–49+ Wayland, KDE Plasma 6 (pure-Go session D-Bus listener `com.neoautomata.PhoneMonHelper`), X11 (`xprop`), wlroots (Hyprland/Sway), and PipeWire monitoring with `/proc/<pid>` UID ownership checks. It uses TPM 2.0 (`/dev/tpmrm0`) ECDSA P-256 keys when available and falls back to a `root`-owned `0600` software key on any TPM error.
1. **Windows SYSTEM service (`desktop/`, `windows/`)**: Runs as `NT AUTHORITY\SYSTEM` (`PhoneMonService`) on Windows 10 and 11 (x64 and ARM64, Home and Pro). It checks live WTS session SIDs before spawning per-session UI and media helpers. It also monitors hotspot, VPN, and Event 4616, and serves read-only 7-day `status` over a hardened SID-authenticated Named Pipe. It uses Windows TPM 2.0 CNG keys and writes a `.tpm` marker so transient boot TPM errors fail closed for SCM retry. When TPM is unavailable during initial pairing, it falls back to a `SYSTEM`-protected `0600` software key.
1. **Go server (`server/`)**: Stores batches in SQLite and serves an embedded web dashboard. It separates public report ingestion (`/ingest/v1/`) from the private dashboard (`/` and `/api/v1/`).

### Detection methods and local UI

- **App and screen time**: Uses `UsageStatsManager.queryEvents` for millisecond intervals. The server aggregates intervals into configurable buckets (default 5 minutes).
- **Picture-in-picture**: Uses an `AccessibilityService` with `flagRetrieveInteractiveWindows` and `canRetrieveWindowContent="true"`. Android requires `canRetrieveWindowContent="true"` so the service can read each window root `packageName`. The service inspects window bounds, `packageName`, and PiP flags without traversing child text nodes or reading screen text.
- **Locked media**: Uses a `NotificationListenerService` with `MediaSessionManager`, `PowerManager`, `KeyguardManager`, and `AudioManager`. It records playback while the screen stays locked or unlocked, and labels audio output (`earphones_bt`, `earphones_wired`, `speaker`, or `other`). It also collects track title and artist metadata for the server and web dashboard.
- **Wi-Fi hotspot**: Detects hotspot start, stop, and duration through `WIFI_AP_STATE_CHANGED` broadcasts, active tethering network interfaces (`ap0`, `ap1`, `wlan1`, `swlan*`, `softap*`, and related prefixes), and system hotspot notifications.
- **Local 7-day Activity UI**: A bottom navigation bar separates **Activity** from **Settings**. **Activity** shows the last 7 days in 15-minute intervals, daily totals, and per-app foreground totals. It excludes media titles, media artists, tamper events, and check-in markers.
- **Tamper detection and liveness**: The app records a local heartbeat in SQLite on every configured report interval. The default is 15 minutes, with a range of 5 to 1440 minutes on Android and 1 to 1440 minutes on Linux and Windows. This runs even while offline. Each heartbeat records Usage Access, Notification Access, Accessibility, and Battery Optimization status, and uploads on the next allowed network connection. Android also reports immediately on boot, app update, allowed network return, detected clock jumps, service disconnect, and best-effort shutdown. The server pushes per-device report intervals from **Settings** to clients on `/ingest/v1/pair`, `/ingest/v1/ping`, and `/ingest/v1/report`. The server records check-ins at server time on `GET /ingest/v1/ping` and on accepted or duplicate `POST /ingest/v1/report` uploads (`endpoint="report"`). The dashboard timeline marks each block as **Alive**, **Permissions OFF**, or **No Heartbeat** (offline, force-stopped, or uninstalled) alongside live check-in markers.

## Security model

> [!WARNING]
> **PhoneMon requires a reverse proxy to operate securely.** `phonemon-server` has no built-in TLS, client-certificate checks, or dashboard user login on `/` or `/api/v1/*`. Never expose `phonemon-server` directly to the public internet or an untrusted network.

Place `phonemon-server` behind a reverse proxy (such as Caddy or Nginx) that enforces every boundary below:

1. **Enforce HTTPS and mTLS on `/ingest/v1` and `/ingest/v1/*`** (or your configured `-ingest-prefix`). Require a client certificate signed by your private CA. Reject requests without a checked certificate (`403`).
1. **Overwrite `X-Client-Cert-CN` on ingest routes**: Replace (never append) `X-Client-Cert-CN` with the checked certificate subject DN or Common Name (CN) so clients cannot spoof identity headers.
1. **Authenticate `/` and `/api/v1/*`**: Require user authentication (for example, OAuth2/SSO at the proxy) or restrict those routes to trusted private LAN IPs. Strip `X-Client-Cert-CN` on non-ingest routes.
1. **Isolate the upstream server port**: Bind `phonemon-server` to `127.0.0.1:8080` (default). Or set `-trusted-proxies` alongside network ACLs so only your reverse proxy and local healthchecks reach port `8080`. Otherwise, callers can bypass proxy authentication or forge `X-Client-Cert-CN`.
1. **Keep fail-closed defaults enabled**: Run `phonemon-server` with `-require-cert-header=true` and `-require-device-sig=true` (both default to `true`). `phonemon-server` refuses to start (exit code `2`) on a non-loopback `-listen` address when `-require-cert-header=true` and `-trusted-proxies` is empty.

The server enforces ten core protections:

- **Trusted proxy peer and HTTPS origin check**: `-trusted-proxies` (`PHONEMON_TRUSTED_PROXIES`) defaults to empty (disabled). `phonemon-server` refuses to start (exit code `2`) on non-loopback `-listen` addresses when `-require-cert-header=true` and `-trusted-proxies` is empty. It also rejects IPv4-mapped IPv6 CIDR prefixes shorter than `/96` with exit code `2`. When set to comma-separated IPs or CIDRs, the server rejects unlisted peer IPs with `403`. It also requires an `https` `Origin` or `Referer` on mutating `/api/v1/*` requests when `X-Forwarded-Proto: https` is present.
- **Fail-closed certificate header check**: `-require-cert-header` defaults to `true`. The server rejects ingest requests that omit the certificate header (`401`) or send duplicate headers (`400`).
- **Fail-closed device signature check**: `-require-device-sig` defaults to `true`. `/ingest/v1/report`, `/ingest/v1/app/*`, and `/ingest/v1/client/*` fail closed with `401` on all unsigned requests. Even with `-require-device-sig=false`, paired devices still require valid signatures on `/ingest/v1/app/*` and `/ingest/v1/client/*`.
- **Client certificate CN normalization**: `NormalizeClientCertCN` extracts `CN=` from bare CN strings, OpenSSL slash-delimited DNs (`/CN=pm.example.com`), and RFC 2253 comma-delimited DNs (`CN=pm.example.com,O=Org`). It also unescapes RFC 2253 backslash sequences.
- **Device ownership binding**: SQLite binds each `device_id` to its first `client_cert_cn`. Ingest requests (`ping`, `pair`, and `report`) for an existing `device_id` with a different `client_cert_cn` fail with HTTP `403`.
- **Time and history bounds**: `POST /ingest/v1/report` rejects `sent_at_ms` drift beyond 5 minutes (`409`) and future timestamps beyond 5 minutes (`409`). It rejects batches containing sessions with `end_ms` or heartbeats before `last_reported_point_ms` (`409` and `report_backdated_data`). It logs `report_backdated_start` when a session starts more than 2 hours before `last_reported_point_ms`. It persists `integrity_alerts` atomically with accepted batches and on authenticated `409` rejections. Authenticated `409` rejections (clock drift, future data, and backdated data) also advance `last_seq` atomically so rejected requests cannot replay. `GET /ingest/v1/ping` requires signatures from paired devices (`401` and `ping_unsigned` if unsigned) and allows unsigned pre-pairing checks from unpaired devices. It logs `ping_clock_drift` when `phone_time_ms` differs from server time by more than 5 minutes.
- **Same-origin dashboard protection**: `POST`, `DELETE`, `PUT`, and `PATCH` requests to `/api/v1/*` check `Sec-Fetch-Site` (`same-origin` or `none`) and compare `Origin` against `Host` (`403` on mismatch). They also require an `https` `Origin` (or `Referer` when `Sec-Fetch-Site` and `Origin` are absent) over TLS or when `X-Forwarded-Proto: https` arrives from a trusted proxy.
- **JSON media type check**: `POST /ingest/v1/pair`, `/api/v1/devices/rename`, `/api/v1/profiles`, `/api/v1/devices/profile`, `/api/v1/devices/checkin-mode`, and `/api/v1/devices/report-interval` require `Content-Type: application/json` (`415` otherwise). Non-empty `POST /api/v1/pairing/start` and `/api/v1/unlock/start` requests also require `Content-Type: application/json`.
- **Browser and cache headers**: All responses set `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, and `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'`. All JSON responses set `Cache-Control: no-store`.
- **Database file permissions**: `phonemon-server` sets mode `0600` on file-backed SQLite databases and their `-wal` and `-shm` sidecar files. It rejects symlinks on those paths and enables WAL mode and foreign keys.

The Android app enforces seven local protections:

- **Hardware-backed signing key**: `DeviceKeyStore` generates a non-extractable ECDSA P-256 key pair inside Android Keystore hardware (StrongBox with TEE fallback). The private key never leaves secure hardware and cannot move to another app. Pairing generates a staging key alias and replaces the active key only after the server accepts pairing. `POST /ingest/v1/pair` returns `unlock_public_key_spki_b64` and `last_reported_point_ms` so re-paired devices advance `lastUsageQueryMs` and quarantine pre-cursor unsynced rows.
- **Anti-replay and tamper detection**: Paired devices sign `POST /ingest/v1/report`, `GET /ingest/v1/ping`, and update requests with `X-PhoneMon-Device-Id`, `X-PhoneMon-Timestamp`, `X-PhoneMon-Seq`, and `X-PhoneMon-Signature`. `AppConfig` serializes update and sync sequence numbers under one lock. The signature covers method, path, device ID, timestamp, sequence number, and SHA-256 body hash. The server rejects invalid signatures (`401`), stale timestamps (`401`), and unsigned paired pings (`401`). It also rejects unsigned `/app/*` or `/client/*` requests (`401`) and replayed sequence numbers (`409`), logging every failure in `tamper_events`.
- **Settings lock and unlock QR**: After pairing, `MainActivity` locks Settings against local edits. To unlock Settings for 10 minutes, scan a 3-minute single-use ECDSA P-256 unlock QR code (`POST /api/v1/unlock/start`). `UnlockQrVerifier` rejects expired codes, mismatched `device_id` values, invalid signatures, and reused nonces.
- **SQLite integrity seal and clock checks**: `LocalDatabase` persists `os_version` on heartbeats and checks the integrity seal before every write mutation. It reseals unsynced rows on every write with a monotonic sequence, SHA-256 digest, and Android Keystore ECDSA P-256 signature. `ClockJumpDetector` flags wall-clock jumps beyond 5 minutes against `elapsedRealtime`, including backward jumps across device reboots. `MediaMonitorService` observes `ACTION_TIME_CHANGED` broadcasts, and `BootReceiver` checks the clock on boot. `SyncRunner` checks the seal before upload and sends mismatches, rollbacks, or clock jumps in `integrity_alerts` for server logging in `tamper_events`. On HTTP `409`, `400`, or `422` rejections, `SyncRunner` quarantines the rejected rows and sends a fallback alert and fresh heartbeat to resume sync.
- **Persistent config storage and durable mutations**: `AppConfig` commits critical settings synchronously to `SharedPreferences` (`commit()`) and mirrors them to an fsynced atomic JSON file (`PersistentConfigStore`) in app-private storage. The mirrored snapshot includes `pendingIntegrityAlerts` and `clockBaseline` fields so integrity state survives process kills. `PhoneMonApp` runs durable mutations on an application-scoped single-thread executor (`mutationExecutor`) so activity destruction does not interrupt writes.
- **Transport security**: `AndroidManifest.xml` sets `android:usesCleartextTraffic="false"`. `MtlsSslContextBuilder` requires HTTPS with `ConnectionSpec.MODERN_TLS` and disables HTTP redirects. When you import a custom server CA PEM, `MtlsSslContextBuilder` adds it to system root CAs and does not pin it exclusively.
- **Private key storage and backup exclusion**: `ClientCertStore` writes the `.p12` bundle and optional custom CA PEM file to app-private storage. It encrypts the `.p12` password with an Android Keystore AES-256-GCM key. `AndroidManifest.xml` sets `android:allowBackup="false"`, and `data_extraction_rules.xml` excludes all app domains from cloud backups and device transfers.

## Cross-system invariants

PhoneMon shares strict runtime and backup boundaries with the `podman` (`gw` and `pm`) and `restic-ops` repositories.

### Reverse-proxy and Tailscale boundary (`podman/stacks/gw` + `podman/stacks/pm`)

```mermaid
flowchart LR
  Phone["Android App (mTLS CN=pm.site_domain)"] -->|"HTTPS /ingest/v1/*"| Caddy["gw-caddy (Tailscale IP)"]
  Parent["Parent Browser (OAuth2)"] -->|"HTTPS / and /api/v1/*"| Caddy
  Caddy -->|"Tailscale + ACLs (port 8080)"| PM["pm-pm (PHONEMON_TRUSTED_PROXIES)"]
  Health["Container Healthcheck (127.0.0.1)"] -->|"GET /healthz"| PM
```

- **Proxy allowlist and Tailscale ACLs**: `pm-pm` runs inside `pm.pod` on `0.0.0.0:8080` with `PHONEMON_TRUSTED_PROXIES=127.0.0.1/32,<gw_tailscale_ip>/32`. Tailscale ACLs restrict tailnet access to `gw-caddy`, while `PHONEMON_TRUSTED_PROXIES` rejects unlisted peer IPs (`403`) and permits local `127.0.0.1` healthchecks.
- **HTTPS origin enforcement**: When you configure `PHONEMON_TRUSTED_PROXIES` and `gw-caddy` sends `X-Forwarded-Proto: https`, mutating `/api/v1/*` requests require an `https` `Origin` or `Referer`.
- **Client certificate scoping**: Client certificates match `CN=pm.<site_domain>` (for example, `CN=pm.example.com`). `podman/stacks/pm/drops/pm.caddy.tmpl` routes `/ingest/v1` and `/ingest/v1/*` only when the certificate subject matches `(^|,)CN=pm\.{{replace .HostVars.site_domain "." "\\."}}(,|$)`. Unmatched requests receive `403`. `pm.caddy` overwrites `X-Client-Cert-CN` with the full subject DN.
- **DN unescaping**: `NormalizeClientCertCN` extracts the `CN=` attribute from bare CNs, OpenSSL slash-delimited DNs, and RFC 2253 comma-delimited DNs. It unescapes RFC 2253 backslash sequences (`\,`, `\+`, `\\`, `\"`, `\<`, `\>`, `\;`, `\=`, `\ `, and `\#`).
- **Dashboard isolation**: `pm.caddy` requires `google_auth_parent` on `/` and `/api/v1/*` and strips `X-Client-Cert-CN` before proxying upstream.

### Backup boundary (`restic-ops`)

- **WAL permissions and symlink checks**: `phonemon.db` runs in SQLite WAL mode with `0600` permissions on `.db`, `-wal`, and `-shm`. `phonemon-server` rejects symlinks on all three paths.
- **Consistent live backups**: Backup jobs must exclude raw `phonemon.db*` files (for example `pm-data:phonemon.db*` in `podman/stacks/pm/stack.toml`). Direct file copies can capture inconsistent WAL state.
- **SQLite backup hook**: Live backups must run `sqlite3 .backup` (or `VACUUM INTO`) through `restic-ops`'s `[[hooks.sqlite]]` hook before archiving. `restic-ops` checks regular non-symlink paths, inspects the `SQLite format 3` header, sets `0600` mode, and renames the snapshot atomically.

## Design rationale

PhoneMon follows seven key architectural decisions:

- **Separate pings and telemetry reports**: `GET /ingest/v1/ping` records live connectivity at server time, requires signatures from paired devices, and flags > 5-minute clock drift. Accepted or duplicate `POST /ingest/v1/report` uploads also record a server check-in (`endpoint="report"`). Usage sessions and heartbeats buffer locally for 7 days or until upload so offline gaps do not lose history.
- **Strict ingest time bounds and clock checks**: Rejecting > 5-minute drift, future timestamps, and data ending before `last_reported_point_ms` blocks offline clock tampering. Sessions starting more than 2 hours before `last_reported_point_ms` log `report_backdated_start`. Idempotent duplicate batch retries still succeed. Android checks wall-clock time against monotonic `elapsedRealtime`, detects backward jumps across reboots, and observes `ACTION_TIME_CHANGED`.
- **Hardware keys, database sealing, and offline unlock**: Non-extractable Android Keystore ECDSA P-256 keys block fake-reporting apps and seal local SQLite rows against tampering or rollback. After pairing, PhoneMon locks Settings until you scan a 3-minute single-use server-signed QR code.
- **QR provisioning with manual fallback**: The pairing QR encodes the ingest URL (default `https://<host>/ingest/v1`), device ID, name, interval, and Wi-Fi-only flag. Manual entry stays available for recovery.
- **Separate local Activity view**: The phone shows a simple 7-day, 15-minute Activity view separated from Settings by a bottom bar. It omits tamper events, check-in markers, and media titles or artists.
- **Per-device profile integrity and staleness awareness**: Multi-device profiles evaluate missed check-ins, heartbeat coverage, and health-bar freshness independently per device so the worst severity wins. Timeline queries anchor on each device's latest prior check-in before the window start to detect window-start and full-window silence. Empty future timeline periods show a future-period note, while future blocks with tamper events or clock-skew data still render those details. The last-report badge turns yellow after 1 missed check-in (5-minute leeway) and red after 4. When it turns red, OK permission badges turn yellow to signal stale status. The device version badge turns yellow in the health bar and **Settings** when a device runs a version behind the server.
- **Dashboard preferences and zero-Node builds**: The dashboard provides `<` and `>` day navigation and saves preferences in `localStorage`. Saved preferences include the selected device or profile, block size, 1-day or 7-day range, and auto-refresh (`Never` or `5m` to `8h`). It also saves the pairing interval, Wi-Fi-only toggle, and custom pairing ingest URL when different from the default. The dashboard saves `date=YYYY-MM-DD`, target (`device`, `profile`, or `devices`), view, range, block size, and layout in the URL query string. This keeps state across reloads and browser navigation without storing the selected date in `localStorage`. Strict TypeScript sources in `server/internal/web/src/` compile to embedded `server/internal/web/static/{helpers,qr,app}.js` via `tsc`, so Go builds need no Node.js runtime.

## HTTP routes

With the default `-ingest-prefix /ingest/v1`, `phonemon-server` serves twenty-four routes (unsupported HTTP methods return `405`):

| Route                                                | Exposure               | Behavior                                                                                                                                                                                                                                                                                                                                                                                                                           |
| ---------------------------------------------------- | ---------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET / HEAD /healthz`                                | Local or trusted proxy | Runs a live SQLite `SELECT 1` check (2-second timeout) for container healthchecks. Returns `200 OK` (`{"status":"ok"}`) or `503 Service Unavailable` (`{"status":"error"}`), with an empty body on `HEAD`.                                                                                                                                                                                                                         |
| `GET /api/v1/version`                                | Private LAN            | Returns the server build version as JSON (`{"version":"YYYY.MM.DD_HHMM-<commit>"}` or `{"version":"YYYY.MM.DD_HHMM"}`).                                                                                                                                                                                                                                                                                                            |
| `GET /api/v1/downloads`                              | Private LAN            | Lists available Android APK and Linux/Windows desktop binaries from `-updates-dir` / `-apk-dir` with versions, sizes, SHA-256 digests, and download URLs (`200`).                                                                                                                                                                                                                                                                  |
| `GET /api/v1/downloads/android`                      | Private LAN            | Streams the latest checked Android APK for parent download from the web dashboard (`200`, `404`).                                                                                                                                                                                                                                                                                                                                  |
| `GET /api/v1/downloads/{target}/{artifact}`          | Private LAN            | Streams the requested checked Linux or Windows desktop binary for parent download from the web dashboard (`200`, `400`, `404`).                                                                                                                                                                                                                                                                                                    |
| `GET /ingest/v1/ping`                                | Public (mTLS proxy)    | Checks cert header (`400`, `401`), ownership (`403`), and replay (`409`). Paired devices must sign pings (`401` and `ping_unsigned` if unsigned). Unpaired devices can run pre-pairing checks. Records check-in at server time, flags `phone_time_ms` > 5-minute drift, returns `200`.                                                                                                                                             |
| `POST /ingest/v1/pair`                               | Public (mTLS proxy)    | Requires `Content-Type: application/json` (`415`). Consumes 10-minute one-time token, binds an ECDSA P-256 key, and returns `unlock_public_key_spki_b64` and `last_reported_point_ms` (`200`, `400`, `401`, `403`, `409`, `413`).                                                                                                                                                                                                  |
| `POST /ingest/v1/report`                             | Public (mTLS proxy)    | Checks signature, 5-minute drift, future data, and `EndMs < last_reported_point_ms` (`409` and `report_backdated_data`). Stores a JSON batch up to 4 MiB, records a server check-in (`endpoint="report"`), and logs `report_backdated_start` for > 2-hour backdated starts. It persists `integrity_alerts` atomically and on authenticated `409` rejections while advancing `last_seq` (`200`, `400`, `401`, `403`, `409`, `413`). |
| `GET /ingest/v1/app/latest`                          | Public (mTLS proxy)    | Checks cert header (`400`, `401`), ownership (`403`), replay (`409`), and device signature. Fails closed with `401` on all unsigned requests when `-require-device-sig=true` (default). Returns JSON metadata (`version`, `filename`, `size_bytes`, `sha256`) for the newest APK in `-apk-dir`, or `404` when no APK exists.                                                                                                       |
| `GET /ingest/v1/app/download`                        | Public (mTLS proxy)    | Enforces the same mTLS and fail-closed device signature checks (`401` on unsigned requests) as `/app/latest`. Streams the checked APK file with `X-PhoneMon-APK-Version` and `X-PhoneMon-APK-SHA256` headers (`200`, `404`).                                                                                                                                                                                                       |
| `GET /ingest/v1/client/{target}/latest`              | Public (mTLS proxy)    | Enforces mTLS and fail-closed device signature checks (`401` on all unsigned requests when `-require-device-sig=true`). Returns JSON metadata and SHA-256 digests for `linux-amd64`, `linux-arm64`, `windows-amd64`, or `windows-arm64` from `-updates-dir` (`200`, `400`, `404`).                                                                                                                                                 |
| `GET /ingest/v1/client/{target}/download/{artifact}` | Public (mTLS proxy)    | Enforces mTLS and fail-closed device signature checks (`401` on all unsigned requests when `-require-device-sig=true`). Streams the checked desktop binary with `X-PhoneMon-Client-Version` and `X-PhoneMon-Artifact-SHA256` headers (`200`, `400`, `404`).                                                                                                                                                                        |
| `GET / DELETE /api/v1/devices`                       | Private LAN            | Lists devices sorted by `last_seen_ms` (`200`), or deletes a device and all its stored data (`403` cross-origin, `400`, `404`).                                                                                                                                                                                                                                                                                                    |
| `POST /api/v1/devices/rename`                        | Private LAN            | Checks same-origin (`403`) and `Content-Type: application/json` (`415`). Updates `device_label` and preserves the custom name across future reports (`200`, `400`, `404`, `413`).                                                                                                                                                                                                                                                  |
| `POST /api/v1/devices/profile`                       | Private LAN            | Checks same-origin (`403`) and `Content-Type: application/json` (`415`). Assigns `device_id` to `profile_id`, or unassigns when empty (`200`, `400`, `404`, `413`).                                                                                                                                                                                                                                                                |
| `POST /api/v1/devices/checkin-mode`                  | Private LAN            | Checks same-origin (`403`) and `Content-Type: application/json` (`415`). Sets `irregular_checkins` for `device_id` so occasional devices mark uncovered periods as `inactive` instead of `missing` (`200`, `400`, `404`, `413`).                                                                                                                                                                                                   |
| `POST /api/v1/devices/report-interval`               | Private LAN            | Checks same-origin (`403`) and `Content-Type: application/json` (`415`). Sets per-device `report_interval_minutes` (5 to 1440 for Android, 1 to 1440 for Linux and Windows). Pushes the value on the next ping, pair, or report (`200`, `400`, `404`, `413`).                                                                                                                                                                      |
| `DELETE /api/v1/devices/pairing`                     | Private LAN            | Checks same-origin (`403`). Deletes the stored hardware key for `device_id` so the operator can re-pair the device (`200`, `400`, `404`).                                                                                                                                                                                                                                                                                          |
| `POST /api/v1/pairing/start`                         | Private LAN            | Checks same-origin (`403`) and `Content-Type: application/json` (`415`) on non-empty bodies. Generates a 10-minute one-time pairing token (`200`, `400`, `413`).                                                                                                                                                                                                                                                                   |
| `POST /api/v1/unlock/start`                          | Private LAN            | Checks same-origin (`403`) and `Content-Type: application/json` (`415`) on non-empty bodies. Generates a 3-minute single-use signed settings-unlock QR code (`200`, `400`, `413`).                                                                                                                                                                                                                                                 |
| `GET /api/v1/tamper`                                 | Private LAN            | Lists recent rejected signature, replay, clock-drift, integrity-alert, and unauthorized access alerts (`200`, `400`). Supports optional `limit` (1 to 500, default `50`), `device_id`, and `event_type` query parameters.                                                                                                                                                                                                          |
| `GET / POST / DELETE /api/v1/profiles`               | Private LAN            | Lists, saves (`403`, `415`), or deletes (`403`, `404`) child profiles (`200`, `400`, `413`). Deleting unassigns devices and keeps telemetry.                                                                                                                                                                                                                                                                                       |
| `GET /api/v1/timeline`                               | Private LAN            | Queries repeated `device_id` parameters (up to 64) or `profile_id`, `start_ms`, and `end_ms` (\<= 31 days) (`200`, `400`, `404`). Supports optional `bucket_minutes` (1 to 1440, default `5`).                                                                                                                                                                                                                                     |
| `GET /`                                              | Private LAN            | Serves the embedded static web dashboard with `<` / `>` day navigation, `localStorage` preferences, and configurable auto-refresh (`Never` or 5m to 8h, default 15m). Includes timeline alerts, device management, pairing, and unlock QR views.                                                                                                                                                                                   |

## Build and install the server

Prerequisites (when building from source): Go 1.26 or newer (`server/go.mod` specifies `go 1.26.0`).

The [neoautomata/podman](https://github.com/neoautomata/podman) repository (`stacks/pm`) manages server containerization, reverse proxy routing, and mTLS deployment.

To install the server binary locally for development or manual testing:

1. Obtain `phonemon-server` using one of two options:

   - **Option A: Pre-compiled binary**: Copy `phonemon-server` to `$HOME/.local/bin/phonemon-server` and set mode `0755`:

     ```bash
     install -d -m 0755 "$HOME/.local/bin"
     install -m 0755 ./phonemon-server "$HOME/.local/bin/phonemon-server"
     ```

   - **Option B: Build from source**: Run the installer script. It runs Go tests and installs `phonemon-server` to `$PHONEMON_INSTALL_DIR` (default `$HOME/.local/bin`):

     ```bash
     ./install.sh
     ```

1. Start the server behind your mTLS reverse proxy:

   ```bash
   ~/.local/bin/phonemon-server \
     -listen 127.0.0.1:8080 \
     -db ./phonemon.db \
     -ingest-prefix /ingest/v1 \
     -cert-header X-Client-Cert-CN \
     -require-cert-header=true
   ```

1. Open the dashboard through your LAN reverse proxy (or open `http://127.0.0.1:8080` on the server host).

> [!IMPORTANT]
> When `-listen` uses `127.0.0.1:8080`, remote LAN browsers cannot connect directly to port `8080`.
> Use your LAN reverse proxy for remote LAN access, or bind `-listen` to a LAN IP only on a trusted network.

## Server configuration

CLI flags override environment variables.
`phonemon-server` exits with code `2` on invalid flags, positional arguments, invalid `-trusted-proxies` entries, non-loopback `-listen` with `-require-cert-header=true` and empty `-trusted-proxies`, or non-boolean `PHONEMON_REQUIRE_CERT_HEADER` or `PHONEMON_REQUIRE_DEVICE_SIG` values.

| Flag or tool           | Environment variable           | Default            | Purpose                                                                                                                                                                                                 |
| ---------------------- | ------------------------------ | ------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `-listen`              | `PHONEMON_LISTEN`              | `127.0.0.1:8080`   | TCP listen address for HTTP requests.                                                                                                                                                                   |
| `-db`                  | `PHONEMON_DB`                  | `./phonemon.db`    | Path to the SQLite database file.                                                                                                                                                                       |
| `-ingest-prefix`       | `PHONEMON_INGEST_PREFIX`       | `/ingest/v1`       | URL prefix for `/ping`, `/pair`, and `/report`.                                                                                                                                                         |
| `-cert-header`         | `PHONEMON_CERT_HEADER`         | `X-Client-Cert-CN` | Header carrying the client certificate CN or DN.                                                                                                                                                        |
| `-require-cert-header` | `PHONEMON_REQUIRE_CERT_HEADER` | `true`             | Reject ingest requests missing the cert header (fail closed).                                                                                                                                           |
| `-require-device-sig`  | `PHONEMON_REQUIRE_DEVICE_SIG`  | `true`             | Reject unsigned `/report`, `/app/*`, and `/client/*` requests with `401` (fail closed). Paired devices still require signatures on `/app/*` and `/client/*` when `false`.                               |
| `-trusted-proxies`     | `PHONEMON_TRUSTED_PROXIES`     | Empty (opt-in)     | Comma-separated proxy IPs or CIDRs. Rejects IPv4-mapped IPv6 prefixes shorter than `/96`. Rejects unlisted peer IPs (`403`) and enforces `https` `Origin` or `Referer` with `X-Forwarded-Proto: https`. |
| `-apk-dir`             | `PHONEMON_APK_DIR`             | Empty (disabled)   | Optional directory holding Android `.apk` releases (and optional `latest.json`) for in-app updates.                                                                                                     |
| `-updates-dir`         | `PHONEMON_UPDATES_DIR`         | Empty (disabled)   | Optional root directory holding per-platform updates (`android/`, `linux-amd64/`, `linux-arm64/`, `windows-amd64/`, `windows-arm64/`).                                                                  |
| `-version`             | —                              | `false`            | Print the server build version and exit.                                                                                                                                                                |
| `install.sh`           | `PHONEMON_INSTALL_DIR`         | `$HOME/.local/bin` | Target directory for the `phonemon-server` binary.                                                                                                                                                      |

## Build versions

Every build embeds a UTC version string in the format `YYYY.MM.DD_HHMM-<commit_hash>`.
When Git metadata is unavailable, the build uses `YYYY.MM.DD_HHMM`.

- **Go binaries** (`phonemon-server`, `phonemon-agentd`, `phonemonctl`, `phonemon-winservice`): Install scripts inject the version at link time. Direct `go build` runs read Go VCS metadata or the binary modification timestamp. Run `-version` (or `phonemonctl version`) to print the version.
- **Android app**: `android/app/build.gradle.kts` sets `versionName` automatically at build time. The app shows the version at the bottom of the Settings screen.
- **Web dashboard**: The server exposes the version at `GET /api/v1/version` and shows it in the footer.

## Client updates (Android, Linux, and Windows)

`phonemon-server` serves client updates over the existing mTLS ingest path from `-updates-dir` (`PHONEMON_UPDATES_DIR`):

- **Android**: Open PhoneMon **Settings** > **App Update**, tap **Check for Update**, and tap **Download and Install Update**. On supervised devices, allow unknown sources in Family Link first. The app checks the SHA-256 digest before starting the local Android package installer.
- **Linux**: `phonemon-agentd` checks `GET /ingest/v1/client/linux-<arch>/latest` automatically (2 minutes after startup, then every 6 hours unless `auto_update_disabled` is `true` in `/etc/phonemon/config.json`). It checks SHA-256 digests, atomically replaces `phonemonctl` and `phonemon-agentd`, refreshes desktop bridges (`ReadWritePaths` includes `/etc/dconf/db` for `dconf update`), and exits so `systemd` starts the new binary. Run `sudo phonemonctl update` for an immediate manual update.
- **Windows**: `PhoneMonService` checks `GET /ingest/v1/client/windows-<arch>/latest` automatically on the same schedule. It checks SHA-256 digests, rename-swaps `phonemon-winservice.exe` (moving the old executable to `.old` and deleting it on next startup), and exits with code `1`. `PhoneMonService` sets `SERVICE_CONFIG_FAILURE_ACTIONS_FLAG` at startup (alongside `install-windows.ps1` and `windows/phonemon.wxs`), so exiting with code `1` triggers a Service Control Manager recovery restart. Run `phonemon-winservice.exe update` for an immediate manual update.

## Install and sideload the Android app

Build prerequisites (only when building from source): JDK 17 and Android SDK (API 35).
The app uses `applicationId` `com.neoautomata.phonemon.app` and targets API 35 with minimum SDK 26.

1. Obtain the Android `.apk` file using one of two options:

   - **Option A: Download the pre-compiled APK**: Open the PhoneMon web dashboard and click the settings gear icon. Open **Client Downloads** and download the Android `.apk` file (requires `-updates-dir` or `-apk-dir` on the server). Copy the downloaded `.apk` file and `certs/kid-phone-1.p12` to the phone.

   - **Option B: Build from source**: Build the debug APK, then copy `android/app/build/outputs/apk/debug/app-debug.apk` and `certs/kid-phone-1.p12` to the phone:

     ```bash
     cd android
     ./gradlew assembleDebug
     ```

1. In the parent Google Family Link app, temporarily enable **Apps from unknown sources** for the child device.

1. Install the `.apk` file on the child phone.

1. Disable **Apps from unknown sources** in Family Link after installation.

1. On Android 13 and newer, allow restricted settings for the sideloaded app:

   1. Open **Settings** > **Apps** > **PhoneMon**.
   1. Tap the three-dot menu in the top-right corner.
   1. Tap **Allow restricted settings** and authenticate.

1. Open PhoneMon (**Settings** tab) and tap each permission button:

   1. Tap **1. Grant Usage Access** and enable access.
   1. Tap **2. Grant Notification Access** and enable access.
   1. Tap **3. Enable Accessibility Service** and enable **PhoneMon PiP Detector**.
   1. Tap **4. Ignore Battery Optimization** and allow unrestricted usage.

1. Enter the `.p12` password, tap **Import Client Certificate (.p12)**, and select `kid-phone-1.p12`.

1. If your reverse proxy uses a private server CA, tap **Import Custom CA (.pem, optional)** and select the CA file.

1. Delete `kid-phone-1.p12` from the Downloads folder after import.

1. On the LAN dashboard, click the settings gear icon in the upper right and open **Device Pairing (QR Code)**.

   1. Enter **Public Ingest URL (encoded in QR)**.
   1. Optionally enter **Optional Device ID** and **Optional Device Name**.
   1. Set **Report Interval (min)** (5 to 1440 for Android, 1 to 1440 for Linux and Windows, default 15) and **Wi-Fi / unmetered only**.
   1. Click **Generate Pairing QR**.

1. In PhoneMon, tap **Scan Pairing QR Code** to import those settings and pair automatically.

1. If you cannot scan the QR code, pair manually:

   1. Enter **HTTPS Ingest URL**, **Device ID**, **Device Label**, report interval, and **Upload on unmetered networks only**.
   1. Tap **Save Settings**.
   1. Paste the manual token and tap **Pair Device with Token**.

1. Tap **Test mTLS Connection** to check the client certificate and paired signature.

1. Tap **Sync Now** to send the first signed report.

1. After pairing, scan a 3-minute **Unlock QR** (**Scan Unlock QR Code (3-min window)**) to edit settings.

## Device reliability instructions

Android battery managers can stop background services and drop PiP or locked media events.
Apply the device-specific steps below after setup.

### Google Pixel (stock Android)

1. Open **Settings** > **Apps** > **PhoneMon** > **App battery usage**.
1. Enable **Allow background usage**.
1. Tap the **Allow background usage** label text and select **Unrestricted**.
1. Open **Settings** > **Apps** > **PhoneMon** > **Pause app activity if unused** and turn it **Off**.
1. Open **Settings** > **Battery** > **Adaptive preferences** and check that **Adaptive Battery** does not restrict PhoneMon.

### LineageOS

1. Open **Settings** > **Apps** > **PhoneMon** > **App battery usage** and select **Unrestricted**.
1. Open **Settings** > **Apps** > **PhoneMon** > **Pause app activity if unused** and turn it **Off**.
1. Open **Settings** > **Privacy** > **Trust** (or **Privacy Guard**) and allow PhoneMon background execution.
1. If you run a firewall (such as AFWall+ or NetGuard), allow PhoneMon on Wi-Fi.
1. Also allow PhoneMon on mobile data when you turn off **Upload on unmetered networks only**.

### Onyx Boox

Boox Auto-Freeze disables third-party apps 30 seconds after you leave them, even when a foreground service runs.
This stops periodic reports and revokes Accessibility access unless you exempt PhoneMon:

1. **Exempt from Auto-Freeze**: Open **Apps**, tap the **menu icon** (three lines, top-right), and open **App Management** > **Freeze Settings**.
   Disable **Freeze** (or enable **Stay active in background**) for **PhoneMon**.
   You can also long-press **PhoneMon** in **Apps** and select **Unfreeze** or **Optimize**.
1. **Set battery to Unrestricted**: Open **Apps** > menu > **App Management** > **Settings** > **Open** to open native Android Settings.
   Open **Apps** > **PhoneMon** > **App battery usage** and select **Unrestricted**.
1. **Enable USB debugging (for ADB setup)**: Open **Apps** > menu > **App Management** and enable **USB Debug Mode**.
   Or open native Android Settings > **About tablet**, tap **Build number** 7 times, and enable **System** > **Developer options** > **USB debugging**.
1. **Handle sleep and power-off gaps**: Boox disconnects Wi-Fi on sleep and powers off when idle.
   Enable **Irregular check-ins** for the device in the PhoneMon dashboard so sleep gaps show as inactive instead of missing.

### Samsung (One UI)

Samsung One UI stops background services and delays periodic reports unless you set the options below:

1. **Set battery to Unrestricted**: Open **Settings** > **Apps** > **PhoneMon** > **Battery** and select **Unrestricted**.
1. **Exclude from sleeping apps**: Open **Settings** > **Battery** (or **Battery and device care** > **Battery**) > **Background usage limits**.
   Tap **Never auto sleeping apps** (or **Never sleeping apps**), tap **+**, and add **PhoneMon**.
   Delete **PhoneMon** from **Sleeping apps** and **Deep sleeping apps** if listed.
1. **Keep app open in Recents**: Open PhoneMon, open **Recents**, tap the PhoneMon icon above the card, and tap **Keep open**.
1. **Disable hibernation**: Open **Settings** > **Apps** > **PhoneMon** and disable `Remove permissions if app is unused` (or `Pause app activity if unused`).
1. **Allow background mobile data**: When **Upload on unmetered networks only** is off, open **Settings** > **Apps** > **PhoneMon** > **Mobile data**.
   Enable **Allow background data usage** and **Allow data usage while Data saver is on**.
1. **Check battery restrictions**: Open **Settings** > **Battery** > **More battery settings** and disable **Adaptive battery** if reports still lag.
   Do not enable **Limit apps and Home screen** in **Power saving** mode.

### Xiaomi (MIUI and HyperOS)

Xiaomi devices stop background services and revoke Accessibility services unless you set all five options below:

1. **Enable Autostart**: Open **Settings** > **Apps** > **Manage apps** > **PhoneMon** > **Autostart** (or **Background autostart**) and turn it **On**.
1. **Disable battery saver**: Open **Settings** > **Apps** > **Manage apps** > **PhoneMon** > **Battery saver** and select **No restrictions**.
1. **Lock app in Recents**: Open PhoneMon, open **Recents**, long-press the PhoneMon card, and tap **Lock**.
1. **Disable hibernation**: Open **Settings** > **Apps** > **Manage apps** > **PhoneMon** and turn `Remove permissions if app isn't used` **Off**.
1. **Prevent Accessibility revocation**: Open **Settings** > **Battery** > **Additional features** (gear icon) and set `Clear cache when device is locked` to **Never**.

### Configure permissions and reliability over ADB

A human operator or automated agent can apply most Android permissions and battery settings over ADB.
The steps below use PhoneMon's full component names because `applicationId` (`com.neoautomata.phonemon.app`) differs from the code namespace (`com.phonemon.app`).
Do not use shorthand `/.service.*` component names.

#### Prerequisites

1. Enable **USB debugging** (or **Wireless debugging**) on the Android device.
1. On Google Family Link supervised devices, temporarily enable **Developer options** in the parent Family Link app.
1. Connect the device and accept the USB debugging prompt on the device screen.
1. Check the device serial with `adb devices -l`.

#### Step 1: Inspect the device and capture the baseline

Set `SERIAL` to the target device serial from `adb devices -l`, then inspect the OS, UID, and existing Accessibility services:

```bash
SERIAL="<device-serial>"
PKG="com.neoautomata.phonemon.app"
A11Y="$PKG/com.phonemon.app.service.PipAccessibilityService"
NLS="$PKG/com.phonemon.app.service.MediaMonitorService"

# Identify Android version and OEM skin
adb -s "$SERIAL" shell getprop ro.build.version.release
adb -s "$SERIAL" shell getprop ro.lineage.version
adb -s "$SERIAL" shell getprop ro.build.version.oneui
adb -s "$SERIAL" shell getprop ro.miui.ui.version.name

# Read PhoneMon UID (needed for Data Saver whitelist)
UID=$(adb -s "$SERIAL" shell pm list packages -U "$PKG" | sed -n 's/.*uid:\([0-9]*\).*/\1/p' | tr -d '\r')
echo "UID=$UID"

# Read existing Accessibility services before modifying them
adb -s "$SERIAL" shell settings get secure enabled_accessibility_services
```

#### Step 2: Apply universal AOSP settings

Run the commands below to grant permissions, disable hibernation, and exempt PhoneMon from Doze and Data Saver restrictions.
Always append `$A11Y` to the existing `enabled_accessibility_services` list so you do not disable other services (such as Boox NaviBall):

```bash
# 1. Allow Android 13+ Restricted Settings
adb -s "$SERIAL" shell cmd appops set "$PKG" ACCESS_RESTRICTED_SETTINGS allow

# 2. Grant Usage Access
adb -s "$SERIAL" shell cmd appops set "$PKG" GET_USAGE_STATS allow

# 3. Grant Notification Access (preserves existing listeners)
adb -s "$SERIAL" shell cmd notification allow_listener "$NLS"

# 4. Enable Accessibility Service (skips cleanly if already present; fails on Xiaomi HyperOS)
EXISTING=$(adb -s "$SERIAL" shell settings get secure enabled_accessibility_services | tr -d '\r')
if [ -z "$EXISTING" ] || [ "$EXISTING" = "null" ]; then
  adb -s "$SERIAL" shell settings put secure enabled_accessibility_services "$A11Y"
elif ! printf '%s\n' "$EXISTING" | grep -Fq "$A11Y"; then
  adb -s "$SERIAL" shell settings put secure enabled_accessibility_services "$EXISTING:$A11Y"
fi
adb -s "$SERIAL" shell settings put secure accessibility_enabled 1

# 5. Exempt from Doze / battery optimization and background limits
adb -s "$SERIAL" shell dumpsys deviceidle whitelist +"$PKG"
adb -s "$SERIAL" shell cmd appops set "$PKG" RUN_IN_BACKGROUND allow
adb -s "$SERIAL" shell cmd appops set "$PKG" RUN_ANY_IN_BACKGROUND allow
adb -s "$SERIAL" shell am set-standby-bucket "$PKG" active

# 6. Disable app hibernation ("Pause app activity if unused" / permission auto-revoke)
adb -s "$SERIAL" shell cmd appops set "$PKG" AUTO_REVOKE_PERMISSIONS_IF_UNUSED ignore

# 7. Allow background mobile data under Data Saver
adb -s "$SERIAL" shell cmd netpolicy add restrict-background-whitelist "$UID"
```

#### Step 3: Apply OS-specific commands and manual UI steps

The table below summarizes ADB coverage across OS families.
Tested models include OnePlus 7T (LineageOS), Samsung Galaxy Tab A11+ (One UI), Xiaomi 17T (HyperOS), and Onyx Boox Go Color 7 Gen 2:

| OS / device family                                 | Extra ADB commands                                                                                                                   | Manual UI steps still required                                                                                                                                                                                                                                                                                                                  |
| -------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Google Pixel (stock Android)**                   | None. All Step 2 commands apply cleanly.                                                                                             | Check that **Adaptive Battery** does not restrict PhoneMon.                                                                                                                                                                                                                                                                                     |
| **LineageOS** (tested on OnePlus 7T)               | None. All Step 2 commands apply cleanly.                                                                                             | Allow PhoneMon in any third-party firewall (AFWall+, NetGuard).                                                                                                                                                                                                                                                                                 |
| **Onyx Boox** (tested on Go Color 7 Gen 2)         | If Boox already froze PhoneMon, run `adb -s "$SERIAL" shell pm enable "$PKG"` after unfreezing in the UI, then re-run Step 2 item 4. | Exempt **PhoneMon** in **App Management** > **Freeze Settings** first. Otherwise Boox disables the package again after 30 seconds.                                                                                                                                                                                                              |
| **Samsung One UI** (tested on Galaxy Tab A11+)     | None. Adding PhoneMon to `deviceidle whitelist` also excludes it from Samsung MARs `mMARsTargetPackages` on One UI 8.                | Check **Never auto sleeping apps**, **Keep open in Recents**, and **Power saving** settings in the UI.                                                                                                                                                                                                                                          |
| **Xiaomi MIUI and HyperOS** (tested on Xiaomi 17T) | Enable Background Autostart with `adb -s "$SERIAL" shell cmd appops set "$PKG" 10008 allow`.                                         | HyperOS rejects `settings put secure` with `SecurityException: WRITE_SECURE_SETTINGS`, even with **USB debugging (Security settings)** enabled. Toggle **PhoneMon PiP Detector** in Accessibility settings manually, and check **Battery saver -> No restrictions**, **Lock in Recents**, and `Clear cache when device is locked` -> **Never**. |

#### Step 4: Check active state via ADB

Run the read-only checks below and check every pass condition:

```bash
# Check Accessibility service is Bound and not in Crashed services
adb -s "$SERIAL" shell dumpsys accessibility

# Check Notification listener includes MediaMonitorService
adb -s "$SERIAL" shell settings get secure enabled_notification_listeners

# Check Usage Access, background, hibernation, restricted settings (and MIUIOP(10008) on Xiaomi)
adb -s "$SERIAL" shell appops get "$PKG"

# Check Doze whitelist includes user,com.neoautomata.phonemon.app,<UID>
adb -s "$SERIAL" shell dumpsys deviceidle whitelist

# Check Data Saver whitelist includes <UID>
adb -s "$SERIAL" shell cmd netpolicy list restrict-background-whitelist

# Onyx Boox only: check PhoneMon is not in the disabled packages list
adb -s "$SERIAL" shell pm list packages -d

# Samsung One UI only: check PhoneMon is absent from mMARsTargetPackages
adb -s "$SERIAL" shell dumpsys activity mars
```

Pass criteria:

- `dumpsys accessibility` lists `PhoneMon PiP Detector` under `Bound services` and shows `Crashed services:{}`.
  If a service appears in `Crashed services` on Xiaomi HyperOS, check `MIUIOP(10008): allow` first, then toggle **PhoneMon PiP Detector** off and on in the Accessibility UI.
- `appops get` shows `GET_USAGE_STATS: allow`, `RUN_ANY_IN_BACKGROUND: allow`, `AUTO_REVOKE_PERMISSIONS_IF_UNUSED: ignore`, and `ACCESS_RESTRICTED_SETTINGS: allow`.
- On Boox, wait more than 30 seconds and run `pm list packages -d` again to check that Auto-Freeze does not disable PhoneMon.
- After all checks pass, disable **USB debugging** and **Developer options**, and restore the Family Link Developer options restriction on supervised devices.

## Desktop agents (Linux and Windows)

PhoneMon supports Linux (Debian testing and other modern systemd distributions) and Windows 10 and 11 (x64 and ARM64, Home and Pro). Both agents share the single Go module in `desktop/`.

### Selective user monitoring, signing keys, and mTLS

- Install the agent as `root` (Linux) or `NT AUTHORITY\SYSTEM` (Windows).
- Configure an explicit allowlist of monitored non-admin child accounts (numeric UIDs on Linux, SIDs on Windows).
- Unlisted parent and administrator accounts remain unmonitored and produce zero telemetry.
- Assign one `device_id` per monitored user per OS (for example, `familypc-linux-alex` and `familypc-win-alex`) and group them under the child's dashboard profile.
- Linux and Windows agents use TPM 2.0 ECDSA P-256 keys (`/dev/tpmrm0` on Linux, Windows CNG `Microsoft Platform Crypto Provider` on Windows) for new pairings when available. On Windows, a persisted `.tpm` marker causes transient boot TPM errors to fail closed for SCM retry instead of creating a conflicting software key. When TPM is unavailable during initial pairing, both agents fall back to `root`-owned or `SYSTEM`-owned `0600` software keys and preserve existing software keys.
- Desktop agents require PEM client certificates (`client_cert_pem` and `client_key_pem`). Convert `.p12` bundles with `openssl pkcs12` because desktop config rejects `client_cert_p12`. On Unix, the agent rejects symlinks and requires `client_key_pem` to block group and world access (`0600`).

### Desktop lifecycle and BIOS clock tamper auditing

- Desktop agents report immediately on lifecycle events (`"boot"`, `"user_login"`, `"lock"`, `"unlock"`, `"sleep"`, `"wake"`, `"user_logout"`, and `"shutdown"`). Powered-off or sleeping computers then show as `"inactive"` instead of triggering missed-check-in alarms or downgrading profile health.
- Desktop agents support a minimum report interval of 1 minute (range 1 to 1440 minutes) and adopt per-device intervals configured in dashboard **Settings** without restarting.
- Agents report their client build version on pairing, pings, and heartbeats so dashboard **Settings** shows the installed version for every device.
- Agents chunk open desktop sessions every 15 minutes to prevent false `report_backdated_start` tamper events during long sessions.
- Linux (`CLOCK_BOOTTIME` + `timerfd` `TFD_TIMER_CANCEL_ON_SET`) and Windows (`NtQuerySystemInformation` for kernel-fixed `BootID`, `GetTickCount64`, and Security Event ID `4616`) detect runtime clock edits. Both platforms also detect backward BIOS clock edits across reboots and NTP steps adjusting BIOS clock drift.
- The server records exact drift seconds on `sig_clock_skew` and `ping_clock_drift` audit events whenever local time falls outside the allowed 5-minute range.

### Local UI and system tray

Monitored desktop users can view local status and 7-day activity without elevated privileges:

- **Linux commands**: Run `phonemonctl ui` to open the local web UI or `phonemonctl tray` to run the StatusNotifierItem system tray icon. `phonemonctl install-bridges` (and `install-linux.sh`) installs `/etc/xdg/autostart/phonemon-tray.desktop` so desktop sessions start `phonemonctl tray` automatically.
- **Windows commands**: Run `phonemon-winservice.exe ui` to open the local web UI or `phonemon-winservice.exe tray` to run the system tray icon. `PhoneMonService` also starts `phonemon-winservice.exe tray` inside active sessions of monitored Windows accounts.
- **Loopback security**: The local UI server binds only to `127.0.0.1:0` and exits after 10 minutes of idle time. Opening the UI generates a single-use query nonce (`?t=<nonce>`). The server exchanges that nonce for an `HttpOnly` and `SameSite=Strict` `phonemon_ui` cookie before redirecting to `/`. Local API requests also require the `X-PhoneMon-UI: 1` header.
- **Omitted internals**: The local UI shows health state, last sync time, report interval, version, and 7-day activity. It also provides rate-limited **Sync Now** and **Check for Updates** actions. It omits tamper-oracle internals such as database seal state, integrity alerts, sequence numbers, pending or held row counts, and raw server rejection messages.

### Install on Linux (Debian testing / GNOME / KDE / X11 / wlroots)

Runtime prerequisites: `systemd`, `pipewire-bin` (`pw-dump`), and `dconf-cli` (on GNOME).
Build prerequisites (only when building from source): Go 1.26 or newer.

1. Place your unencrypted PEM client certificate and private key in `/etc/phonemon` owned by `root` (`0600`). Copy your `.crt` and `.key` files directly if you already have PEM files. If you only have a `.p12` bundle, extract the PEM files with `openssl pkcs12`:

   ```bash
   sudo install -d -m 0700 -o root -g root /etc/phonemon
   sudo openssl pkcs12 -in kid-laptop.p12 -clcerts -nokeys -out /etc/phonemon/client.crt
   sudo openssl pkcs12 -in kid-laptop.p12 -nocerts -nodes -out /etc/phonemon/client.key
   sudo chmod 0600 /etc/phonemon/client.crt /etc/phonemon/client.key
   ```

1. Install `phonemon-agentd`, `phonemonctl`, and the desktop bridges using one of two options:

   - **Option A: Pre-compiled bundle (recommended, no Go toolchain or source repository needed)**:

     1. Download `phonemon-linux-<arch>-<version>.tar.gz` for your CPU architecture (`linux-amd64` or `linux-arm64`) from the dashboard (**Settings** > **Client Downloads**).

     1. Check the file against its SHA-256 digest in **Client Downloads** (`sha256sum phonemon-linux-*.tar.gz`).

     1. Extract the archive and run the included installer. It detects the pre-compiled `phonemon-agentd` and `phonemonctl` binaries in its directory and installs them. It creates `/etc/phonemon` and `/var/lib/phonemon`, installs the GNOME/KDE bridges and systemd unit, and reloads `systemd`:

        ```bash
        tar -xzf phonemon-linux-*.tar.gz
        sudo ./install-linux.sh
        ```

        *(If you downloaded individual binaries without the archive, place them next to `install-linux.sh` and run `sudo ./install-linux.sh`. Or copy them to `/usr/local/bin` and run `sudo /usr/local/bin/phonemonctl install-bridges -root / && sudo systemctl daemon-reload`.)*

   - **Option B: Build from source**: Run the idempotent root installer. It runs `desktop/` `-race` tests, builds `phonemon-agentd` and `phonemonctl`, and installs the desktop bridges and systemd unit:

     ```bash
     sudo ./install-linux.sh
     ```

   Both options are idempotent. Re-running `sudo ./install-linux.sh` on an already-paired Linux host preserves `/etc/phonemon` and `/var/lib/phonemon` state. It updates binaries and bridges, and starts or restarts `phonemon-agentd.service`.

   After installation succeeds in an interactive terminal, `install-linux.sh` prompts you to pair a child account or exit. After you pair the first child, it prompts you to pair another child or exit. When you finish pairing, the script starts or restarts `phonemon-agentd.service` automatically. Pass `--no-prompt` to skip the pairing prompt during unattended runs.

1. If you exited the installer prompt without pairing, pair each monitored non-admin Linux account manually. On the PhoneMon dashboard, open **Settings** > **Device Pairing (QR Code)** and click **Generate Pairing QR**. Copy the **Manual token fallback** string (valid for 10 minutes). Run the command below as `root` (not from the child account) for each child. Never add parent or `sudo` accounts. Give each monitored user a unique `-device-id` and `-label`, such as `familypc-linux-alex` and `"Alex Linux PC"`. Use distinct IDs for each OS on dual-boot machines. Always include `/ingest/v1` in `-url`. Add `-ca-pem /etc/phonemon/ca.crt` only if your reverse proxy uses a private server CA:

   ```bash
   sudo phonemonctl pair \
     -user <child> \
     -device-id <host-linux-child> \
     -label "<Child Linux PC>" \
     -url "https://<your-phonemon-host>/ingest/v1" \
     -token "<manual-token-from-dashboard>" \
     -cert-pem /etc/phonemon/client.crt \
     -key-pem /etc/phonemon/client.key
   ```

1. Enable and start the daemon (`phonemon-agentd.service` uses `Type=notify`, `WatchdogSec=60s`, and `RuntimeDirectory=phonemon`):

   ```bash
   sudo systemctl enable --now phonemon-agentd.service
   sudo systemctl status phonemon-agentd.service
   ```

1. Check local 7-day activity or open the local UI as the monitored user. Both exclude media titles and tamper events:

   ```bash
   phonemonctl status
   phonemonctl ui
   ```

1. To uninstall on Linux:

   ```bash
   sudo systemctl disable --now phonemon-agentd.service
   sudo rm -f /etc/systemd/system/phonemon-agentd.service /usr/local/bin/phonemon-agentd /usr/local/bin/phonemonctl /etc/xdg/autostart/phonemon-tray.desktop
   sudo rm -rf /usr/share/gnome-shell/extensions/phonemon@neoautomata.local /usr/share/kwin/scripts/phonemon /etc/xdg/kwinrc.d/phonemon.conf /etc/dconf/db/local.d/00-phonemon /etc/dconf/db/local.d/locks/00-phonemon
   sudo dconf update
   sudo systemctl daemon-reload
   ```

### Install on Windows (10 / 11 x64 and ARM64, Home & Pro)

Runtime prerequisites: Windows 10 or 11 (`x64` or `ARM64`, Home or Pro) and an elevated Administrator PowerShell prompt.
Build prerequisites (when building from source): Go 1.26 or newer.

`PhoneMonService` checks live WTS session SIDs before spawning helpers for allowlisted users. It spawns `phonemon-winservice.exe ui-helper` (as `SYSTEM` in Session N) for foreground app, PiP, and 5-minute idle tracking (`WindowTrackerOK: true`). It also spawns `phonemon-winservice.exe media-helper` (under the user token) for WinRT GSMTC media and audio output tracking (`MediaHelperOK: true`). It sets `SERVICE_CONFIG_FAILURE_ACTIONS_FLAG` at startup and polls Mobile Hotspot/USB tethering, VPN adapters, and Security Event ID `4616`. It serves read-only 7-day activity over `\\.\pipe\PhoneMonActivity` with `PIPE_REJECT_REMOTE_CLIENTS`, `FILE_FLAG_FIRST_PIPE_INSTANCE`, and 5-second timeouts. Its DACL grants `SYSTEM` full control and denies `FILE_CREATE_PIPE_INSTANCE` to Authenticated Users. `windows/install-windows.ps1` locks `C:\ProgramData\PhoneMon` using locale-independent SIDs (`*S-1-5-18`, `*S-1-5-32-544`).

1. Place your unencrypted PEM client certificate (`client.crt`) and private key (`client.key`) in `C:\ProgramData\PhoneMon\`. Do not pack them into a `.p12` file. If your private key has a passphrase, decrypt it first with `openssl pkey -in <key> -out client.key`. If you only have a `.p12` bundle, extract PEM files with `openssl pkcs12`. Delete temporary copies from your Downloads folder afterward.

1. Open an elevated Administrator PowerShell prompt and install `PhoneMonService` using one of two options:

   - **Option A: Pre-compiled bundle (recommended, no Go or source repository needed)**:

     1. Download `phonemon-windows-<arch>-<version>.zip` for your CPU architecture (`windows-amd64` or `windows-arm64`) from the dashboard (**Settings** > **Client Downloads**).

     1. Check the file against its SHA-256 digest in **Client Downloads** (`Get-FileHash -Algorithm SHA256 .\phonemon-windows-*.zip`).

     1. Extract the `.zip` archive and run the included installer from an elevated Administrator PowerShell prompt. Pass `-ExecutionPolicy Bypass` so PowerShell runs the script once without changing the system execution policy. The script detects `phonemon-winservice.exe` in its directory, locks `C:\ProgramData\PhoneMon`, copies the binary, and registers `PhoneMonService`. It also sets 5-second restart recovery and enables `sc.exe failureflag PhoneMonService 1` for auto-update restarts:

        ```powershell
        Unblock-File -Path .\phonemon-windows-*.zip
        Expand-Archive -Path .\phonemon-windows-*.zip -DestinationPath .\phonemon-win -Force
        cd .\phonemon-win
        powershell -ExecutionPolicy Bypass -File .\install-windows.ps1
        ```

   - **Option B: Build from source**: Run the idempotent installer from the repository root. It detects `amd64` or `arm64` (or accepts `-Arch`). The script locks `C:\ProgramData\PhoneMon`, installs `PhoneMonService`, sets 5-second restart recovery, and enables `sc.exe failureflag PhoneMonService 1` for auto-update restarts:

     ```powershell
     powershell -ExecutionPolicy Bypass -File .\windows\install-windows.ps1
     ```

   Both options are idempotent. Re-running `install-windows.ps1` on an already-paired Windows PC preserves `C:\ProgramData\PhoneMon` config, certs, keys, and database. It updates `phonemon-winservice.exe` and starts `PhoneMonService` automatically.

   After installation succeeds in an interactive PowerShell console, `install-windows.ps1` prompts you to pair a child account or exit. After you pair the first child, it prompts you to pair another child or exit. When you finish pairing, the script starts or restarts `PhoneMonService` automatically. Pass `-NoPrompt` to skip the pairing prompt during unattended runs.

1. If you exited the installer prompt without pairing, pair each monitored Standard User account manually. On the PhoneMon dashboard, open **Settings** > **Device Pairing (QR Code)** and click **Generate Pairing QR**. Copy the **Manual token fallback** string (valid for 10 minutes). Run the command below from an **Administrator PowerShell** prompt for each child. Do not run it from the child account. Give each monitored user a unique `-device-id` and `-label`, such as `familypc-win-alex` and `"Alex Windows PC"`. Use distinct IDs for each OS on dual-boot machines. Always include `/ingest/v1` in `-url`. Run `Get-LocalUser` to find the child's exact Windows `Name`. Never add parent or Administrator accounts. Add `-ca-pem "C:\ProgramData\PhoneMon\ca.crt"` only if your reverse proxy uses a private server CA:

   ```powershell
   & "C:\Program Files\PhoneMon\phonemon-winservice.exe" pair `
     -user <child> `
     -device-id <host-win-child> `
     -label "<Child Windows PC>" `
     -url "https://<your-phonemon-host>/ingest/v1" `
     -token "<manual-token-from-dashboard>" `
     -cert-pem "C:\ProgramData\PhoneMon\client.crt" `
     -key-pem "C:\ProgramData\PhoneMon\client.key"
   ```

1. Start and check the service:

   ```powershell
   Start-Service PhoneMonService
   Get-Service PhoneMonService
   ```

1. Optional MSI build (WiX Toolset v4/v5, which also sets `sc.exe failureflag PhoneMonService 1`). Build `windows\build\phonemon-winservice.exe` for your target architecture. Then run `wix build`:

   ```powershell
   # x64 binary + MSI
   $env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="amd64"
   go -C desktop build -trimpath -o ..\windows\build\phonemon-winservice.exe .\cmd\phonemon-winservice
   wix build -arch x64   -ext WixToolset.Util.wixext -d ProductVersion=0.2.0.0 windows\phonemon.wxs -o phonemon-x64.msi

   # ARM64 binary + MSI
   $env:CGO_ENABLED="0"; $env:GOOS="windows"; $env:GOARCH="arm64"
   go -C desktop build -trimpath -o ..\windows\build\phonemon-winservice.exe .\cmd\phonemon-winservice
   wix build -arch arm64 -ext WixToolset.Util.wixext -d ProductVersion=0.2.0.0 windows\phonemon.wxs -o phonemon-arm64.msi
   ```

1. To uninstall on Windows (Administrator PowerShell):

   ```powershell
   Stop-Service PhoneMonService -ErrorAction SilentlyContinue
   sc.exe delete PhoneMonService
   Remove-Item -Recurse -Force "C:\Program Files\PhoneMon"
   ```

## Running tests

Run all test suites with `./tests.sh`. It runs Go `-race` tests, cross-OS builds, and Wine Windows tests. It also runs TypeScript checks, Node web helper tests, Android unit tests, and a live server smoke test:

```bash
./tests.sh
```

Run the dashboard helper and QR unit tests with Node.js:

```bash
node --test server/internal/web/src/web.test.mjs
```

When you edit TypeScript files in `server/internal/web/src/`, recompile the embedded scripts in `server/internal/web/static/{helpers,qr,app}.js`:

```bash
tsc -p server/internal/web/tsconfig.json
```
