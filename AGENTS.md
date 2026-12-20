# AGENTS.md

Backend for the TUM Campus Apps (Android, iOS, Flutter): one Go binary that serves gRPC and REST on one port and runs cron jobs that scrape data into MySQL. It runs in production at `api.tum.app`, and released apps call it directly.

Work like a principal Go engineer: idiomatic, simple Go in the style of the surrounding package, the smallest change that solves the problem, a test for every behavior change, and a PR that states what you verified and how.

[README.md](README.md) is the map. It has the repo layout, the env-var table under **Configuration**, and, under **Recipes**, the steps for adding an endpoint, changing the database schema, and adding a cron job. Before you start one of those three tasks, read its recipe. The rules below add to it.

## Commands

Run `go` commands from `server/`. `client/` is a separate Go module, and `go test ./...` in `server/` doesn't cover it.

- `go test ./...` starts one MySQL testcontainer per test binary, so it needs Docker. To use a running MySQL instead, set `TEST_MYSQL_DSN='root:pw@tcp(localhost:3306)/'`.
- `DB_DSN='user:pw@tcp(localhost:3306)/campus_db?charset=utf8mb4&parseTime=True&loc=Local' go run .` runs the server. For a full local stack, run `docker compose -f docker-compose.local.yml up -d` from the repo root.
- `bash api/generate.bash` regenerates the protobuf, gateway and Swagger code. It needs buf, goimports and the protoc plugins in `$(go env GOPATH)/bin`.
- Run `pre-commit run -a` before pushing. CI runs the same hooks (go fmt, goimports, proto regeneration, `go mod tidy`) plus golangci-lint (pinned in `.github/workflows/lint.yml`).

## API

- `server/api/tumdev/campus_backend.proto` is the single API definition. The `*.pb.go`, `*.pb.gw.go`, `*_grpc.pb.go` and `*.swagger.json` files next to it come from `generate.bash`: change the proto and regenerate.
- Released apps depend on proto field numbers. Give new fields new numbers, and keep every existing number with its meaning. A proto change on `main` opens a PR in `TUM-Dev/Campus-Flutter` (`client_update.yml`).
- Return gRPC status errors. `utils.GrpcErrorToWebError` maps them for REST. Keep `codes.Internal` messages generic, and log the real error with logrus.

## Database

- New migrations are Atlas SQL files in `server/backend/migration/sql/`. The Go migrations in `backend/migration/*.go` are frozen.
- `server/tools/atlasloader/legacy.sql` declares the production tables that have no model, and the foreign keys whose production names GORM can't generate. Relations tagged `constraint:-` have their foreign key there.
- Models use explicit `gorm:"column:…;type:…"` tags, `guregu/null` types for nullable columns, and foreign keys on the relation field (`constraint:OnUpdate:CASCADE,OnDelete:CASCADE`).
- Match legacy table and column names exactly (`lastRun`, `barrierFree_moreInfo`), because production depends on them.
- `test_migration.yml` applies the migrations like production (with `CI_EXIT_AFTER_MIGRATION=true`, the server exits after migrating). If the models changed without a migration, it fails and comments the missing SQL on the PR.

## Cron jobs

- A new job type needs its constant in `backend/cron/cronjobs.go`, an entry in `handledTypes` and a case in the `switch`. The server skips `crontab` rows whose type isn't in `handledTypes`.

## Tests

- Tests use `testify` (`require`, `suite`). Handler unit tests in `backend/` use `go-sqlmock` with the GORM mysql dialector and match queries with `regexp.QuoteMeta`. Copy the setup from `news_test.go`.
- Tests that need a real DB call `utils.SetupTestContainer(ctx, t)`, which gives each test its own database with the production schema.
- Cron jobs write to `cron.StorageDir` (default `/Storage/`). In tests, point it at `t.TempDir()`.

## Screenshots for frontend-visible changes

Screenshots are the proof that a frontend-visible change works. A change that alters anything a person sees (today the `/admin/` dashboard and `/swagger/`) is done only when its PR body embeds screenshots of every affected page, taken from the real rendered page after the change. Show before and after when an existing page changed, and add dark-mode or 600px-wide shots when the change touches those styles. If you can't render a page, the change isn't done: say so in the PR and leave it open as a draft.

The admin dashboard's design rules (colors, corners, breakpoints) are in [`server/admin/AGENTS.md`](server/admin/AGENTS.md). Read it before changing a template or `style.css`.

- Render the page by running the server with the `ADMIN_*` variables from the README, or from a throwaway test against a test database. Capture it with headless Chrome.
- Host the images on the images-only `pr-shots` branch, in a `<pr-number>/` folder, as a new commit on top of `origin/pr-shots`. Other PRs' images live there, so the push is a plain fast-forward. Before pushing, check that `git diff --stat origin/pr-shots <new-commit>` lists only your added files.
- Embed the images with commit-SHA URLs: `https://github.com/TUM-Dev/Campus-Backend/raw/<sha>/<pr-number>/<file>.png`.
- When you ask another agent to review a UI change, give it the screenshot paths too.

## Gotchas

- `docker-compose.yml` is the **production** deployment (Cloud SQL proxy + Traefik). Use `docker-compose.local.yml` for local work.
- Locally, `/swagger/` has no spec until you copy `api/tumdev/campus_backend.swagger.json` to `swagger/swagger.json`. The Dockerfile does this.
- The root `.env` is committed and holds only local dev defaults. Put real secrets in `.env.local`, which is gitignored.
