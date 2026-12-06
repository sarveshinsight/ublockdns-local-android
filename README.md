# uBlockDNS for Android

> **Rootless on-device DNS ad/tracker blocker, encrypted telemetry ledger & OLED Console dashboard for Android** — Go (`miekg/dns` + `Gomobile`) + React 19 + Recharts + HKDF-backed AES-256-GCM SQLite WAL.

## Key Capabilities & Security Hardening

- **Rootless IPv4 + IPv6 Local VPN Filter (`DnsVpnService` + `mobile.go`)**: Routes both IPv4 (`10.8.8.1`) and IPv6 (`fd00:7562:6c6f::1`) DNS packets through an on-device packet processor (with RFC 8200 UDPv6 pseudo-header checksum computation), compliant with Android 14+ (`FOREGROUND_SERVICE_TYPE_SPECIAL_USE`, `android:allowBackup="false"`).
- **5M-Domain Engine in `100 MiB` RAM**: Combines `urlfilter` custom/whitelist rules, a `100,000`-entry LRU cache with per-list attribution, and a `5,000,000`-capacity binary-cached Bloom filter (`bloom.bin` validated with SHA-256 list-hash keys) backed by SQLite WAL with atomic `blocklist_domains_staging` table swaps across 11 blocklist feeds.
- **HKDF-SHA256 Encrypted SQLite Telemetry (`db_key.bin`)**: Derives domain-separated encryption (`encKey`) and HMAC (`macKey`) keys via HKDF-SHA256. Query/history domains are stored using random-nonce AES-256-GCM (`EncryptDomainRandom`) alongside keyed HMAC-SHA256 indexes (`HashDomain`), while preserving backward-compatible decryption for legacy rows.
- **On-Device Entropy & Analytics Summary (`/api/analytics/summary`)**: Computes per-domain subdomain Shannon entropy (`>= 3.6` bits flagged), category breakdown, NXDOMAIN ratios, response code distribution, and average latency across 7 interactive Recharts charts without any external telemetry.
- **Hardened WebView & Standalone API Security**:
  - Per-launch `SecureRandom` 32-byte hex token injected solely as an `HttpOnly` `SameSite=Lax` cookie (`ublock_session`) for `http://127.0.0.1:8080` on Android, plus optional PBKDF2-SHA256 passcode lock (`UBLOCKDNS_PASSCODE`) for Docker/desktop testing.
  - Strict `Host` allowlisting, loopback-only CORS/Origin enforcement, tight `'self'` CSP, SSRF-protected blocklist downloads (`50 MiB` max), and pinned HTTPS GitHub release prefix + ZIP magic checks before APK install prompts.
- **OLED Console UI (`web/`)**: True-black stepped OLED surface system (`3.5%` wells / `6%` canvas / `11%` panels), self-hosted `Host Grotesk` and `Atkinson Hyperlegible Mono`, paired Shield switch + Live Telemetry Ledger, accessible `<dialog>` inspector sheet, and responsive desktop top-rail / mobile bottom-bar navigation.

## Quick Start — Local Container Testing (One Command)

Test the Go DNS filtering engine and OLED React console without an Android device via **Docker Compose v2**:

```bash
git clone https://github.com/sarveshinsight/ublockdns-local-android.git
cd ublockdns-local-android
docker compose up --build -d
```

- **Web Console:** `http://localhost:8080`
- **Local DNS Resolver:** `127.0.0.1:10053` (`53/udp` and `53/tcp`)
- **Stop Services:** `docker compose down`

## Architecture

```mermaid
flowchart LR
    Device["Android Traffic"] -->|"Rootless TUN (:53 IPv4 + IPv6)"| VPN["DnsVpnService (specialUse FGS)"]
    VPN -->|"Gomobile mobile.aar"| Resolver["Go DNS Engine (miekg/dns)"]
    Resolver --> Custom["1. Custom & @@ Rules"]
    Custom -->|"miss"| LRU["2. LRU Cache (100k)"]
    LRU -->|"miss"| Bloom["3. Binary Bloom Filter -> SQLite WAL"]

    Custom & LRU & Bloom -->|"Blocked"| Sinkhole["Sinkhole Response"]
    Bloom -->|"Allowed"| Upstream["Concurrent DoT Forwarder (:853)"]

    Resolver -->|"AES-GCM (random nonce) + HMAC index"| DB[("Encrypted SQLite WAL (ublockdns.db)")]
    Sync["WorkManager (24h Sync, SSRF-safe)"] -->|"Atomic staging swap"| Bloom
    DB -->|"Auth + /api/* (:8080)"| WebView["Android WebView (HttpOnly session cookie)"]
    WebView --> UI["React 19 + Recharts OLED Console"]
```

## Building Android APK via Docker Desktop (`build_android.ps1`)

Build `mobile.aar` and `ublockdns-android.apk` reproducibly inside a self-contained container (`Dockerfile.android`) using **Docker Desktop**:

```powershell
.\build_android.ps1
```

Or run manually from CLI:
```bash
docker build -t ublockdns-android-builder -f Dockerfile.android .
docker run --rm -v "${PWD}:/workspace" ublockdns-android-builder
```

## Verification Tests

```bash
go vet ./...
go test -race -count=1 ./...
```

```bash
cd web && npm ci && npm run lint && npm run build
```
