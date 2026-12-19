# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/), and the project adheres to
[Semantic Versioning](https://semver.org/).

## [Unreleased]
### Changed
- **Download links need your API key.** The links `Download` and `Archive`
  follow (the file and its documents) are now URLs on the API, no longer signed
  storage URLs. They are fetched with the client's `X-API-Key`, only when the
  link's origin equals the base URL's origin; a link to another host, or a
  redirect to one, never gets the key, and neither does a later hop once a redirect has left the API's origin. A refused link is an `*Error` whose
  `Code` is `LINK_WRONG_CALLER`, `LINK_NOT_CHARGED`, `LINK_NOT_FOUND` or
  `LINK_EXPIRED`. Links expire after 10 minutes. Patch release.
- **Breaking: coordinate rows are flat.** `Dataset.Coordinates` follows the
  API's new row: each `CoordinateRow` is the free sample's row for your tier
  plus the record's `ID`. `Latitude` and `Longitude` are `*float64` (were
  decimal strings; nil for a record with no position), `GeoType` is the served
  geometry's type (`"POINT"`) and `Geometry` is a GeoJSON Point (was
  `Location`). The dataset's own columns are in `Columns` (was the `Metadata`
  bag), `Keys` lists every key in the API's column order and `Value(key)` reads
  any of them. A row marshals back to the same flat JSON object. Decimal text
  for latitude and longitude, which older servers sent, still reads as a
  number. Needs an API that serves flat rows; pre-1.0, so this is a minor
  release.
- The API-key add-on refusal `ADDON_REQUIRED` (403) is recognised by its code: the add-on is read from `details.addon` (`api_access` reads as `api-access`) and the message is ignored. The message match stays only as a fallback for older servers and goes when the server always sends the code.
- The Advanced refusal is recognised by the error envelope's `code`
  (`ADVANCED_REQUIRED`, or the old `HIGH_VALUE_DATA_REQUIRED` in `code` or
  `legacyCode`), not by message prose: it is `ErrAddonRequired` with
  `Addon == AddonAdvanced` (`"advanced"`). The old slug `high-value-data` is no
  longer reported (a message that names it reads as `advanced`). The message
  match stays only for the API-key guards' add-on 403, which carries no string
  code.
- `Dataset.Download` writes the build's documents the link route names beside
  the file: `<path>.columns.json` and `<path>.notices/<name>`, fetched like the
  file, without `X-API-Key`. A notice whose name is not a plain file name is
  skipped; a document that cannot be fetched fails the call. `Archive` writes
  the zip only, which holds them.
- `Download` and `Archive` fetch files through the link route,
  `POST /v1/dataset/{table}/exports`: `Download` asks for the current month's
  file (`bundle: "file"`), `Archive` for one month's zip (`month`,
  `bundle: "zip"`). A 200 names a 10-minute signed link, fetched with a new
  `http.Client` and a request that carries no `X-API-Key`. A 202 means the file
  is being prepared: the SDK waits `retryAfterSeconds` (at least 1 second, 5
  when absent) and asks again, for at most 30 minutes, then returns a
  `KindServer` error with `Code == "FILE_PREPARING"` and `Details["build"]`.
  Cancelling `ctx` also ends the wait.
- A 404 or 405 from the link route (a server without it) falls back, on that
  call only, to the old route (`GET .../files/{format}` or
  `GET .../archives/{month}/{format}`) with today's behaviour and retries. 402,
  403 and 5xx answers from the link route are returned, never a fallback.
- An error while fetching the signed link has the kind of its status and a
  message that does not repeat the storage host's body.
- A refused connection, a timeout or an unreadable link on the signed fetch
  returns a `KindConnection` error that names the scheme, host and path and
  never the link's query (its signature); Go's `*url.Error` text, which quotes
  the whole URL, is not passed on. The query of any other URL the error quotes
  (a redirect from the storage host to a second signed link, quoted by a
  custom RoundTripper) is removed too.
- `Sample` and `ToGeoJSON` are unchanged.
- Tier words: the coordinate row doc says "Advanced columns" instead of naming
  high-value fields, and names no plan.
- `docs/errors.md` lists `FILE_PREPARING`, `FILE_BUILD_FAILED` and
  `FILE_TOO_LARGE`.
- The staging base URL is now `https://api.topolab.dev` (was
  `https://api-staging.topolab.nl`). `WithEnvironment("staging")` resolves to it.

### Fixed
- `Geometry.Point()` reported `0, 0, true` for a Point whose coordinates are
  `[null, null]`; it now reports `ok == false`.

## [0.2.1]

### Changed
- 429 handling follows the engine's `RATE_LIMIT_EXCEEDED` and
  `USAGE_QUOTA_EXCEEDED` codes. The wait is read from the `Retry-After` header,
  then `details.retryAfter`, then the older top-level `retryAfter`; before, the
  header came last and `details` was not read. `Error.RetryAfter` and the retry
  delay use the same rule.
- `Retry-After` is also read as an HTTP date (RFC 9110). Negative or
  unparseable values are ignored.
