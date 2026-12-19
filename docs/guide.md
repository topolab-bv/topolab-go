# Guide

All calls take a `context.Context` for cancellation and deadlines.

## Pull what you own

This is the loop the SDK exists for: list the datasets your organization
licences, then pull each one's newest monthly archive. No hard-coded slugs.

```go
for d, err := range tl.Datasets.IterOwned(ctx, nil) {
    if err != nil {
        return err
    }
    if d.LatestArchiveMonth == nil {
        continue // nothing inside this plan's retention window
    }
    if err := tl.Dataset(d.Table).Archive(ctx, "archives/"+d.Table+".zip", "latest", "geojson"); err != nil {
        return err
    }
}
```

`Owned` is authoritative: it is filtered by the same licence check the download
routes enforce, so everything it returns is downloadable. Each entry also carries
absolute `Links` (`Current`, `Archives`, `LatestArchive`), so an integration can
follow URLs instead of building paths. `Current` and `LatestArchive` contain a
literal `{format}` placeholder; `LatestArchive`, `LatestArchiveMonth` and
`RecordCount` are pointers because the API returns `null` for them.

`IterOwned` pages by offset until the reported total is reached, and stops on a
short page. One page at a time is also available:

```go
page, _ := tl.Datasets.Owned(ctx, &topolab.OwnedOptions{Limit: 200, Offset: 0})
fmt.Println(page.Total) // every licensed dataset, not the size of this page
```

`Limit` is 1–200 (server default 50) and `Offset` must not be negative; both are
checked before the request leaves the process.

### Archives

```go
archives, _ := ds.Archives(ctx)          // newest month first
fmt.Println(archives[0].Month)           // "2026-07"
fmt.Println(archives[0].Formats)         // [csv geojson json kml shp]

_ = ds.Archive(ctx, "ds-latest.zip", "latest", "geojson")
_ = ds.Archive(ctx, "ds-2026-07.zip", "2026-07", "csv")
_ = ds.Archive(ctx, "ds-2026-07.zip", "2026-07-15", "csv") // the month containing that date
```

`month` accepts three forms:

| Value | Meaning |
|---|---|
| `latest` (case-insensitive; also `""`) | newest archive inside your retention window |
| `YYYY-MM` | that month |
| `YYYY-MM-DD` | the month containing that date |

The month is validated as a **real calendar value** before the request is sent,
so `2026-13`, `2026-07-99` and `2026-02-29` fail locally with `ErrValidation`
(`2024-02-29` is a leap day and passes), saving a round trip and a credit.

Server-side the same rule applies: a malformed or impossible month is a **400**
(`ErrValidation`), while a well-formed month with **no archive available** is a
**404** (`ErrNotFound`). Months outside your retention window and months that
have not started both return 404 and are deliberately indistinguishable, so the
response never reveals an archive you cannot access.

Retention: Team plans see a trailing 12 months; Enterprise and full-history
add-ons see everything. `Archives` already reflects your window, so it never
lists a month that would 404. Listing archives is free; downloading one consumes
credits and needs the `archived-data` add-on.

### Coordinates as flat rows

`Coordinates` returns one flat row per record, ordered by id. The API answers
with a bare JSON array and reports paging in the `X-Total-Count`,
`X-Returned-Count` and `X-Offset` headers, which the SDK folds into the returned
page:

```go
page, _ := ds.Coordinates(ctx, &topolab.CoordinatesOptions{Limit: 1000, Offset: 0})
fmt.Println(page.Returned, "of", page.Total)

row := page.Rows[0]
if row.Latitude != nil {
    fmt.Println(*row.Latitude, *row.Longitude) // WGS 84 numbers
}
_ = row.GeoType          // "POINT"
_ = row.Columns["city"]  // the dataset's own columns
for _, key := range row.Keys {
    v, _ := row.Value(key) // every key, in the API's column order
    fmt.Println(key, v)
}
```

Each row is the free sample's row for your tier plus the record's `id`. The keys
every row carries are typed fields (`ID`, `Latitude`, `Longitude`, `GeoType`,
`Geometry`); the dataset's own columns are in `Columns` and vary per dataset and
tier. The dataset detail (`GET /v1/dataset/{table}`) describes them in its
`columns` list. An empty value is `nil` and a list (`tags`, `category_path`) is
a `[]any`. `Latitude` and `Longitude` are `nil` for a record with no position.
The advanced columns (such as `phone`, `email`, `website`, `hours`, `services`)
appear only if your organization has Advanced columns for the
dataset.

Missing or unparseable headers are not an error: `Total`/`Returned` fall back to
the number of rows decoded and `Offset` to `0`. `Limit` is 1-50000 (omit it to
take the whole dataset in one response, capped at 50000 rows).

### SQL (Enterprise)

```go
res, err := tl.SQL(ctx, "SELECT city, count(*) AS n FROM nl_domino_poi GROUP BY 1", &topolab.SQLOptions{MaxRows: 100})
fmt.Println(res.Columns, res.RowCount, res.Truncated, res.ElapsedMs, res.Datasets)
```

