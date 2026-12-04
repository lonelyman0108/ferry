<p align="center">
  <img src="docs/images/logo.svg" width="88" alt="Ferry">
</p>

<h1 align="center">Ferry</h1>

<p align="center">
  <strong>Your sessions, ferried home.</strong><br>
  Catch the login state your own apps emit on your own phone, verify and keep it, then deliver it to your own automation.
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/github/license/lonelyman0108/ferry?style=flat-square" alt="Apache-2.0"></a>
  <a href="https://github.com/lonelyman0108/ferry/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/lonelyman0108/ferry/ci.yml?branch=main&style=flat-square&label=CI" alt="CI"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/lonelyman0108/ferry?style=flat-square&logo=go&logoColor=white" alt="Go">
  <img src="https://img.shields.io/badge/single_binary-one_port-5b49b8?style=flat-square" alt="Single binary">
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="docs/getting-started.md">Walkthrough</a> ·
  <a href="docs/architecture.md">How it works</a> ·
  <a href="docs/security.md">Security model</a> ·
  <a href="README.md">简体中文</a>
</p>

<p align="center">
  <img src="docs/images/overview.png" alt="Ferry overview: devices, sources and destinations as a flow graph" width="860">
</p>

> [!NOTE]
> The interface and the in-depth docs are in Chinese. This page is a translated overview.

## Why Ferry

Sign-in scripts on Qinglong live and die by login state, and login state always expires. The usual fixes — copying tokens out of packet captures by hand, or maintaining a bespoke plugin for every app — are tedious and brittle.

Ferry takes a different stance: **a session is only ever minted when you open the app yourself, so that is the moment to catch it.**

- **One script, five clients.** Surge, Loon, Quantumult X, Stash and Egern share a single `ferry.js`; subscriptions are generated per client. Extraction rules live on the server and are fetched on demand with ETag caching — only a change of MITM hostnames marks a subscription as needing an update.
- **Verify before you trust.** Every value passes static validation and optional active validity check or manual review. JWT expiry is read automatically for early warnings, and you can also run manual validity checks on demand or enable optional periodic checks per source.
- **Rule workbench with live testing.** Paste a cURL command or raw HTTP request — even across multiple named samples — to preview matching, field extraction and validation, rendered output variables, and validity check results side by side.
- **Real-time visibility, nothing lost.** The web UI stays live via Server-Sent Events (SSE). Each capture is stored as a version you can inspect, restore or re-push; a unified timeline tracks captures, reviews, deliveries and notifications, while viewing raw sensitive values always requires an admin session and writes to the audit log.
- **Delivery you can see.** Output variables are delivered to Qinglong or a webhook, failures retry with exponential backoff, and the live status is drawn directly on the flow graph.
- **One binary, one port.** Go with an embedded UI; SQLite out of the box, PostgreSQL or MySQL when you need them.

## What it works with

| | |
| :-- | :-- |
| **Proxy clients** | <img src="https://img.shields.io/badge/Surge-1F1F1F?style=flat-square" alt="Surge"> <img src="https://img.shields.io/badge/Loon-6E56CF?style=flat-square" alt="Loon"> <img src="https://img.shields.io/badge/Quantumult_X-0A84FF?style=flat-square" alt="Quantumult X"> <img src="https://img.shields.io/badge/Stash-FF6B00?style=flat-square" alt="Stash"> <img src="https://img.shields.io/badge/Egern-2E7D32?style=flat-square" alt="Egern"> <img src="https://img.shields.io/badge/Shadowrocket_(Surge_format)-555555?style=flat-square" alt="Shadowrocket"> |
| **Destinations** | <img src="https://img.shields.io/badge/Qinglong_OpenAPI-0F9D58?style=flat-square" alt="Qinglong"> <img src="https://img.shields.io/badge/Webhook_(optional_HMAC)-5A6B7B?style=flat-square" alt="Webhook"> |
| **Notifications** | <img src="https://img.shields.io/badge/Bark-FF3B30?style=flat-square" alt="Bark"> <img src="https://img.shields.io/badge/Telegram-26A5E4?style=flat-square&logo=telegram&logoColor=white" alt="Telegram"> <img src="https://img.shields.io/badge/Webhook-5A6B7B?style=flat-square" alt="Webhook"> |
| **Databases** | <img src="https://img.shields.io/badge/SQLite-003B57?style=flat-square&logo=sqlite&logoColor=white" alt="SQLite"> <img src="https://img.shields.io/badge/PostgreSQL-4169E1?style=flat-square&logo=postgresql&logoColor=white" alt="PostgreSQL"> <img src="https://img.shields.io/badge/MySQL-4479A1?style=flat-square&logo=mysql&logoColor=white" alt="MySQL"> |

