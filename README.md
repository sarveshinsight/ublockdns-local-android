# uBlockDNS for Android

> **Rootless on-device DNS ad/tracker blocker & 7-chart OLED analytics dashboard for Android** — Go (`miekg/dns` + `Gomobile`) + React 19 + Recharts + AES-256-GCM encrypted SQLite WAL.

## Impact & Key Metrics

- **7 Interactive Time-Series & Distribution Charts**: React 19 + Recharts OLED dashboard tracking Query Volume, Cumulative Queries, Block Rate Trends, Top-10 Queried/Blocked domains, Allowed vs. Blocked ratio, and DNS Query Type Distribution (`:8080`).
- **5M-Domain On-Device Engine in `100 MiB` RAM**: Combines a **100,000-entry LRU cache**, a **5,000,000-capacity binary-cached Bloom filter** (`bloom.bin`, `1%` false-positive rate, SHA-256 list-hash validation), and **SQLite WAL-mode** (`4 MB` cache) across **11 curated blocklist feeds**.
- **AES-256-GCM Encrypted Query Telemetry**: Encrypts logged domains at rest in SQLite using a deterministic SHA-256 IV (`db_key.bin`), protecting user browsing history while still supporting SQL `GROUP BY` and `ON CONFLICT` aggregations.

## Quick Start — Local Dashboard & DNS Engine (One Command)

Test the Go DNS filtering engine and 7-chart React analytics dashboard locally without an Android device using **Docker Compose v2**:

```bash
git clone https://github.com/sarveshinsight/ublockdns-local-android.git && cd ublockdns-local-android && docker compose up --build -d
```

- **Analytics Dashboard & Rule Manager:** [http://localhost:8080](http://localhost:8080)
- **Local DNS Endpoint:** `127.0.0.1:10053` (UDP; mapped from container port `53/udp`)
- **Stop Services:** `docker compose down`

> **On Android devices**, install the prebuilt APK from **[Releases](../../releases/latest)** to run the same Go engine natively inside a rootless `VpnService`.

## Architecture

```mermaid
flowchart LR
    Device["Android Device Traffic"] -->|"Rootless TUN intercept (:53)"| VPN["Android DnsVpnService (Java)"]
    VPN -->|"Gomobile AAR (mobile.go)"| Resolver["Go DNS Resolver (miekg/dns @ 127.0.0.1:10053)"]
    Resolver --> Custom["1. Custom Rules (urlfilter)"]
    Custom -->|"miss"| LRU["2. In-Memory LRU Cache (100k)"]
    LRU -->|"miss"| Bloom["3. Binary Bloom Filter (bloom.bin, 5M @ 1% FP) -> SQLite"]

    Custom & LRU & Bloom -->|"Blocked"| Sinkhole["Return 0.0.0.0"]
    Bloom -->|"Allowed"| Upstream["Forward to Upstream DNS (1.1.1.1:853 / 8.8.8.8:853)"]

    Resolver -->|"AES-256-GCM EncryptDomain"| DB[("Encrypted SQLite WAL (ublockdns.db)")]
    Sync["Android WorkManager (24h Sync)"] -->|"SHA-256 hash check"| Bloom
    DB -->|"DecryptDomain -> REST API (:8080)"| WebView["Android WebView / Browser"]
    WebView --> UI["React 19 + Recharts (7 Analytics Charts)"]
```

## Highlights
- **100% Local Privacy**: No DNS queries are sent to external UblockDNS servers for filtering.
- **Rootless Android VPN Service**: Uses Android `VpnService` to route DNS traffic to the embedded Go resolver without root access.
- **Gomobile Backend**: Compiles the Go DNS server and HTTP API into a native Android library (`mobile.aar`).
- **OLED Dark-Mode Dashboard**: Built-in React + Recharts UI embedded via `go:embed` (`internal/api/web_dist`) and rendered in an Android `WebView`.
- **Data Science Analytics**: Interactive charts for Query Volume over time, Cumulative Queries, Block Rate Trends, Top Queried/Blocked domains, and Query Type Distribution.
- **Auto-Updater & Background Sync**: Checks GitHub Releases for APK updates (`/api/app/check-update`) and syncs blocklists in the background via Android `WorkManager`.

## How to Install / Download (Android APK)

You don't need to build the app from source to use it! GitHub Actions CI builds and signs the APK on every release.

1. Navigate to the **[Releases](../../releases/latest)** section of this repository.
2. Under "Assets", download the latest `ublockdns-*.apk` file.
3. Open the downloaded file on your Android device (allow installation from unknown sources if prompted).
4. Open **uBlockDNS** and toggle **Protection** to start the local VPN.

## Building Android APK from Source

### Prerequisites
- Node.js (v20+)
- Go (1.21+)
- Gomobile (`go install golang.org/x/mobile/cmd/gomobile@latest`)
- Android Studio / Android SDK (API 34)

### Steps
1. **Build the React Frontend:**
   ```bash
   cd web
   npm install
   npm run build
   cd ..
   ```

2. **Compile the Go Library:**
   ```bash
   gomobile init
   gomobile bind -target=android -androidapi 24 -o android-app/app/libs/mobile.aar ./mobile
   ```

3. **Build the APK:**
   Open `android-app` in Android Studio and click **Build > Build Bundle(s) / APK(s) > Build APK(s)**, or run Gradle from the CLI:
   ```bash
   cd android-app
   ./gradlew assembleDebug
   ```

## Tech Stack
- **Backend**: Go (`github.com/miekg/dns`, `github.com/go-chi/chi/v5`, `modernc.org/sqlite`, `crypto/aes` GCM)
- **Filtering**: `AdguardTeam/urlfilter`, `bits-and-blooms/bloom/v3`, `hashicorp/golang-lru/v2`
- **Frontend**: React 19 + Vite + Recharts + Lucide icons
- **Android Integration**: `VpnService`, `WorkManager` (`SyncWorker.java`), and `JavascriptInterface` bridge (`MainActivity.java`)
