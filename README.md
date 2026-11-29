# LLM Gateway

An OpenAI-compatible gateway for LLM providers, written in Go. A client sends OpenAI chat requests to the gateway. The gateway checks the client's API key, sends the request to OpenAI or Anthropic, streams the answer back and writes one usage row to Postgres.

A client that works with the OpenAI API works with the gateway. The only change is the base URL and the key.

## Features

- **One API for two providers.** A model name that starts with `claude-` goes to Anthropic. All other models go to the OpenAI-compatible upstream. The Anthropic adapter translates the request, the response and the stream events, so the client sees only the OpenAI format.
- **Streaming without leaks.** When a client disconnects, the gateway cancels the provider request. An idle timer cancels a provider that sends nothing for 60 seconds.
- **Gateway API keys.** Clients use `gw_` keys, not provider keys. Postgres keeps only a SHA-256 hash and a short prefix of each key. The key check reads a map in memory, so it does not wait for Postgres.
- **A usage log.** Each chat request writes one row with the key, model, provider, status, outcome, duration and token counts. A background writer saves the rows in batches with `COPY`, so no request waits for Postgres.
- **Graceful shutdown.** On SIGINT or SIGTERM, the gateway finishes open requests, saves the buffered usage rows, and then closes the database pool.
- **A Grafana dashboard.** Grafana reads the usage log through a read-only database role.
- **A mock provider.** The mock speaks the OpenAI and Anthropic formats, with flags for latency, stream speed and errors.
- **A k6 load test** with smoke, mock and real scenarios.

## How a request flows

```
client ──► auth middleware ──► chat handler ──► router ──► OpenAI adapter ──► OpenAI
           (key map in memory)      │                  └─► Anthropic adapter ─► Anthropic
                                    │
                                    └─► usage writer (channel) ──► Postgres (COPY, in batches)

key cache ◄── refresh every 30 s ── Postgres
```

## Requirements

- Go 1.27 or later
- Docker with Compose, for Postgres and Grafana
- k6, for the load test only

## Setup

### 1. Create the `.env` file

Create a `.env` file at the repository root. Git ignores this file. Set these variables:

| Variable | Used by | Value |
| --- | --- | --- |
| `POSTGRES_PASSWORD` | Compose | The password of the `gateway` database user |
| `DATABASE_URL` | gateway, gatewayctl | `postgres://gateway:<POSTGRES_PASSWORD>@127.0.0.1:5433/gateway` |
| `OPENAI_API_KEY` | gateway | Your OpenAI key. With the mock, any value works. |
| `ANTHROPIC_API_KEY` | gateway | Your Anthropic key. With the mock, any value works. |
| `GRAFANA_ADMIN_PASSWORD` | Compose | The Grafana admin password, used on the first start only |
| `GRAFANA_DB_PASSWORD` | Compose | The password of the `grafana_reader` database role |
| `LOAD_TEST_KEY` | k6 | A `gw_` key from `gatewayctl create-key` |

Load the file into your shell before each command below. This keeps the keys out of the shell history:

```sh
set -a; source .env; set +a
```

### 2. Start Postgres and Grafana

```sh
docker compose up -d
```

Postgres listens on `127.0.0.1:5433`. Grafana listens on `127.0.0.1:3001`.

### 3. Create the tables

```sh
go run ./cmd/gatewayctl migrate
```

The migration also creates the `grafana_reader` role without a password. Set its password to the value of `GRAFANA_DB_PASSWORD`:

```sh
docker compose exec postgres psql -U gateway -d gateway
gateway=# \password grafana_reader
```

### 4. Create a gateway key

```sh
go run ./cmd/gatewayctl create-key my-laptop
```

The command shows the key once. Copy it now, for example into `LOAD_TEST_KEY` in `.env`.

### 5. Start the gateway

With the mock provider, in two terminals:

```sh
go run ./cmd/mock -latency 300ms -tokens 20 -token-delay 50ms
```

```sh
go run ./cmd/gateway
```

`config.yaml` sends OpenAI requests to the mock on `localhost:9090`. Anthropic requests still go to `api.anthropic.com`. To send them to the mock too, add `anthropic_url: "http://localhost:9090"` to `config.yaml`.

With the real OpenAI API:

```sh
GATEWAY_UPSTREAM_URL=https://api.openai.com go run ./cmd/gateway
```

