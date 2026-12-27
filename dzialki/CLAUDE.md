# dzialki

MCP server (Go, no CGO) that answers questions about land parcels in three counties (1418 piaseczyński,
1421 pruszkowski, 1405 grodziski) from a local SQLite file, and remembers zoning (MPZP) findings and
finished analyses. Tool names, arguments and answers are in Polish.

**This repository is public.** Never commit parcel data, analyses, offer addresses or secrets. `*.db` is in
`.gitignore` and `.dockerignore`; tests use only the invented data of `internal/atrapa`.

**Never store** land register (KW) numbers or the seller/buyer fields of price records. `internal/kw` redacts
KW numbers from everything written through the tools; the price import never reads the personal fields.

## Request path

```
claude.ai → Cloudflare Access (Managed OAuth) → tunnel → nginx (dzialki-mcp.mjasion.dev, /mcp only) → dzialki:8000
```

The server has **no authentication**: Cloudflare Access is the only gate. nginx (`nginx/web_dzialki.conf`) exposes
only `/mcp` and rejects requests without `Cf-Access-Jwt-Assertion`. That checks presence, not the signature, so
someone inside the home network could forge it. The container publishes no ports. `/health` is for Docker only.

`dzialki.mjasion.dev` (without `-mcp`) is a different thing: a Cloudflare Pages site from another repository.

## Data

| Source | Service | Notes |
|---|---|---|
| EGiB parcels, buildings | WFS `…/EGIB/WFS/UslugaZbiorcza` | 1000 objects per page; empty and full tiles report `numberMatched="unknown"` |
| Transaction prices (RCN) | WFS `…/wss/service/rcn` | counts more records than it delivers; queries need a BBOX or rows vanish silently; 1405 gives areas in hectares |
| BDOT10k | one zip per county | roads, forest, power lines of medium voltage and up, restricted areas; no low voltage |

Geometry is stored in EPSG:2180, so units are metres. TLS verification is never disabled.

Two files in `/data` (volume `dzialki-data`):

- `mapy.db`: rebuilt from the sources by each import.
- `ustalenia.db`: our findings, append-only. **Cannot be downloaded again**; back it up with `kopia`.

"Brak w bazie" never means "nie istnieje": every answer carries its sources, dates and known gaps. Keep it that way.

## Commands

```bash
dzialki serve              # default; :8000
dzialki import             # new mapy.db; -force accepts a drop of more than 10%, -rownolegle N sets parallelism
dzialki kopia [file]       # consistent copy of ustalenia.db, by default in /data/kopie; `-` writes it to stdout
dzialki zdrowie            # used by HEALTHCHECK
```

On the device the import is run by hand: `balena exec <container> dzialki import`. It writes to a temporary file,
compares the counts with the services and only then replaces `mapy.db`. The running server picks the new file up by
itself; a failed import leaves the old one in use. The data directory is `DATA_DIR`, `/data` by default.

## Code

`internal/geo` geometry · `wfs` client and GML · `bdot` GeoPackage reader · `mapy` import, price derivation, queries ·
`ustalenia` findings · `kw` redaction · `serwer` MCP tools and HTTP · `atrapa` fake Geoportal for tests

```bash
go vet ./... && go test -race ./...
```

Price per m² is given only when it can be derived without guessing (known area unit, a single property, not a
sale of a share); otherwise the record carries a reason instead (`internal/mapy/ceny.go`). A price that is known but
uncertain keeps a note: the register does not state the share, or the price is that of the whole transaction while
the service hides some records of that county. The report leaves those out of the median and counts them separately.
Amounts with a misplaced decimal point (a part dearer than the whole) are ignored, and premises below 500 zł/m² get no
price, because they are parking spaces registered with the area of the whole hall.

Changing the tables means raising `SchemaVersion` (`internal/mapy/schema.go`): the server refuses a `mapy.db` of
another version until `dzialki import` is run again. `ustalenia.db` has no such escape, so it must be migrated.

## Cloudflare setup (not in this repo)

Steps 1 and 2 are done (December 2026); they are listed so the setup can be rebuilt.

1. Zero Trust → Access → self-hosted application "Dzialki MCP" for `dzialki-mcp.mjasion.dev`, with the reusable
   policy "Ownerzy" and **Managed OAuth** on: dynamic client registration, localhost and loopback clients (Claude
   Code), allowed redirect URIs `https://claude.ai/api/mcp/auth_callback` and the same path on `claude.com`,
   access token 15 minutes, grant session 14 days.
2. Tunnel → public hostname `dzialki-mcp.mjasion.dev` → `http://nginx:80`, plus its proxied CNAME. Always after
   step 1, so the hostname is never public without a login.
3. claude.ai → Settings → Connectors → Add custom connector → `https://dzialki-mcp.mjasion.dev/mcp`.
