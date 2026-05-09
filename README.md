# Reserved Unit Service (PoC)

Gin + Redis PoC for atomic fund unit reservations with **deduct-on-reserve**, **configurable reservation TTL**, and **automatic inventory rollback** when reservation keys expire (via Redis keyspace notifications).

## Prerequisites

- Go 1.22+
- Redis 6+ with **keyspace notifications** for expiry events:

```bash
redis-cli CONFIG SET notify-keyspace-events Ex
```

Persistent example (`redis.conf`): `notify-keyspace-events Ex`

## Configuration

| Env var                         | Default | Description |
|---------------------------------|---------|-------------|
| `HTTP_ADDR`                     | `:8080` | HTTP listen addr |
| `REDIS_ADDR`                    | `127.0.0.1:6379` | Redis address |
| `REDIS_DB`                      | `0` | Redis logical DB |
| `RESERVE_TTL_SECONDS`           | `60` | TTL (seconds) for `fund:resv:*`, `fund:lock:*`, and `expireAt` in reserve responses (allowed range **1–604800**) |
| `ROLLBACK_TTL_BUFFER_SECONDS`   | `10` | Extra seconds on `fund:rb:*` so rollback metadata outlives the reservation key until keyspace expiry fires (allowed range **1–86400**) |

Effective TTL for `fund:rb:{reservedId}` is **RESERVE_TTL_SECONDS + ROLLBACK_TTL_BUFFER_SECONDS**.

Runtime values are logged at startup and exposed at **`GET /api/v1/config`** (`reserveTTLSeconds`, `rollbackTTLBufferSeconds`, `rollbackKeyTTLSeconds`).

**Runtime override (demo):** `PATCH /api/v1/config` with body `{ "reserveTTLSeconds": 120 }` updates the **in-memory** reserve TTL (same bounds as env). Applies only to **new** reservations after the call; restart restores values from environment variables.

## Quick demo (Docker + Makefile)

Requires Docker with Compose v2.

```bash
make demo
```

Then open **http://localhost:8080/** for the lite demo UI (`GET /` serves `web/demo/index.html`). Redis is exposed on **6379** for inspection.

Useful targets: `make up`, `make down`, `make logs`, `make seed`, `make build`, `make run`, `make help`.

The Redis container starts with `notify-keyspace-events Ex` enabled.

## Run locally (without Docker)

```bash
go run .
```

Health: `GET /health` · Config / TTL: `GET /api/v1/config`, `PATCH /api/v1/config` · Demo UI: `GET /` · Inventory: `GET /api/v1/fund/:fund_code/inventory`

## Precision

Units use **Decimal(18,4)** in the API. Redis stores **scaled integers** (`value × 10_000`) on:

- `fund:inv:{fundCode}` — remaining inventory (string integer)

## Keys

| Key                         | Type   | Purpose |
|-----------------------------|--------|---------|
| `fund:inv:{fundCode}`       | String | Scaled inventory units |
| `fund:resv:{reservedId}`    | Hash   | Reservation metadata + scaled units |
| `fund:lock:{transactionNo}` | String | Idempotency / correlation (TTL = `RESERVE_TTL_SECONDS`), value = `reservedId` |

**Rollback helper (implementation detail):** `fund:rb:{reservedId}` holds `fundCode:scaledUnits` with a slightly longer TTL than the reservation so that when `fund:resv:{reservedId}` expires and Redis emits `expired`, the listener can restore inventory (Redis does not include hash values in expiry notifications).

## Seed inventory (redis-cli)

Replace `GROWTH` and amounts as needed. Values are **scaled integers** (API unit × 10_000).

```bash
# 1_000_000.0000 units available for fund GROWTH
redis-cli SET fund:inv:GROWTH 10000000000
```

Quick verification:

```bash
redis-cli GET fund:inv:GROWTH
```

## API

### Inventory (read-only, demo)

`GET /api/v1/fund/:fund_code/inventory`

Returns remaining inventory as scaled integer and decimal units for the demo page.

### Pending reservations (demo)

`GET /api/v1/fund/pending-reservations?fundCode=` (optional)

Scans Redis `fund:resv:*`, returns open reservations (`reservedId`, `fundCode`, `transactionNo`, `transactionType`, units, `ttlSeconds`) for the transaction panel.

### Key TTLs (read-only, demo)

`GET /api/v1/fund/:fund_code/key-ttls?reservedId=&transactionNo=`

Returns a fixed list of Redis key roles for the demo: always **inventory**, **idempotency lock** rows (repeat `transactionNo` query parameter for distinct lock keys—for example reserve vs confirm), and **reservation** + **rollback** rows (either live keys when `reservedId` is present, or `fund:*:<placeholder>` template rows).

Each row includes **`label`**, **`key`**, **`description`**, **`ttlSeconds`**. TTL semantics: **`-3`** template / not queried, **`-2`** Redis missing, **`-1`** no TTL, **`≥ 0`** seconds remaining.

### Add inventory (demo / seeding)

`POST /api/v1/fund/:fund_code/inventory/add`

```json
{ "unit": 1000000 }
```

Increments `fund:inv:{fundCode}` by the scaled amount (same Decimal(18,4) rules as reserve). Returns updated totals.

### Reserve

`POST /api/v1/fund/:fund_code/reserve`

```json
{
  "transactionNo": "TXN-001",
  "transactionType": "SUBSCRIBE",
  "unit": 10.0
}
```

Response (shape):

```json
{
  "code": 200,
  "message": "success",
  "data": {
    "transactionNo": "TXN-001",
    "transactionType": "SUBSCRIBE",
    "unit": 10,
    "reservedId": "<uuid>",
    "expireAt": "2026-05-09T12:34:56Z"
  }
}
```

Reserve uses a **Lua script** to enforce idempotency (`fund:lock:{transactionNo}`), **DECRBY** inventory, and create the reservation hash, lock, and rollback helper atomically.

### Confirm

`POST /api/v1/fund/confirm`

```json
{
  "reservedId": "<uuid>",
  "transactionNo": "TXN-001"
}
```

Deletes `fund:resv:{reservedId}`, `fund:lock:{transactionNo}`, and `fund:rb:{reservedId}`. Inventory stays reduced.

### Cancel

`POST /api/v1/fund/cancel`

```json
{
  "reservedId": "<uuid>"
}
```

Reads scaled units from the reservation hash, **INCRBY** back to `fund:inv:{fundCode}`, then deletes reservation, lock, and rollback keys.

## Automatic rollback on TTL

A background subscriber listens for `expired` events on `fund:resv:*`. When a reservation expires without confirm/cancel, inventory is restored using `fund:rb:{reservedId}`.
