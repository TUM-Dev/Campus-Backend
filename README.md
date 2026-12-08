# Campus-Backend

Backend for the TUM Campus Apps. One Go binary serves gRPC and REST and runs scheduled data imports into MySQL.

Production: [REST API](https://api.tum.app), [Swagger](https://api.tum.app/swagger/), gRPC at `api-grpc.tum.app:443`.
The API is defined in [`campus_backend.proto`](server/api/tumdev/campus_backend.proto).

## Local setup

Requires Docker.

```bash
git clone https://github.com/TUM-Dev/Campus-Backend.git
cd Campus-Backend
docker compose -f docker-compose.local.yml up --watch
```

This starts MySQL on port 3306 and the backend on port 50051, rebuilding on source changes.
Use `up -d` instead of `up --watch` to run in the background.
`docker-compose.yml` is for production; use `docker-compose.local.yml` locally.

```bash
curl localhost:50051/v1/canteen/allCanteens
grpcurl -plaintext localhost:50051 list
```

| Path | Purpose |
|---|---|
| `/v1/` | REST API |
| `/swagger/` | Swagger UI |
| `/metrics` | Prometheus metrics |
| `/health` | Health check |

## Development

Run Go commands from `server/`. To run outside Compose, set `DB_DSN` and use `go run .`.

```bash
go build ./...
go test ./...
bash api/generate.bash
```

Database tests require Docker or an existing MySQL server. Each test gets an isolated database.

```bash
TEST_MYSQL_DSN='user:password@tcp(localhost:3306)/' go test ./...
```

API changes start in the proto; regenerate rather than editing generated files. Never renumber or reuse field numbers.
`client/` is a separate Go module and is not covered by server tests.

For schema changes, edit the models, register new models in `migration.Models()`, then generate and review the SQL:

```bash
atlas migrate diff --env gorm <name>
```

Commit the SQL and `atlas.sum`. For manual SQL edits, run `atlas migrate hash --env gorm`.
Existing Go migration registries are frozen; new migrations belong in `backend/migration/sql/`.

Install [pre-commit](https://pre-commit.com) before contributing:

```bash
pip install pre-commit
pre-commit install
pre-commit run -a
```

CI runs tests, lint and migration checks. See [AGENTS.md](AGENTS.md) for the repository layout and change conventions,
and [`.vscode/launch.json`](.vscode/launch.json) for debug configurations.

## Configuration

| Variable | Purpose |
|---|---|
| `DB_DSN` | Required MySQL DSN; supplied by Compose for local use |
| `ENVIRONMENT` | `dev` or `prod` telemetry behavior |
| `SENTRY_DSN` | Error reporting |
| `OMDB_API_KEY` | Movie metadata |
| `SMTP_URL`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `SMTP_FROM` | Feedback emails |

The committed `.env` contains local defaults only. Keep secrets in the ignored `.env.local` and load it explicitly:

```bash
docker compose --env-file .env.local -f docker-compose.yml up -d
```

## Notes

- Outside Docker, copy `server/api/tumdev/campus_backend.swagger.json` to `server/swagger/swagger.json` for Swagger UI.
- Legacy column names such as `lastRun` and `barrierFree_moreInfo` must match production.

## License

[GPL-3.0](LICENSE).
