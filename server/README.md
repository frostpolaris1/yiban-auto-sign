# server

Go service for the only active stack (`server/` + `ui/`). The Python line
(`yiban/`, `web/`) was retired and deleted on 2026-11-27; this directory never
imported it.

## Layout

Full tree and naming rules: [`../STRUCTURE.md`](../STRUCTURE.md); the registered
directory roster is [`structure.tsv`](structure.tsv). The entries below are the
single-source owners plus the build and gate files; this list is not the whole
tree.

```text
server/
├── canonical.tsv              single-source rules (concept, owner, pattern)
├── contracts/                 host API contract v1 (OpenAPI 3.1 YAML); the endpoint
│                             roster lives in contracts/README.md
├── oapi-codegen.yaml          generator config (pinned v2.8.1)
├── cmd/                       process entrypoints: server, cli, bench, probe-login
├── migrations/postgres        goose migrations, embedded in the binary
├── internal/buildinfo         release identity (version/commit/build_time via ldflags)
├── internal/configdata        registry.json embedded at build time: the config key
│                             roster read by the server, the CLI and doctor
├── internal/assembly          the only wiring point; imported by cmd only
├── internal/core/fsperm       the only POSIX permission-bit judgment
├── internal/core/clock        the only wall-clock reader
├── internal/core/status       the only task-state definition
├── internal/core/errs         stable error codes
├── internal/core/auth         session contract (roles, users, SessionIssuer)
├── internal/core/mask         the only masking implementation
├── internal/core/logfield     the only structured-log field key table
├── internal/core/retry        the only retry policy
├── internal/core/egress       the only egress identity
├── internal/core/plan         the only slot geometry
├── internal/core/capacity     the only capacity formula
├── internal/core/window       the only window predicates and edge shrinking
├── internal/core/rate         the only per-egress GCRA limiter
├── internal/core/account      account status, record and credential types
├── internal/core/audit        audit chain encoding and verification
├── internal/core/scope        master / admin / user authorization scope
├── internal/core/school       school and binding types
├── internal/core/user         user record types
├── internal/core/image        the only image preprocessing
├── internal/core/photo        photo value types and retention predicates
├── internal/core/location     geofence geometry predicates
├── internal/core/edge         the only deployment-edge mode and plaintext-exposure judgment
├── internal/core/schedule     calendar, engine and stats read models
├── internal/core/mail         mail sender port and failure classes
├── internal/core/webhook      webhook push port and failure classes
├── internal/core/notify       in-app notification and daily digest models
├── internal/core/diagnostic   diagnostic read-model values and suggestion words
├── internal/app/<domain>      use cases and repository ports: auth, user, school,
│                             schooladmin, account, schedule, timepref, calendar,
│                             stats, photos, location, audit, diagnostic, egress,
│                             worker, events, retention, notify, settings
├── internal/app/selfcheck     one-click update self-check (read-only)
├── internal/adapters/pg       PostgreSQL repositories, pool, transactions, migrations
├── internal/adapters/config   the only environment reader
├── internal/adapters/session  in-memory SessionIssuer (development only)
├── internal/adapters/mail     the core/mail.Sender SMTP implementation
├── internal/adapters/webhook  ServerChan and custom webhook push outlets
├── internal/adapters/storage  content-addressed local blob store for photos
├── internal/adapters/legacy   one-time old-stack import (CLI only, not wired)
├── internal/entry/http/<domain>  Gin handlers by domain: user, school, account,
│                             admin, schedule, signing, photos, location, events,
│                             calendar, ratelimit, notify, system, audit
├── internal/entry/http/oapi     generated contract types and Gin handlers
├── internal/entry/http/router   Gin assembly, middleware, auth and cookies
├── internal/entry/http/respond  the only error envelope
├── internal/signing/contract  provider v1
├── internal/signing/protocol  provider wire protocol and crypto
├── internal/signing/providers  platform provider implementations
├── internal/signing/conformance  provider conformance suite
├── internal/signing/fake      scripted provider for tests
├── tools/gate                 single-source scanner
├── tools/structure            repository layout and naming gate
├── tools/logfield             structured-log key gate
├── structure.tsv              registered directories for the structure gate
├── THIRD_PARTY_LICENSES.md    generated dependency license manifest
└── scripts/verify.sh          gofmt + vet + test + gate + drift + structure + license
```

Layer and domain rules are in `../STRUCTURE.md`; registered directory names are
in `structure.tsv`.

## Deploy