### 6. Send a request

```sh
curl -N http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $LOAD_TEST_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model": "claude-opus-5-5", "stream": true, "messages": [{"role": "user", "content": "Say hello"}]}'
```

## Configuration

The gateway reads `config.yaml`. Use `-config <path>` for a different file. Environment variables override some settings.

| Setting | Environment variable | Default |
| --- | --- | --- |
| `listen_addr` | `GATEWAY_LISTEN_ADDR` | `:8080` |
| `upstream_url` | `GATEWAY_UPSTREAM_URL` | none, required |
| `anthropic_url` | none | `https://api.anthropic.com` |
| `idle_timeout` | `GATEWAY_IDLE_TIMEOUT` | `60s` |
| `models` | none | The list that `GET /v1/models` returns |

The provider keys and the database URL come only from the environment: `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` and `DATABASE_URL`. The gateway does not start if one of them is missing.

## Endpoints

| Endpoint | Key required | Description |
| --- | --- | --- |
| `GET /health` | no | Returns `ok` |
| `GET /v1/models` | yes | The models from `config.yaml` |
| `POST /v1/chat/completions` | yes | Chat completions, streamed or not streamed |

A pprof server listens on `localhost:6060` only.

## Managing keys

```sh
go run ./cmd/gatewayctl create-key <name>
go run ./cmd/gatewayctl list-keys
go run ./cmd/gatewayctl revoke-key <id>
```

`list-keys` shows the prefix of each key, never the full key. The gateway loads the keys again every 30 seconds, so a revoked key stops working within 30 seconds.

## The usage log

Each chat request writes one row to `usage_logs`. The `outcome` column has one of these values:

| Outcome | Meaning |
| --- | --- |
| `ok` | The provider answered and the gateway sent the whole answer. |
| `client_canceled` | The client disconnected before the end. The status is 499 if the gateway had sent nothing. |
| `idle_timeout` | The provider sent nothing for the idle timeout. |
| `upstream_error` | The provider failed or returned an error status. |
| `bad_request` | The request body was not valid, or the provider returned 400. |

The token columns are empty when the provider did not send the counts.

## Grafana

Open <http://127.0.0.1:3001> and log in as `admin`. Grafana loads the data source and the dashboard from `grafana/provisioning`. The dashboard has four panels:

- Requests per minute, by outcome
- Latency p50 and p95, by provider
- Tokens per minute, by model
- Usage per key

The `grafana_reader` role can read `usage_logs` and only the `id` and `name` columns of `api_keys`. It cannot read the key hashes.

## Load test

```sh
k6 run --summary-mode=full scripts/k6/chat.js
```

| `SCENARIO` | Load | Use |
| --- | --- | --- |
| `smoke` (default) | 5 requests | Checks the path |
| `mock` | Up to 50 requests per second for 2.5 minutes | High load on the mock. It accepts only models that start with `mock-`. |
| `real` | 20 requests, 2 at a time | Real providers, with a fixed cost |

Other settings: `MODELS` (comma-separated, used in turn), `GATEWAY_URL` and `STREAM=false`.

Example:

```sh
SCENARIO=mock MODELS=mock-model k6 run --summary-mode=full scripts/k6/chat.js
```

Do not use `--http-debug=full`. It prints the `Authorization` header with the key.

## Tests

```sh
go test ./...
```

## Project layout

```
cmd/gateway      the gateway server
cmd/gatewayctl   the admin CLI: migrations and keys
cmd/mock         the mock provider
internal/apikey  key generation, the Postgres store and the cache in memory
internal/config  config.yaml and environment overrides
internal/db      the connection pool and the goose migrations
internal/openai  OpenAI request and response types
internal/provider        the provider interface and the router
internal/provider/openai     the OpenAI adapter
internal/provider/anthropic  the Anthropic adapter and its translation
internal/sse     the server-sent events reader
internal/usage   the usage record and the batch writer
grafana/         the Grafana provisioning files
scripts/k6       the load test
```

## Known limits

- Errors from Anthropic pass through in Anthropic's format.
- Tools are not supported.
- When the usage buffer is full, the gateway drops records. The log shows the count.
- The usage writer does not retry a failed batch.
- Shutdown cuts a stream that is longer than 25 seconds.
- Only the CLI can manage keys. There is no admin API.