`SQL` lives on the client, not on a dataset handle, because a query may span
several datasets. It requires the `sql-access` entitlement, part of the
Enterprise plan and not sold separately; without it the call fails with
`ErrAddonRequired`. Queries are a single read-only `SELECT` (or `WITH`) — no
DDL/DML, no system catalogues — and every relation the planner resolves must be
a dataset you licence. A query that outruns the server statement timeout fails
with `ErrQueryTimeout` (408).

## Browse the catalog

```go
page, err := tl.Datasets.List(ctx, &topolab.ListOptions{Country: "NL", Limit: 10})
for _, d := range page.Data {
    fmt.Println(d.Table, d.Theme)
}
```

## Dataset metadata and samples

```go
ds := tl.Dataset("nl-domino-poi")
meta, _ := ds.Metadata(ctx, "")            // pass a locale ("en"/"nl") or ""
sample, _ := ds.Sample(ctx, "geojson")     // raw bytes; csv/json/geojson/kml
```

## Query features in an area (spatial, paged)

`Items` addresses the collection by slug directly — the OGC `collectionId` **is**
the dataset slug, so there is no metadata round-trip.

```go
fc, _ := ds.Items(ctx, &topolab.ItemsOptions{
    Limit: 100, BBox: []float64{4.7, 52.2, 5.1, 52.5},
})
```

### Stream every feature

`IterItems` returns a Go 1.23 `iter.Seq2[*Feature, error]`, pages sequentially,
and stops on the first error or when you `break`:

```go
for f, err := range ds.IterItems(ctx, &topolab.IterOptions{PageSize: 500}) {
    if err != nil {
        return err
    }
    lon, lat, ok := f.Geometry.Point()
    _ = lon; _ = lat; _ = ok
}
```

### Fetch everything (concurrent)

`ItemsAll` reads the first page (which reports `numberMatched`), then fetches the
remaining pages **concurrently**:

```go
all, _ := ds.ItemsAll(ctx, &topolab.IterOptions{PageSize: 500})              // concurrent
seq, _ := ds.ItemsAll(ctx, &topolab.IterOptions{PageSize: 500, Sequential: true})
capped, _ := ds.ItemsAll(ctx, &topolab.IterOptions{PageSize: 500, TotalLimit: 2000})
```

Bound concurrency with `MaxConcurrency` (default 6).

## Pull a whole dataset (bulk)

```go
fc, _ := ds.ToGeoJSON(ctx)                          // FeatureCollection
_ = ds.Download(ctx, "exports/dominos-nl.geojson", "geojson")
```

`Download` creates the destination directory and streams to a temp file that is
renamed atomically, so an interrupted transfer never leaves a truncated file.

## How `Download` and `Archive` fetch a file

Both ask the link route, `POST /v1/dataset/{table}/exports`, for a download link
to the file: `Download` asks for the current month's file as it is
(`{"format": ..., "bundle": "file"}`), `Archive` for one month's zip
(`{"format": ..., "month": ..., "bundle": "zip"}`). The link is valid for 10
minutes and is fetched with a new `http.Client` (sharing only the RoundTripper
you configured, so proxy and TLS settings still apply) and your API key, because the link is a URL on the API itself. The key is sent
only when the link's origin equals the client's base URL origin; a link to any
other host, or a redirect to one, gets no key, and neither does any later hop once a redirect has left the API's origin. A refused link returns an `*Error`
whose `Code` is `LINK_WRONG_CALLER`, `LINK_NOT_CHARGED` (403), `LINK_NOT_FOUND`
(404) or `LINK_EXPIRED` (410); ask again for a new link.

- **Ready (200):** the file is fetched from the link and written to `path`.
  `Download` also writes the build's documents beside it, fetched the same
  way: `<path>.columns.json` (the columns the file holds, with their tier) and
  each notice as `<path>.notices/<name>` (the licences and attributions the
  data needs). A document that cannot be fetched fails the call. `Archive`
  writes the zip only, which holds the same documents.
- **Preparing (202):** the SDK waits the `retryAfterSeconds` the server names
  (at least 1 second; 5 seconds when it names none) and asks again. Waiting
  costs no credits. After 30 minutes it stops and returns a `KindServer`
  `*topolab.Error` with `Code == "FILE_PREPARING"` and the build id in
  `Details["build"]`; the build keeps going on the server, so a later call
  finds the file ready. Cancelling `ctx` also ends the wait.
- **Failed:** the server answers 503 with `Code == "FILE_BUILD_FAILED"`. It is
  retried like any 503 and then returned as a `KindServer` error.
- **No link route (404 or 405):** a server that does not have the link route
  yet gets today's request instead, `GET .../files/{format}` or
  `GET .../archives/{month}/{format}`, with the same retries as before. This is
  decided on every call; nothing is remembered between calls.
- **Any other error** (402, 403, 5xx, ...) is returned as it was before; it
  never falls back to the old route.

`Sample` and `ToGeoJSON` are unchanged.

## Working with geometry

Geometry coordinates are kept as raw JSON so any geometry type round-trips with no
dependency. For the common Point case:

```go
lon, lat, ok := feature.Geometry.Point()
```

For richer geometry handling, decode `Geometry.Coordinates` yourself or with a
package such as [`paulmach/orb`](https://github.com/paulmach/orb).