The service is one Go binary. It serves `/api/*` and, when `YIBAN_UI_DIR`
points at a built frontend directory, the pages and SPA deep links as well.
Full install and upgrade steps: [`../deploy/README.md`](../deploy/README.md).
Deployment assertions: [`../docs/dev/deploy-e2e.md`](../docs/dev/deploy-e2e.md).
What to change where, which keys are secret and how a change takes effect:
[`../docs/ops/config-map.md`](../docs/ops/config-map.md).

There is no web onboarding page. The first master account is created from the
CLI (`yiban-cli user create-master`, password over stdin); the commands for
both deploy shapes are in `deploy/README.md`, and the RC-to-production
cutover checklist is [`../docs/ops/cutover.md`](../docs/ops/cutover.md).

## Commands

```bash
cd server
./scripts/verify.sh
go test -count=1 ./...
go run ./tools/gate -root . -rules canonical.tsv
go run ./tools/structure -root .. -rules structure.tsv
./scripts/generate.sh --check
./scripts/license.sh --write
```

Repository-root entries: `bash scripts/verify-stacks.sh` runs the server
gates above and the ui gates in one command; `bash scripts/dev-verify.sh
--ci` is the CI key subset (it runs on the Linux runner in place and is not
supported from Windows). In `ui`, `npm run test:e2e:fast` runs the fast
behavior and screenshot suites.

## License gate

`scripts/license.sh` scans every third-party module with `go-licenses` v1.6.0
and compares the result with `THIRD_PARTY_LICENSES.md`.

- Allowed: Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC, MIT, 0BSD, CC0-1.0,
  BlueOak-1.0.0.
- GPL, AGPL, unknown and license-less modules exit 1.
- A missing scanner, an empty scan or a missing direct dependency exits 2.

The scanner is installed into the user cache on first use. Run
`./scripts/license.sh --write` after a dependency change. Set `GO_LICENSES` to
use a local scanner binary.

## Canonical rules

`canonical.tsv` is the only list of owners. A rule has six tab-separated
columns:

```text
id  kind  owner  pattern  allow  message
```

- `kind=call`: forbidden `pkg.Func` calls outside `owner` (and `allow`).
- `kind=string`: forbidden exact string literals outside `owner`.
- `kind=func` / `kind=type`: forbidden definitions outside `owner`.
- `kind=import`: forbidden imports inside `owner`.
- `kind=forbid`: forbidden `pkg.Func` calls **inside** `owner`; the inverse of
  `call`. `owner` is the checked scope and must be non-empty. `owner *` is valid
  for `import` and `forbid`: it means "check every scanned file", with `allow`
  still exempting prefixes.

`import` and `forbid` owners are checked scopes: each must match at least one Go
file. A rule that matches no files is an error (exit 2). A test-file owner is
counted here but only scanned in the `-tests` pass.

`call`, `string`, `func` and `type` rules also have anchors. Their `owner` must
match at least one Go file, and their `pattern` must appear in the widest scan
(test files included). A rule whose owner or pattern has been renamed is an
error (exit 2), not a silent green. A `string` pattern may list several values;
one surviving value is enough. When the thing to guard does not exist yet, use
`forbid`; a `call` rule for an absent pattern is rejected.

The gate is empty-safe: an empty rule file is an error, never a green run.

## Release checks

The application rejects email addresses that contain Unicode format characters
(Cf). The database CHECK does not. Before a release, confirm the target database
has no such rows:

```sql
SELECT count(*) FROM users
WHERE email ~ '[\u00AD\u0600-\u0605\u061C\u06DD\u070F\u0890-\u0891\u08E2\u180E\u200B-\u200F\u202A-\u202E\u2060-\u2064\u2066-\u206F\uFEFF\uFFF9-\uFFFB]';
```

The query covers all BMP Cf ranges. Astral Cf code points (U+110BD, U+E0001,
U+E0020–U+E007F) are not covered. The application check uses the full Unicode
category and remains the authoritative gate.

### Product version

The repository root `VERSION` file is the single source of the Go-line
product version; it holds one `X.Y.Z` line and only moves forward (v0.7.0
was the first release of the Go line; still pre-1.0). `server/scripts/build-release.sh` refuses to build a
release without it and injects version/commit/build_time into both binaries
via ldflags. Release tags are `v$VERSION`.
`scripts/release-check.sh --only go-version` asserts the product side only:
`VERSION` present and well-formed, both built binaries self-reporting it,
and the tag `v$VERSION` pointing at HEAD. Before the tag exists the item
fails, which is expected while preparing a release. The contract's
`info.version` is the API contract version and is never synchronized with
it. The top `CHANGELOG.md` entry must equal `v$VERSION` from the root
`VERSION`; that is the single-repository rule `scripts/release-check.sh
--only version` enforces. See [`contracts/README.md`](contracts/README.md)
for the versioning split.

