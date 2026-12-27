<div align="center">

# 🎓 Campus-Backend

**The API behind the TUM Campus Apps. One Go binary serves gRPC and REST, and also scrapes the campus for data.**

[![CI](https://github.com/TUM-Dev/Campus-Backend/actions/workflows/main.yml/badge.svg)](https://github.com/TUM-Dev/Campus-Backend/actions/workflows/main.yml)
[![Lint](https://github.com/TUM-Dev/Campus-Backend/actions/workflows/lint.yml/badge.svg)](https://github.com/TUM-Dev/Campus-Backend/actions/workflows/lint.yml)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)
[![API](https://img.shields.io/badge/API-api.tum.app-0065BD)](https://api.tum.app)

[**Try the API**](https://api.tum.app) · [**Proto definition**](server/api/tumdev/campus_backend.proto) · [**Quick start**](#-quick-start) · [**Contributing**](#-contributing)

</div>

---

Every time a student at the Technical University of Munich opens the TUM Campus App to check today's menu, rate a dish, find out how crowded the Mensa is, or see what [TU Film](https://www.tu-film.de) is showing this week, the request ends up here.

The API is **public**. If you want to build something for campus, you can use it too. Please use it responsibly.

## ✨ What it does

| | Feature | Where the data comes from |
|---|---|---|
| 🍝 | **Canteens and dishes**: menus, opening info, ratings with tags | [eat-api](https://tum-dev.github.io/eat-api/) + ratings from app users |
| 👥 | **Live canteen head count**: how full is the Mensa right now? | Estimated from LRZ Wi-Fi access point stats |
| 📰 | **News and alerts** from TUM sources | Scraped on a schedule by cron jobs |
| 🎬 | **Movies** from TU Film, with posters and metadata | tu-film.de + [OMDb](https://omdbapi.com/) |
| 🏛️ | **Student clubs and student councils** directory | Scraped from the student council site |
| 💬 | **Feedback** with image uploads (gRPC streaming), sent out by email | App users |
| 📱 | **Update notes** and device registration | App users |

## 🏗️ How it works

```
 Campus apps ──gRPC──┐
                     ▼
               ┌── :50051 (cmux) ──┐
               │                   │
         application/grpc        HTTP/1
               │                   ├── /v1/*      → grpc-gateway ─┐
               ▼                   ├── /swagger/  → Swagger UI    │
          gRPC server ◀────────────┼───────────────────────────────┘
               │                   ├── /metrics   → Prometheus
               ▼                   ├── /files/    → /Storage
         CampusServer              └── /health
               │
               ▼
             MySQL ◀── CronService (scrapers, polls `crontab` every 30 s)
```

In production, REST is served at [api.tum.app](https://api.tum.app), gRPC at `api-grpc.tum.app:443`, the admin workspace at `admin.tum.app`, and the student club portal at `clubs.tum.app`.

- **One proto, two protocols.** [`campus_backend.proto`](server/api/tumdev/campus_backend.proto) is the single source of truth. gRPC stubs, the REST gateway and the OpenAPI spec are all generated from it.
- **One port.** [`cmux`](https://github.com/soheilhy/cmux) looks at each connection and sends it to gRPC or HTTP.
- **Built-in cron.** Scrapers and downloaders run inside the same binary, scheduled from the `crontab` table.
- **Observability.** Prometheus metrics, Sentry error reporting and structured logs via logrus.

## 🚀 Quick start

You need [Docker](https://docs.docker.com/get-docker/). That's it.

```bash
git clone https://github.com/TUM-Dev/Campus-Backend.git
cd Campus-Backend
docker compose -f docker-compose.local.yml up --watch
```

This starts MySQL and the backend at `localhost:50051`. With `--watch`, the server is rebuilt and restarted every time you save a file in `server/`. Changes to tests, test data and Markdown files are ignored. Use `up -d` instead if you just want it running in the background.

Now try it:

```bash
# REST
curl localhost:50051/v1/canteen/allCanteens
curl localhost:50051/v1/news/sources

# gRPC (server reflection is enabled)
grpcurl -plaintext localhost:50051 list
grpcurl -plaintext localhost:50051 api.Campus/ListCanteens
```

| URL | What you get |
|---|---|
| `localhost:50051/v1/…` | REST API |
| `localhost:50051/swagger/` | Swagger UI (see [note](#-gotchas)) |
| `localhost:50051/metrics` | Prometheus metrics |
| `localhost:50051/health` | Health check |
| `localhost:3306` | MySQL (data persists in the `mysql-data` volume) |

### Running without Docker

The admin dashboard embeds npm packages, so run `npm ci` in `server/admin/` (needs Node.js) before the first build and after `package.json` changes.

```bash
cd server
(cd admin && npm ci)
DB_DSN='root:secret_root_password@tcp(localhost:3306)/campus_db?charset=utf8mb4&parseTime=True&loc=Local' go run .
```

## 🛠️ Development

All Go commands run from `server/`, after `npm ci` has installed the admin dashboard's npm packages.

```bash
(cd admin && npm ci)
go build ./...
go test ./...            # spins up a MySQL testcontainer, so Docker is required
bash api/generate.bash   # regenerate gRPC, gateway and Swagger code from the proto
```

Tests that need a database start one MySQL container per test binary via [testcontainers](https://golang.testcontainers.org/) and give each test its own database with the production schema. To reuse a MySQL server that's already running:

```bash
TEST_MYSQL_DSN='root:secret_root_password@tcp(localhost:3306)/' go test ./...
```

VS Code users get debug configs for free in [`.vscode/launch.json`](.vscode/launch.json).

### 🗺️ Repo map

```
server/
├── main.go                       # entry point: cmux, gRPC, gateway, HTTP routes
├── api/tumdev/                   # campus_backend.proto + generated code
├── backend/                      # one file per domain: cafeteria.go, news.go, movie.go, …
│   ├── cron/                     # scheduled scrapers and downloaders
│   └── migration/                # schema migrations (legacy Go + Atlas-generated sql/)
├── model/                        # GORM models, one per table
└── utils/                        # DB setup, test containers, telemetry, error mapping
client/                           # example gRPC clients (separate Go module)
```

### Recipes

<details>
<summary><b>➕ Add a new endpoint</b></summary>

1. Add an `rpc` with a `google.api.http` option, plus its request and reply messages, to [`campus_backend.proto`](server/api/tumdev/campus_backend.proto).
2. Run `bash api/generate.bash` and commit the generated files.
3. Implement the method on `*CampusServer` in `server/backend/<domain>.go`. Start it with `s.checkDevice(ctx)` and return `status.Error(codes.X, …)` errors.

⚠️ Released apps depend on this API. Never renumber or reuse proto field numbers. A proto change on `main` automatically opens a PR in [Campus-Flutter](https://github.com/TUM-Dev/Campus-Flutter).

</details>

<details>
<summary><b>🗄️ Change the database schema</b></summary>

Migrations are generated with [Atlas](https://atlasgo.io) from the GORM models and applied by the server on startup.

1. Edit the model in `server/model/`. If it's a new model, add it to `migration.Models()`.
2. In `server/`, run `atlas migrate diff --env gorm <short_name>` ([install Atlas](https://atlasgo.io/getting-started#installation); Docker is required). It writes `backend/migration/sql/<version>_<short_name>.sql` and updates `atlas.sum`.
3. Review the generated SQL and commit it together with `atlas.sum`.

For data changes, or for views and triggers (which Atlas' free edition doesn't manage), edit the generated file or create one with `atlas migrate new --env gorm <short_name>`, then run `atlas migrate hash --env gorm`.

The desired schema is the models plus [`legacy.sql`](server/tools/atlasloader/legacy.sql), which declares production tables without a model. The Go migrations in `backend/migration/` are frozen, including the post-baseline registry; a regression test rejects new Go migration IDs. Keep existing IDs for compatibility, but never duplicate an Atlas schema change in Go. CI fails, and comments the missing SQL on your PR, if the models change without a migration.

</details>

<details>
<summary><b>⏰ Add a cron job</b></summary>

1. Add a type constant in `backend/cron/cronjobs.go`, add it to `handledTypes`, and handle it in the `switch`.
2. Add the value to the `type` enum in `model/crontab.go`.
3. Generate the migration with `atlas migrate diff --env gorm <short_name>`, append the `INSERT` for the `crontab` row, then run `atlas migrate hash --env gorm`.

</details>

## ⚙️ Configuration

| Variable | Required | Purpose |
|---|:---:|---|
| `DB_DSN` | ✅ | MySQL DSN. Docker Compose builds it from `DB_NAME`, `DB_USER_NAME`, `DB_USER_PASSWORD` and `DB_PORT` in [`.env`](.env). |
| `ENVIRONMENT` | | `dev` or `prod`. Changes telemetry behavior. |
| `SENTRY_DSN` | | Error reporting via [Sentry](https://sentry.io) |
| `OMDB_API_KEY` | | Movie metadata from [OMDb](https://omdbapi.com/apikey.aspx) |
| `SMTP_URL`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `SMTP_FROM` | | Sending feedback emails |
| `ADMIN_BASE_URL`, `ADMIN_PASSWORD_SHA256` | | Enable the admin dashboard on its own host (e.g. `https://admin.tum.app`, served at `/`) with a shared password. `ADMIN_BASE_URL` is the HTTPS origin exactly as browsers send it (lowercase, no `:443`, no trailing slash), and `ADMIN_PASSWORD_SHA256` is the hex SHA-256 of a randomly generated password (`openssl rand -base64 32`). Use either the password or SAML, not both; startup fails if both are configured. |
| `CLUBS_BASE_URL` | | Optional HTTPS origin for the student club self-service portal (e.g. `https://clubs.tum.app`, served at `/`). Must use a different host than `ADMIN_BASE_URL`. When set alongside SAML, its `/saml/acs` endpoint is advertised as an additional `AssertionConsumerService` in SP metadata. |
| `ADMIN_SAML_CERT_PEM` / `ADMIN_SAML_CERT_FILE`, `ADMIN_SAML_KEY_PEM` / `ADMIN_SAML_KEY_FILE`, `ADMIN_SAML_ENTITY_ID`, `ADMIN_SAML_IDP_METADATA_URL`, `ADMIN_SAML_SUBJECT_ATTRIBUTE` | | Enable SAML 2.0 SP login (TUM Login) on the admin and club hosts (e.g. for TUM Shibboleth self-service provisioning). Requires `ADMIN_BASE_URL` and an RSA SP certificate/key pair. Allowlisted users are managed in `/users` on the admin host (and their names are requested via SAML and saved on sign-in). SP metadata is served at `/saml/metadata` on the admin host; `ADMIN_SAML_IDP_METADATA_URL` defaults to `https://tumidp.lrz.de/idp/shibboleth`. |
| `ADMIN_ALLOWED_SUBJECTS` | | Optional comma-separated bootstrap allowlist for SAML. Seeded into `admin_users` on startup only when the table is empty; afterwards, manage allowlisted users in `/users`. |
| `TUM_NEWS_USER`, `TUM_NEWS_PASS`, `TUM_NEWS_CHANNEL_ID`, `TUM_NEWS_MANDANT_ID`, `TUM_NEWS_ABSENDER_ID` | | Required together to enable publishing approved events to TUM NewsSpread (`tum-news.max-manager.info`) campus Infoscreens. Optional override: `TUM_NEWS_BASE_URL`. |

The committed `.env` contains only local dev defaults. Put real secrets in `.env.local`, which is gitignored.

### Optional Firebase credentials in production

The usual `docker compose up -d` mounts only `/root/credentials/firebase-remote-config.json`
read-only at `/run/secrets/firebase-remote-config.json`. Compose sets
`GOOGLE_APPLICATION_CREDENTIALS` to this container path. The backend user
(`1000:3000`) needs read access to the file.

If the file is absent, Compose creates an empty **directory** at the host path
ending in `.json`. The backend still starts. Keep `FCM_ENABLED` and
`TUMONLINE_STATUS_SYNC_ENABLED` off until the key is available. If enabled
without usable credentials, the jobs log errors or warnings, skip delivery
and leave the published Remote Config unchanged.

To install the key later, use `rmdir /root/credentials/firebase-remote-config.json`
only if that path is an empty directory. Put the key at that exact path, set
`FIREBASE_PROJECT_ID` in the deployment environment and recreate the container
with `docker compose up -d --force-recreate --no-deps backend` to refresh the mount.

### Register a push installation

Generate 32 cryptographically random bytes **once per installation** and keep them
in secure storage. Send the following over TLS on all four device RPCs (or REST
equivalents), including initial registration.

- Set `device_id` to lowercase hex of SHA-256 over the **raw bytes**. This ID is
  independent of the `x-device-id` telemetry header.
- Send `Authorization: Bearer <hex of the original 32 bytes>` (gRPC metadata key
  `authorization`). Keep the secret out of URLs, logs and request bodies.
- For `CreateDevice` (`POST /v1/device`), set `device_type` and `fcm_token` to the
  platform and current Firebase registration token. Leave `public_key` empty.
  It is accepted only as a legacy fallback for `fcm_token`.

Reuse the same ID and secret for `GetPushPreferences`, `UpdatePushPreferences`,
`DeleteDevice` and token refreshes through `CreateDevice`. A missing or malformed
credential returns HTTP 401, a mismatched ID returns 403, and a token already
registered to a different installation returns 409. A conflict preserves the
previous registration. If secure storage is lost, obtain a fresh FCM token
before registering a new installation.

Menu labels and student prices refer to a specific serving date. Supply the ISO
year, week and weekday to `ListDishRatingSummaries` to retrieve them. Queries
by dish name alone omit these values. A nonzero student `price_per_unit`
means the total depends on the serving size. These dishes have an unknown
fixed price (`price_student_cents` defaults to zero) and remain visible unless
a positive `max_price_student_cents` filter is applied.

### Scheduled push notifications

Keep `FCM_ENABLED=false` (the Compose default) until the backend has Firebase credentials
and the service account can read Remote Config and send FCM messages. Set
`FIREBASE_PROJECT_ID` and `FCM_ENABLED=true` in the deployment to allow the switches below.

In **Firebase Console → Remote Config → Server**, publish four Boolean parameters.
Start with all four set to `false`. Use unconditional defaults, optionally in a parameter group.

| Switch | What it enables |
|---|---|
| `push_notifications_enabled` | Required for every scheduled push |
| `push_mensa_enabled` | One favorite dish digest per weekday for opted-in devices |
| `push_it_status_enabled` | Confirmed IT outages for opted-in devices |
| `push_it_recovery_enabled` | Recovery alerts when IT alerts are enabled, the device opted into recoveries and FCM accepted its outage alert |

Each job reads the [server template](https://firebase.google.com/docs/reference/remote-config/rest/v1/projects.namespaces/getRemoteConfig)
once per run. A missing, invalid or conditional switch counts as off. A failed fetch
suppresses that run. Published changes apply on the next run and do not interrupt a batch
already in progress. IT status polls run about every five minutes. The weekday digest runs
at 09:30 Berlin time with catch-up until noon if the scheduler missed the start.
Muted runs are skipped without replay. The TUMonline banner sync uses the separate client
template and remains independent.

### Test Firebase Cloud Messaging on the server

The standalone check uses the backend's Firebase client without starting cron jobs,
connecting to MySQL, or checking `FCM_ENABLED` or the Remote Config switches. Build from `server/`.
For an ARM64 server, change `amd64` to `arm64`.

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /tmp/fcmtest ./tools/fcmtest
scp /tmp/fcmtest user@server:~/fcmtest
```

On the server, use the app's Firebase project ID and the existing service account file.
The account needs [`cloudmessaging.messages.create`](https://firebase.google.com/docs/reference/fcm/rest/v1/projects.messages/send)
on the target project. The default check sets `validate_only` so Firebase checks the request without delivery.

```bash
export FIREBASE_PROJECT_ID='your-project-id'
export GOOGLE_APPLICATION_CREDENTIALS='/root/credentials/firebase-remote-config.json'
~/fcmtest
```

With Go installed on the server, you can run `go run ./tools/fcmtest` from
`server/` instead of copying the binary. The host check alone does not verify
container permissions. After deployment, check the mount without printing the key.

```bash
docker compose exec -T backend sh -ec 'test -f "$GOOGLE_APPLICATION_CREDENTIALS" && test -r "$GOOGLE_APPLICATION_CREDENTIALS"'
```

For a visible test, allow notifications on your own test device, background the app and
use its FCM registration token from the same Firebase project. In Bash, hide the input
and pass the token over stdin. FCM acceptance alone does not confirm display on the phone.

```bash
read -rsp 'Test device FCM token: ' token && printf '\n' && printf '%s\n' "$token" | ~/fcmtest -send
unset token
```

## 🤝 Contributing

Contributions are very welcome, whether that's a bug fix, a new scraper or a whole new feature for the apps.

1. Install [pre-commit](https://pre-commit.com) so formatting, `goimports`, proto regeneration and `go mod tidy` run automatically:
   ```bash
   pip install pre-commit && pre-commit install
   pre-commit run -a   # optional: check every file once
   ```
2. Make your change, add tests, and open a PR. CI runs the tests, golangci-lint and the migration checks.

Working with an AI coding agent? [`AGENTS.md`](AGENTS.md) has the full conventions.

### 🪤 Gotchas

- `/swagger/` locally has no spec until you copy `server/api/tumdev/campus_backend.swagger.json` to `server/swagger/swagger.json`. The Dockerfile does this for you.
- `docker-compose.yml` is the **production** deployment. Use `docker-compose.local.yml` for local work.
- Some legacy columns have odd names (`lastRun`, `barrierFree_moreInfo`). Production relies on them, so leave them as they are.

## 📜 License

[GPL-3.0](LICENSE). Built with ❤️ by [TUM-Dev](https://github.com/TUM-Dev) for students at TUM.
