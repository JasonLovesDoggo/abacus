# Abacus in Rust

A drop-in replacement for the Go server: same routes, responses, environment
variables, Redis data and metrics. It runs on one thread, over one pipelined
Redis connection.

    cargo run --release                         # reads .env, like the Go server
    docker build -f rust/Dockerfile -t abacus . # from the repository root

To deploy it, set `dockerfile = "rust/Dockerfile"` in fly.toml. To go back, set
it to `"Dockerfile"` again. Both servers read and write the same keys.

## Tests

    cargo test                  # needs a Redis on REDIS_HOST:REDIS_PORT
    python3 tests/compare.py http://127.0.0.1:8080 http://127.0.0.1:8081
    cargo run --release --example load -- 127.0.0.1:8081 PID production 0 10 4 64

`compare.py` sends about 2,400 requests to the Go server and this one and prints
every difference. `load` reports the server's CPU time per request.

## What differs from the Go server

- The rate limit is counted in memory, not in Redis. It is the same limit, but
  counts start fresh on a new machine.
- 429 responses carry `Retry-After`, and the message uses whole seconds.
- A stream sends its headers at once, not with the first value. A subscriber
  that can't keep up skips to the newest value instead of being disconnected.
- A hit is sent to Redis once. The Go server sends it again after 500 ms without
  an answer, which can count it twice.
- `CLIENT_IP_HEADER` names a header to take the client's IP from, such as
  `Fly-Client-IP`. Unset, the first `X-Forwarded-For` entry is used, as in Go.
- Badge font sizes over 512 count as invalid and become 11.
- URLs with a raw `<`, `>` or `"` get a 400.
- `/set`, `/reset`, `/update` and `/delete` give one error, not two, when the
  key can't be resolved.
- The `go_*` and Redis pool metrics and a few `process_*` ones are gone. There is no
  pprof server, and `GET_CACHE_MAX_ENTRIES`, `PPROF_*` and `SENTRY_DEBUG` are ignored.