## Status

The service implements the contract end to end. The endpoint roster —
methods, paths, roles and per-endpoint semantics — lives in
[`contracts/README.md`](contracts/README.md) and is the single source; this
section names capabilities, not routes.

Covered: auth and password reset; self-service delete and restore for users
and accounts with a 7-day grace window (delete answers `recover_until`, a
grace-window login with the correct password carries
`details.recoverable`, a restore whose phone or email was re-claimed
answers 409; physical purge is master/admin-only); users with batch
actions; schools and administrator bindings; accounts with batch actions
and credentials (platform detect, verify, manual review or the
confirm-defaults auto-approve, batch sign with a random pick among
equivalent tasks, person-name reveal); photos with retention, an optional
random safety crop and school-owned default photos (a per-school asset
with an independent lifecycle, migration 00031); location policies;
scheduling — windows, previews, the daily plan build with the weekend gate
and the front/uniform sign distribution, time preferences with a switch
cooldown; the signing worker with leases, retries and a fail-closed global
pause switch (paused answers 503 on manual sign and the interactive
platform surfaces); audit with an on-demand chain status check; events,
diagnostics and retention; announcements;
in-app notifications with email and webhook delivery (ServerChan Turbo or a
custom https outlet behind an SSRF allowlist) and a daily failure digest;
runtime settings write-back — schedule margins and the time-preference
switch, the weekend gate and default window minutes, the sign distribution,
quotas (default one user and one account, `0` = unlimited), the SMTP
transport and the engine pause — persisted in the settings table with a
same-transaction audit row and effective without a restart; SMTP config
edited online with the password sealed at rest and masked on read; and the
public pages `/api/changelog`, `/terms`, `/privacy` and `/robots.txt`. The
production assembly wires every contract endpoint; a handler that is not
wired answers 501.

The Python line was retired on 2026-11-27 and is no longer in the tree.

`scripts/generate.sh --check` fails when `contracts/openapi.yaml` and the
generated code drift apart.

Database tests need a real PostgreSQL 18 and the DSN in
`YIBAN_TEST_DATABASE_URL` (see Environment). CI starts a `postgres:18`
service for the `stacks` job. When the DSN is set, `scripts/verify.sh`
exports `PGOPTIONS=-c synchronous_commit=off` to its child processes: the
disposable test database skips the WAL flush per commit, which roughly
halves the wall clock of the database-backed packages without changing
transaction visibility or any assertion. `PGOPTIONS` is a session setting
for the clients `verify.sh` starts; the setting is not persisted in the
database and production connections are unaffected.

## Boundary

- `core` is pure: no I/O, no clock, no random.
- `app` owns use cases and transaction boundaries; no SQL or HTTP.
- `adapters` are the only I/O surface.
- `entry` only translates HTTP; it does not import adapters.
- `signing/providers` must not import the host.

## Environment

`cmd/server` reads the process environment through `internal/adapters/config`
only. `YIBAN_ENV` is required: an unset or empty value stops startup, so a
deployment cannot silently fall back to development defaults.

The default values and domains live in
`internal/configdata/registry.json`, embedded at build time (`go:embed`).
`GET /api/admin/settings` and `yiban-cli doctor` read that same copy; no
installation path, working directory or image layer holds a registry file. A
bidirectional gate keeps the registry exactly equal to the key literals the
server reads.

Effective values for the writable families resolve in the order database
override, then environment, then registry default: the settings write-back
endpoints and the engine pause switch persist rows in the `settings` table
that shadow the environment, effective without a restart.

The `mail.*` rows are writable through the mail-settings endpoint. Their
six keys do have environment counterparts (`YIBAN_MAIL_*`) and registry
defaults. Only `engine.paused`, the DB-only schedule rows (weekend gate,
default window minutes, sign distribution) and `quota.*` have no
environment counterpart, and they never appear in a run file. The three
schedule keys that also exist as environment keys (`schedule.edge_front_sec`,
`schedule.edge_back_sec`, `schedule.allow_time_pref`) report `source=db`
with the row value when an override row is present.

The account quota counts every live account row (`deleted_at IS NULL`),
including pending and rejected accounts. This is intentional: a phone
already on file must never be re-created as a new account.

The photo upload quota is per user and rolling: at most 50 new digests in
24 hours, counted from `photos.created_at` and including soft-deleted rows.
Re-uploading the same bytes returns the existing photo and consumes no new
quota. The admin event stream accepts one concurrent connection per user and
ten process-wide; a second connection for the same user, or the eleventh
process-wide, answers 429.

A user time preference is read at the next daily plan build (00:10, or the
startup backfill). A value saved after that build applies to the following
business day; the API does not rebuild today's rows on save.