## Scope

Ferry is built for exactly one situation: **your accounts, your devices, your automation.**

| Principle | Where it shows |
|---|---|
| Only your own accounts, strictly local & self-hosted | All credentials and secrets stay solely on your own devices and self-hosted instance. Ferry ships with the official [ferry-hub](https://github.com/lonelyman0108/ferry-hub) source repository for public extraction rules — strictly opt-in, diff-reviewed before every import or update, with zero auto-overwrite and no hosted credentials |
| Only your own devices | Subscriptions are installed by hand and trust a CA certificate you generate |
| Every capture is visible | The phone shows a notification by default; a full audit trail is kept on the server |
| Nothing hidden, nothing spread | No silent capture, no multi-user bulk distribution, no bypasses |

## Quick start

```bash
docker run -d --name ferry -p 8080:8080 -v ferry-data:/data ghcr.io/lonelyman0108/ferry:latest
docker logs ferry        # note the setup_token=… line
```

Images are published for amd64 and arm64; on Docker Hub it is `lonelyman0108/ferry`. Compose files, PostgreSQL and prebuilt binaries are covered in [Deployment](docs/deployment.md) (Chinese).

Then four steps to your first working chain:

1. **Initialise** — open `http://localhost:8080`, enter the setup token from the log, and let the wizard pick a database, generate the master key and create the admin; completing setup signs you in automatically.
2. **Add a source** — an empty Overview guides you to import from the official [ferry-hub](https://github.com/lonelyman0108/ferry-hub) repository (**Sources → Browse Repositories**), or import a source JSON (file, URL, or one-click `/sources/import?url=…`) / craft your own; paste a cURL command or raw HTTP request to test matching, extraction, output rendering and validity checks live.
3. **Install a subscription** — create one for your phone's proxy client (defaults to covering all sources and automatically recommends transport encryption for `http://` endpoints) and install it in one tap; from then on, opening the app sends login state back automatically.
4. **Set up delivery** — add a Qinglong or webhook destination (with test-before-save) and a push rule; new values are delivered automatically once valid, and every capture, review, delivery and notification appears in real time on the unified timeline and audit log.
5. **Settings (optional)** — flattened into **Connection & Network** (access endpoints, optional admin URL for notification deep links, and GitHub direct / mirror prefix / HTTP or SOCKS5 proxy settings), **Account & Tokens**, and **System Info**.

## How it works

```mermaid
flowchart LR
  subgraph Phone["Your phone"]
    App["App"] --> Proxy["Proxy client"] --> Script["ferry.js"]
  end
  subgraph Server["Ferry"]
    direction TB
    Check["Validate · dedupe"] --> Version["Version · validity check / review"]
  end
  Script -- "capture (optionally sealed)" --> Check
  Check -. "extraction rules" .-> Script
  Version -- "push, with retry" --> Dest["Qinglong / Webhook"]
  Version -. "notify" .-> Ch["Bark / Telegram / Webhook"]
```

The phone only picks out declared fields as requests pass by; validation, versioning, delivery and SSE live updates all happen on the server. Components, the full journey of a capture and the core concepts are documented in [How it works](docs/architecture.md) (Chinese).

## License

[Apache-2.0](LICENSE)