- `docs/errors.md` lists both 429 codes and their `Details`.
- `docs/errors.md` names the chat API's stream error codes in upper-snake case
  (`AI_BUSY`, `AI_INTERRUPTED`, `AI_CANCELLED`), matching the engine, which
  renamed every chat error code from lower-snake.

## [0.2.0]

### Changed
- **`Error` exposes `Code` and `Details`.** The engine's error envelope now
  carries a string `code` when the error has its own (upper-snake, such as
  `SPENDING_LIMIT_EXCEEDED`), and otherwise the numeric HTTP status, so `code` no
  longer always equals the status.
  - `Error.Code` is the new `Code` type: the named code, or the numeric status in
    decimal (`"403"`), falling back to the HTTP status when the body has no
    usable code. `Code.Int()` and `Code.IsNumeric()` tell the two apart.
  - `Error.Details` is the envelope's allow-listed `details` as
    `map[string]any`, or nil.
  - `Error.StatusCode` stays the HTTP status, and `Kind` is still chosen from it:
    a 403 with `SPENDING_LIMIT_EXCEEDED` is `ErrAccessDenied`.
  - `Error()` includes a named code after the status:
    `topolab: access_denied (403 SPENDING_LIMIT_EXCEEDED): …`. Messages for
    errors without a named code are unchanged.
  - `docs/errors.md` lists the known string codes and what they mean.

### Added
- `Client.Datasets.Owned` and `Client.Datasets.IterOwned` — page the datasets the
  organization licences (`GET /v1/dataset/owned`). `IterOwned` is a Go 1.23
  range-over-func that pages by offset until the reported total is reached and
  stops on a short page. Entries carry absolute links, with `{format}`
  placeholders, and nullable `RecordCount` / `LatestArchiveMonth` /
  `Links.LatestArchive` as pointers.
- `Dataset.Archives` — list monthly archives, newest first (bare JSON array).
- `Dataset.Archive` — stream one monthly archive to disk, addressed by `latest`,
  `YYYY-MM` or `YYYY-MM-DD`. Months are validated as real calendar values
  client-side (leap years included), so an impossible month never costs a round
  trip or a credit.
- `Dataset.Coordinates` — coordinate rows with their attribute bag. The response
  body is a bare array and the paging facts arrive in the `X-Total-Count`,
  `X-Returned-Count` and `X-Offset` headers, which `CoordinatePage` carries;
  missing or unparseable headers fall back rather than erroring. `Latitude` and
  `Longitude` stay strings, as the API sends them.
- `Client.SQL` — read-only SQL across the datasets the organization licences
  (`POST /v1/sql/query`), requiring the Enterprise `sql-access` entitlement.
- `ErrQueryTimeout` / `KindQueryTimeout` for HTTP 408 (a query that outran the
  server statement timeout).
- Types: `OwnedDatasets`, `OwnedDataset`, `OwnedLinks`, `Archive`,
  `CoordinatePage`, `CoordinateRow`, `SQLResult`, `OwnedOptions`,
  `IterOwnedOptions`, `CoordinatesOptions`, `SQLOptions`.

### Fixed
- Add-on detection: the 403 message capture was `\w+`, which stops at a hyphen
  and so matched none of the hyphenated add-on slugs — every add-on 403 degraded
  to a plain access-denied error. Both message shapes now normalise to the slug
  (`api-access`, `archived-data`).
- Error envelope: the engine returns `{code, message, path, method, time,
  requestId}` and has no `statusCode` field. Mapping branches on the HTTP status,
  and `Error.RequestID` falls back to the body's `requestId` when the
  `X-Request-Id` header is absent.

## [0.1.0]

Initial release — the read-only v1 surface shared by the Topolab SDKs.

### Added
- `Client` with functional options (`WithAPIKey`, `WithBaseURL`,
  `WithEnvironment`, `WithTimeout`, `WithMaxRetries`, `WithHTTPClient`,
  `WithUserAgent`) and `TOPOLAB_API_KEY` / `TOPOLAB_BASE_URL` / `TOPOLAB_ENV`
  environment resolution (production default, staging switch).
- `Client.Datasets.List` catalog listing.
- `Dataset` handle: `Metadata`, `Sample`, `ToGeoJSON`, `Download` (atomic
  streaming), `Items`, `IterItems` (Go 1.23 range-over-func), and `ItemsAll`
  (concurrent paging).
- Zero-dependency GeoJSON types (`Feature`, `FeatureCollection`, `Geometry`
  with a `Point()` helper).
- Typed errors: a single `*Error` with a `Kind` and `errors.Is` sentinels;
  `X-API-Key` auth; retry/backoff for 429/5xx/network.
- SSRF base-URL validation (https-only, no userinfo, loopback http allowed).

[0.2.1]: https://github.com/topolab-bv/topolab-go/releases/tag/v0.2.1
[0.2.0]: https://github.com/topolab-bv/topolab-go/releases/tag/v0.2.0
[0.1.0]: https://github.com/topolab-bv/topolab-go/releases/tag/v0.1.0