Canonical runtime files:

- bare metal: `/etc/yiban/server.env` (0600 root:root), installed by
  `deploy/baremetal/install.sh`; a key-complete, secret-free template is at
  `/etc/yiban/server.env.example` (0644).
- container: `deploy/container/compose.env` (0600 on the host), loaded with an
  explicit `--env-file` plus the compose `env_file` entry. The repository root
  `.env` belongs to the old Python stack and is never read.

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `YIBAN_ENV` | yes | — | `development`, `test`, `staging` or `production` |
| `YIBAN_HTTP_ADDR` | no | `127.0.0.1:47183` | listen address |
| `YIBAN_EDGE_MODE` | no | `auto` | deployment shape: `auto`, `loopback`, `proxy-tls`, `tunnel`, `vpn` or `plain-http-dev`. A non-loopback listen address refuses startup unless the mode declares a TLS reverse proxy, a tunnel or a VPN in front. `plain-http-dev` is accepted only in `development` and `test`. Loopback addresses pass under any mode. `yiban-cli selfcheck` and `doctor` apply the same rule. |
| `YIBAN_DATABASE_URL` | **yes** in production; otherwise required unless `YIBAN_ALLOW_NO_DB=1` | empty | PostgreSQL 18 DSN. An empty value under `production` stops startup and names the key. The value carries a password: it never appears in logs, errors or the settings page. |
| `YIBAN_ALLOW_NO_DB` | no | `false` | explicit opt-in to start without a database in `development`, `test` and `staging`. `production` rejects a true value: the deployment must give a DSN. |
| `YIBAN_TZ` | no | `Asia/Shanghai` | business time zone |
| `YIBAN_ALLOW_TIME_PREF` | no | `false` | user time-preference master switch; also writable back through the schedule-settings endpoint (the DB row wins when present) |
| `YIBAN_TIME_PREF_COOLDOWN_SEC` | no | `30` | cooldown for switching the time preference, in seconds (0..3600); 0 disables |
| `YIBAN_WINDOW_EDGE_FRONT_SEC` | no | `60` | seconds trimmed from the front of every window (0..300); the `schedule.edge_front_sec` DB row overrides when present |
| `YIBAN_WINDOW_EDGE_BACK_SEC` | no | `60` | the same for the back edge; the `schedule.edge_back_sec` DB row overrides when present |
| `YIBAN_INSECURE_COOKIES` | no | `true` for development and test | use the unprefixed cookie name; production refuses a true value |
| `YIBAN_HASH_PEPPER` | **yes** | — | at least 16 characters; keys the HMAC digests of IP addresses and user agents, and derives the audit chain key. Rotating it breaks verification of the existing audit chain. |
| `YIBAN_CREDENTIAL_KEY` | **yes** | — | base64 of exactly 32 bytes; encrypts stored credentials (and the SMTP `mail.pass` override) with AES-256-GCM. Single key only: rotation is not supported — changing it makes every stored credential and `mail.pass` permanently undecryptable. Multi-kid re-encryption is not implemented. |
| `YIBAN_PHOTO_DIR` | no | `data/photos` | photo blob root; a relative path is resolved against the process working directory |
| `YIBAN_AUDIT_ANCHOR_FILE` | no | empty | path to the append-only out-of-database audit anchor file (0600). Empty disables anchor comparison. When set, `GET /api/admin/audit-status` compares the chain head against the strongest anchor line: deleting a prefix, truncating the anchored tail, clearing the table or re-signing the chain answers `ok=false` with `anchor_status=mismatch`. Write anchors with `yiban-cli audit anchor` (cron suggestion in `deploy/README.md`). Rows appended after the anchor are outside this local check. |
| `YIBAN_PHOTO_CROP_ENABLE` | no | `false` | opt-in random safety crop of user photos before upload: each edge independently loses 0–10%. When false the upload keeps the decoded, orientation-normalized image and the audit detail records 0 for all four crop sides |
| `YIBAN_UI_DIR` | no | empty | frontend build directory containing `index.html`; empty serves the API only |
| `YIBAN_DOCS_DIR` | no | empty | directory holding `CHANGELOG.md`, `USER_AGREEMENT.md` and `PRIVACY_POLICY.md`, served by `/api/changelog`, `/terms` and `/privacy`; empty (or a missing file) falls back to built-in placeholder text, never an error |
| `YIBAN_RESET_MAIL_ENABLE` | no | `false` | Go-side SMTP master switch (legacy name): password reset links, test mail, notification mail and daily digest mail all depend on it. A true value requires `YIBAN_PUBLIC_BASE_URL` and sender credentials; a missing or loopback base URL stops startup with the key name in the error. |
| `YIBAN_PUBLIC_BASE_URL` | no | `http://127.0.0.1:47183` | base of the reset links and an accepted login origin, as an absolute http(s) URL without a trailing slash and without credentials. Set it to the public https origin when TLS terminates in front of the app. See the paragraph below. |
| `YIBAN_MAIL_SMTP_HOST` | no | `smtp.qq.com` | SMTP server host. The certificate is verified against this name. |
| `YIBAN_MAIL_SMTP_PORT` | no | `465` | SMTP port. Port 465 uses implicit TLS; other ports use STARTTLS. |
| `YIBAN_MAIL_USER` | no | empty | AUTH PLAIN account. Required together with the password when SMTP delivery is on. |
| `YIBAN_MAIL_PASS` | no | empty | AUTH PLAIN password or app key. Required together with the user when SMTP delivery is on. It never appears in logs or errors. |
| `YIBAN_MAIL_FROM` | no | empty | envelope and header sender. Empty means `YIBAN_MAIL_USER`. A form like `Name <user@example.com>` is accepted; only the address part is used. |
| `YIBAN_MAIL_TLS_MODE` | no | `auto` | `auto`, `implicit` or `starttls`. No switch disables certificate checks. |
| `YIBAN_WEBHOOK_ENABLE` | no | `false` | webhook push channel master switch; when off, notification webhook ledger rows record `skipped(webhook_not_configured)` |
| `YIBAN_WEBHOOK_TYPE` | no | `serverchan` | `serverchan` (Server酱 Turbo) or `custom` (https only, re-checked against the SSRF allowlist) |
| `YIBAN_WEBHOOK_SECRET` | no | empty | outlet credential: the ServerChan SendKey or the full webhook URL; never logged, audited or echoed in an error |
| `YIBAN_WEBHOOK_COOLDOWN_SEC` | no | `60` | per-topic push throttle window in seconds (0 = no throttle); process-local, cleared on restart. The same window also throttles same-title admin mail per recipient |
| `YIBAN_WEBHOOK_DAILY_MAX` | no | `5` | daily quota for the whole webhook channel per business day (0 = unlimited): mirrors the third-party channel's own daily limit (e.g. Server Chan free tier: 5/day), not per user; set it to your channel's actual limit. Only truly delivered pushes occupy it, tracked in the notification ledger |
| `YIBAN_TURNSTILE_MODE` | no | `auto` | public-registration human verification: `auto` turns it on only when both keys are set, `off` never verifies, `log` verifies and records the outcome but lets the request through, `on` rejects a missing or invalid token with `human_verification_failed` (HTTP 400), and an unreachable siteverify answers HTTP 502. Applies to `POST /api/auth/register` only. |
| `YIBAN_TURNSTILE_SITE_KEY` | no | empty | Cloudflare Turnstile site key, returned by `GET /api/auth/registration` so the register form can render the widget. Must be set together with the secret. |
| `YIBAN_TURNSTILE_SECRET` | no | empty | Cloudflare Turnstile secret used for `/siteverify`; never logged, audited or echoed in an error. Must be set together with the site key. |
| `YIBAN_TURNSTILE_EXPECTED_HOSTNAME` | no | empty | optional binding: when set, the `hostname` in the siteverify answer must equal it (case-insensitive), otherwise the token counts as invalid (`on` answers HTTP 400, not 502). Rejected at startup when set without the secret. |
| `YIBAN_TURNSTILE_EXPECTED_ACTION` | no | empty | optional binding: when set, the `action` in the siteverify answer must equal it exactly (case-sensitive), otherwise the token counts as invalid. The register form pins `action: 'register'`, so set this to `register` when enabling the check; leave empty to skip it. Rejected at startup when set without the secret. |
| `YIBAN_RATE_LIMIT_ENABLE` | no | `true` | inbound rate limiting for login, forgot/reset password, change password, verify and sign. It must stay `true` under `YIBAN_ENV=production`: `false` there is a startup error. development, test and staging may turn it off. |
| `YIBAN_RATE_IP_PER_MIN` | no | `60` | requests per minute per client IP on those routes |
| `YIBAN_RATE_IP_BURST` | no | `20` | burst bucket per client IP |
| `YIBAN_RATE_ACCOUNT_PER_MIN` | no | `10` | requests per minute per account key: normalized email, token digest, user id or account id |
| `YIBAN_RATE_ACCOUNT_BURST` | no | `5` | burst bucket per account key |
| `YIBAN_RATE_CREATE_PER_MIN` | no | `10` | requests per minute per client IP on `POST /api/accounts` only, in a bucket separate from `YIBAN_RATE_IP_*` so account-creation floods neither share nor starve the general inbound gate |
| `YIBAN_RATE_CREATE_BURST` | no | `5` | burst bucket for that account-creation IP gate |
| `YIBAN_RATE_EXPORT_PER_MIN` | no | `6` | requests per minute per client IP on the two export endpoints only (`GET /api/admin/audit/export` and `GET /api/admin/tasks/export`), in a bucket separate from `YIBAN_RATE_IP_*`; exports are capped at 10000 rows and are the heaviest read workload, so the gate is tighter than the general one |
| `YIBAN_RATE_EXPORT_BURST` | no | `2` | burst bucket for that export IP gate |
| `YIBAN_REGISTER_IP_LIMIT` | no | `5` | public-registration requests per client IP in a sliding window (`POST /api/auth/register` only, bucket separate from `YIBAN_RATE_IP_*` and the account-creation gate); the default 5 per 10 minutes carries the legacy production value, and 0 disables the bucket. The source IP uses the trusted-proxy rules (`YIBAN_TRUSTED_PROXIES`): forwarded headers count only from trusted peers |
| `YIBAN_REGISTER_IP_WINDOW_SEC` | no | `600` | sliding window in seconds for `YIBAN_REGISTER_IP_LIMIT` (only meaningful when the limit is above 0) |
| `YIBAN_EMAIL_DOMAIN_REGISTER_LIMIT` | no | `20` | successful registrations per normalized email domain within the window (only successes count; a failed attempt releases its slot); 0 disables. This is the cross-IP backstop that pairs with the per-IP registration bucket: the per-IP bucket stops a single source from flooding, and the domain bucket caps distributed flooding without letting five throwaway addresses lock out a whole shared mail domain |
| `YIBAN_EMAIL_DOMAIN_REGISTER_WINDOW_SEC` | no | `600` | sliding window in seconds for `YIBAN_EMAIL_DOMAIN_REGISTER_LIMIT` (only meaningful when the limit is above 0) |
| `YIBAN_TRUSTED_PROXIES` | no | empty | comma-separated CIDRs of reverse proxies allowed to set `X-Forwarded-For` and `X-Forwarded-Proto`. The proto decides the login origin scheme when TLS terminates outside the app. Empty trusts no header; a bare IP is a single-host prefix. An invalid value stops startup. |
| `YIBAN_METRICS_ALLOWED_CIDRS` | no | `127.0.0.0/8,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,169.254.0.0/16,fc00::/7,fe80::/10` | source networks allowed to scrape `GET /metrics`; unset falls back to the default (loopback, RFC1918, link-local and ULA), while an explicitly empty or whitespace-only value is an empty list that denies all sources. Any other source answers 404 without revealing the endpoint. The source is resolved through the trusted-proxy rules alongside `YIBAN_TRUSTED_PROXIES`: with proxies configured the real client address decides, otherwise the direct peer is used and forwarded headers are ignored. An invalid CIDR stops startup. The primary control is the reverse-proxy/Tunnel denial in `deploy/README.md`; this allowlist is defense in depth because proxied requests arrive from loopback. |
| `YIBAN_KDF_CONCURRENCY` | no | `4` | process-wide cap on concurrent Argon2id hashes (1..64). Each hash costs about 19 MiB, so the cap bounds memory. |
| `YIBAN_TASK_LEASE_SEC` | no | `120` | lease in seconds for a claimed signing task (30..3600). A running row past its lease is returned to pending by the reclaim pass. Keep it well above the slowest provider round trip: it is the only bound that works when a provider ignores context cancellation. |
| `YIBAN_RECLAIM_GRACE_SEC` | no | `60` | delay in seconds before a reclaimed row is claimable again (0..3600, 0 = immediate). It does not "save" the expired holder — the lease table has already returned the row to pending, so that holder's settlement is rejected by the claim-seq fence. The grace turns a concurrent double run into a delayed sequential re-run. |
| `YIBAN_ATTEMPT_BUDGET_SEC` | no | `0` | total deadline in seconds for one attempt (discovery + submit, 0..3600). `0` means derive `0.8 × YIBAN_TASK_LEASE_SEC` (96 s at the default lease); a value above the lease is rejected at startup; at run time the budget is further capped by the remaining lease. An exhausted budget settles as one `transient` attempt with reason `attempt_budget_exceeded`. If preceding stages already consumed the lease, the row is requeued without any platform request and without spending an attempt (reason `wait_lease_spent`). |
| `YIBAN_TASK_SUBMIT_RECONCILE_COOLDOWN_SEC` | no | `60` | cooldown in seconds (0..3600) before an unconfirmed submit may be resent after discovery still shows unsigned. When a claimed row carries `submit_unconfirmed_at`, discovery runs first: `already_done` settles success and clears the marker; unsigned before the cooldown waits with `wait_submit_confirm`; unsigned after it resends once; discovery failure retries under the unknown budget. Terminal rows that keep the marker record `submit_unconfirmed` as their result word. `0` resends immediately. |
| `YIBAN_WORKERS` | no | `4` | execution concurrency (1..64). The same number is the claim batch size, the capacity channel count and the in-batch parallelism. |
| `YIBAN_AVG_ATTEMPT_SEC` | no | `3` | average duration of one account attempt in seconds (1..300); a capacity input. |
| `YIBAN_EGRESS_RATE` | no | `1.0` | target attempts per second **per egress** (0.2..4.0). Each enabled `egresses` row with at least one `account_egress` binding is an independent GCRA bucket; plan capacity uses the sum `egress_rate × usable_egress_count`, while the execution gate enforces this rate on each bucket separately. |

The worker persists `sign_tasks.submit_unconfirmed_at` before any submit
request is sent. A claimed row with the marker reconciles first: discovery
showing `already_done` settles success and clears the marker; unsigned before
`YIBAN_TASK_SUBMIT_RECONCILE_COOLDOWN_SEC` waits with `wait_submit_confirm`;
unsigned after it resends once; discovery failure retries under the unknown
budget. Terminal rows that still carry the marker store `submit_unconfirmed`
as their result word (UI failure guides include it) and lease reclaim, startup
recovery and manual re-arm keep the marker. Plan builds (`schedule.plan_build`)
and startup recovery (`task.startup_reclaim`) append audit rows in the same
transaction.

When human verification is active (`log` or `on`), the Content-Security-Policy
also allows `https://challenges.cloudflare.com` for scripts, frames and
connections; with `off` the policy is byte-for-byte the previous one.

For the CLI commands, the database connection string is preferably supplied through
the `YIBAN_DATABASE_URL` environment variable (environment first). `--dsn` is kept
only for compatibility: using it prints a warning to stderr because the value
(including the password) can leak into the process list and shell history; when
both are given the explicit `--dsn` still wins.

Three registry keys are CLI-scoped and never belong in a run file:
`YIBAN_BACKUP_PASSPHRASE` (GPG passphrase for `yiban-cli backup` and
`restore`; `--passphrase-file` wins), `YIBAN_LEGACY_ACCOUNTS_KEY` (64-hex
old-line account key for `migrate-legacy`, read from the environment only,
never argv) and `YIBAN_TEST_DATABASE_URL` (DSN for the PostgreSQL test suite
and `cmd/bench`; when it is unset those tests skip and print a warning).

Production always uses `__Host-yiban_session` with `Secure`. A true
`YIBAN_INSECURE_COOKIES` under `YIBAN_ENV=production` is a startup error.

An inbound rate limit answers 429 with `Retry-After` in seconds. The per-IP
check runs before session lookup; the per-account check runs before the
password hash. Other 429 answers (time-preference cooldown, capacity) may omit
`Retry-After`. The reset flow checks the one-time token before hashing the new
password. `YIBAN_RATE_LIMIT_ENABLE=false` is rejected at startup under
`YIBAN_ENV=production`: the router treats a nil guard as unlimited, so a
mis-set switch would silently remove all inbound throttling. Non-production
environments may still turn it off.

The admin event stream (`GET /api/admin/events`) has a process-wide cap of 10
concurrent streams. The 11th connection gets 429 `rate_limited` with
`Retry-After`; a slot is released as soon as any stream ends.

Daily capacity is
`sign window × min(workers / (avg_attempt + poll_interval), egress_rate × usable_egress_count) × util`,
with `util = 0.8`. The worker waits two seconds after each batch, even when
the batch is full. Set `YIBAN_AVG_ATTEMPT_SEC` to the execution time alone.
The startup log retains this raw value in `duration_ms`. The estimate uses
the average as a proxy for batch execution time. Slow tasks can extend
the batch and retries consume additional attempts.

Every enabled `egresses` row that has at least one
`account_egress` binding is an independent GCRA bucket, so the aggregate egress
throughput is the sum of their per-egress rates; with zero usable rows the count
is treated as one and the formula is byte-for-byte the previous single-egress
one. A newly inserted row contributes nothing until an account is bound to it
(bindings are sticky and created on first use), so capacity grows only after
bindings exist instead of over-committing a fresh row. The count is read on
every preview and plan build, so assigning, binding or disabling rows takes
effect on the next build without a restart. A lightly bound row still counts at
the full per-egress rate; that residual optimism is an accepted boundary while
the multi-egress feature stays suspended. The default window is 06:30–07:50
(80 minutes = 4,800 seconds),
not 24 hours: attempts can only run inside it. The default edge buffers give
back 60 seconds at each end, so capacity is computed over the effective
4,680 seconds. A window override stored in the DB changes the effective
capacity for that plan; the startup report always uses the default parameters
and the single-egress rate (it runs before the database is open).
The default estimated capacity is 2,995 attempts per window.
With one usable egress, the rate limit becomes binding above
`egress_rate × (avg_attempt + poll_interval)` workers.
At the defaults this threshold is five workers.

| `YIBAN_WORKERS` | `YIBAN_EGRESS_RATE` | `YIBAN_AVG_ATTEMPT_SEC` | attempts per default window |
| --- | --- | --- | --- |
| 4 (default) | 1.0 | 3 | 2,995 |
| 5 | 1.0 | 3 | 3,744 |
| 6 | 1.0 | 3 | 3,744 |

A plan build does not refuse a capacity shortfall. When the demand exceeds
what the window can carry at the configured concurrency, average duration and
aggregate egress rate, the build degrades: it persists only the rows that fit
and the request succeeds. The response and the preview keep the true numbers
(`demand`, `capacity`, `shortfall`), and the shortfall publishes
`capacity.changed` plus an administrator `capacity_rejected` notification
that names the gap and, when raising concurrency within the 64-channel cap
fits the demand, the suggested `YIBAN_WORKERS` count. Rows written by an
earlier build are not deleted; a rebuild only inserts what is missing. The
409 `capacity_shortfall` code stays in the error enum for wire compatibility
but is no longer returned.

## SMTP delivery (reset, test and notification mail)

`YIBAN_RESET_MAIL_ENABLE` is the Go-side SMTP master switch; the name is
historical. Password reset links, admin test mail, notification mail and the
daily digest all depend on it. When false, none are delivered and notification
ledger rows record `skipped(smtp_not_configured)`.

The Go server does not read `YIBAN_MAIL_ENABLE`: that key belongs to the old
Python notification line. The two switches are independent, so an old
deployment that only set `YIBAN_MAIL_ENABLE` keeps starting after an upgrade.

A true `YIBAN_RESET_MAIL_ENABLE` requires three things at startup: a
non-empty SMTP host (the default supplies one), a user with a password, and an
explicit `YIBAN_PUBLIC_BASE_URL` that is
not loopback or unspecified. A missing value means the default
`http://127.0.0.1:47183`, which makes every link point back to the recipient's
own machine. Startup therefore fails and names the key and the current value.
Private addresses such as `http://192.168.1.10:47183` pass: they work for
users on the same network.

The transport environment keys are only defaults. The same six values are
editable at runtime through `GET/PUT /api/admin/mail-settings`: host, port,
TLS mode,
sender, user and password become `mail.*` rows in the settings table that
override the environment on the next send, without a restart. The password
is sealed with the deployment credential key (AES-256-GCM) before it is
stored; reads return real values for host, port and TLS mode, `set` plus a
mask for sender and user, and only `set` for the password — never the
value, a mask of it or the ciphertext. Every change requires the current
password. Deleting a row falls back to the environment value, then to the
registry default.

Recipient addresses: registration is looser than delivery. Within ASCII,
delivery guarantees acceptance when the domain contains hostname characters
only (letters, digits, dot, hyphen). A separator such as `>`, `,` or `;` in
the domain would leave the angle brackets, so `addrSpecSafe` refuses it. That
guard prevents envelope injection and must stay. The server sends no SMTPUTF8.
Delivery refuses such an address locally with kind `config`, `retryable=false`
and `reason=unsupported_address`. The same reason covers a registered address
with a non-ASCII character or with a control character below 0x20 or equal to
0x7F. The request still answers 204; the refusal appears in the delivery log
only.

The retry loop claims due ledger rows instead of reading them: each claim
writes a 15-minute `claimed_until` lease, and `FOR UPDATE SKIP LOCKED`
splits due rows between instances, so two instances do not share a row while
their clocks stay far below the lease. A row whose terminal ledger write is
lost in a crash becomes visible again at most one lease later, so delivery
stays at-least-once. If the send succeeded but the process died before
`MarkSent`, the row is sent again: the unique keys stop one event from
enqueuing twice, not the same row from being delivered twice. Two transient
reads between claim and send (recipient status, webhook daily budget) release
the claim on error, so the row is retried on the next round instead of
waiting out the lease. The release carries no claim token: if an owner stalls
for longer than the lease and a new owner re-claims, the stale owner's release
can clear the new lease. That only widens the at-least-once window; it does
not lose a row.
