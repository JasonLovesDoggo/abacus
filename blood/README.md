# Abacus in Blood

This is the Abacus 1.6.0 HTTP server and badge renderer for Linux x86-64.
It is a draft. Blood 0.0.23 is pre-alpha. The Go server and deployment
configuration are unchanged.

## Build and run

Use an x86-64-v3 or newer CPU and Clang 16 or later. The installer checks the
release archive against the SHA-256 pinned in this directory. Run from the
repository root with a private Valkey on localhost.

```sh
blood/install.sh "$HOME/.local/blood-0.0.23"
export PATH="$HOME/.local/blood-0.0.23:$PATH" BLOOD_JOBS=3
cd blood
blood pkg fetch
blood check
blood lint
blood test
blood build abacus.main -o abacus
REDIS_HOST=127.0.0.1 REDIS_PORT=6379 ./abacus
```

The binary reads `assets/` from the current directory or its parent. The
[badge library](badge/README.md) takes the ten fonts in ASCII filename order.
The container includes those files, the executable, the loader and libc. It
runs as uid 65532. Build from the repository root with
`docker build -f blood/Dockerfile -t abacus-blood-server:test .`.

Environment variables override a local `.env`. Defaults are `PORT=8080`,
`METRICS_ADDR=:9091`, `REDIS_HOST=127.0.0.1`, `REDIS_PORT=6379`, `REDIS_DB=0`,
empty `REDIS_USERNAME` and `REDIS_PASSWORD`, `GET_CACHE_TTL=250ms` and no
rate limiting. Set `RATE_LIMIT_ENABLED=true` to limit callers. Use
`CLIENT_IP_HEADER=Fly-Client-IP` behind a proxy that overwrites it. Otherwise
the first valid chain in X-Forwarded-For, X-Real-IP or the socket peer
determines the address. Only trust these headers behind a trusted proxy.
Keep the metrics port private. Both HTTP ports use cleartext.

## How it works

A single epoll loop handles HTTP/1.1, h2c prior knowledge, the metrics listener
and one nonblocking Redis connection. HTTP/1.1 requests keep their response
order. HTTP/2 uses the package's HPACK, framing and flow control with at most
1,000 open streams per connection. Socket generations keep responses for
vanished clients away from reused descriptors.

Hits queued together share INCRBY followed by EXPIRE. The last integer reply
determines each caller's value. Only an explicit overflow rejection splits a
batch into individual increments. An ambiguous write fails without replay.
The connect and response deadlines are 1.2 and 1.5 seconds. Reconnect delay
grows from 8 to 100 ms. The queue admits at most 50,000 requests and about
16 MiB of request data. GETEX fills the cache once for concurrent readers.
Misses are cached too. Neither hits nor admin writes clear those entries.

Go, Rust and Blood share `K:namespace:key` counters with a sliding 14,515,200
second expiry, `A:namespace:key` owner tokens, and `stats:Total` and per-route
`stats:*` counts. Lua checks the token and applies each admin mutation
atomically. Statistics flush every second and on SIGINT or SIGTERM. Shutdown
stops accepting, ends streams and gives queued work up to five seconds.
As in Rust, the limiter leaves Go's `R:` keys alone.

## Known differences and risks

1. There is no Sentry client. A Blood trap writes to stderr and terminates
   the process. A standalone bounds trap exited 101. Monitor exits and
   configure restart on failure. The toolchain's TLS is unaudited and unused.
2. Limits are local to each process. Thirty requests are allowed until ten
   seconds after the last allowed request. A new machine starts fresh. 429
   replies include Retry-After in whole seconds. At 200,000 live addresses
   new callers pass uncounted until space is available.
3. SSE headers can arrive before the first value. A slow subscriber skips
   ahead to the latest value. Streams are process-local and must reconnect
   during a rollout. There are limits of 16,384 subscribers and 8,192 sockets.
   A blocked socket can time out after 30 seconds. Idle connections without
   streams time out after 90 seconds. Incomplete HTTP/1 heads have 10 seconds.
4. Blood's HTTP/2 package resets streams with malformed percent escapes
   before dispatch. HTTP/1 skips malformed query pairs like Go. Both protocols
   have stricter request-target checks than Go, including raw angle brackets
   and double quotes. The server caps incoming heads at 64 KiB and bodies at
   1 MiB. HTTP/1 accepts the methods implemented by the Blood parser.
5. Unresolvable admin keys give one error. Counter updates preserve the full
   signed 64-bit value. The Go server can round Lua numbers or retry uncertain
   hits. Clients should treat a 500 after a write as an unknown outcome.
   Statistical increments are best effort and can be duplicated on reply loss.
6. Badge sizes above 512 fall back to 11. Access logs are buffered and
   best effort under backpressure. Token-bearing or percent-encoded queries
   are redacted. Timestamps are UTC. The cache holds at most 65,536 entries.
   GET_CACHE_MAX_ENTRIES, PPROF_* and Sentry settings are ignored.
7. No pprof or Go runtime metrics. Process counters assume Linux with
   100 ticks/s and 4 KiB pages. The task gauge counts open sockets. One
   connected Redis gauge replaces pool details. Admin commands time as EVAL.
   Redis hostnames resolve at startup, so address changes require a restart.

## Verification

Run these commands in `blood/`. The tests create their own Valkey 9.2.2
containers. Use `CONTAINER_ENGINE=podman` for Podman.

```sh
python3 -m venv /tmp/abacus-tests
. /tmp/abacus-tests/bin/activate
pip install -r tests/requirements.txt
blood test --release --seeds 128 server/property_tests.blood
python tests/e2e.py
python tests/e2e.py memory
```

Run Blood test commands sequentially in one workspace. The end-to-end suite
checks raw badge bytes, cache staleness and expiry, signed limits, distinct
concurrent counts, admin events, deletion during hits, 3,000 subscribers,
refusal of stream 1,001 on one connection, a stalled reader, disconnects,
unreachable, slow, paused and restarted Valkey, descriptor exhaustion,
pipelined and oversized requests, 4,500 random wire inputs, slow clients and
the final stats save. The memory test sends three blocks of 100,000 distinct
keys and IPs and samples RSS after each block.

For differential testing, start Go and Blood from the repository root with
separate empty databases, `SENTRY_ENABLED=false` and `RATE_LIMIT_ENABLED=false`.
Use loopback only. With Go on 29382 and the image on 29388, run from `blood/`.

```sh
python tests/compare.py http://127.0.0.1:29382 http://127.0.0.1:29388
python tests/compare.py http://127.0.0.1:29382 http://127.0.0.1:29388 --h2
python tests/compare.py http://127.0.0.1:29382 http://127.0.0.1:29388 --h2 --valid-targets
```

HTTP/1.1 matched all 2,386 requests. The full h2c run reports six differences
and exits nonzero. Two `?callback=%zz&callback=ok` requests reset. One was a
hit, so two later hits and two info replies differ by one. Omitting only those
two malformed targets matches all 2,384 remaining requests. No unexplained
differences were observed. The comparison excludes volatile headers, generated
tokens and uptime fields. It does not check the order of response headers.

## Measurements

Server CPU in µs per completed request, except for the last row in cores.
Each entry is the median of three interleaved runs with the full range.

| Workload | Go | Rust | Blood |
| --- | ---: | ---: | ---: |
| Production mix, full | 138.74 (131.48–138.90) | 10.87 (7.52–11.38) | 6.90 (4.70–7.21) |
| Production mix, 150/s | 522.22 (455.56–555.56) | 133.33 (122.22–133.33) | 88.89 (88.89–100.00) |
| 429 flood | 98.48 (92.09–109.06) | 7.32 (6.97–8.45) | 3.91 (3.65–3.98) |
| Badges | 472.76 (444.65–613.97) | 16.14 (15.01–18.86) | 8.19 (7.60–9.51) |
| 3,000 streams, 100 hits/s | 1.557 (1.318–1.953) | 0.327 (0.289–0.336) | 0.054 (0.051–0.057) |

Peak process RSS was 153.7, 29.0 and 10.8 MiB, respectively. Across 2,914,135
requests there were no transport failures or 5xx replies. Blood and Rust
delivered all 900,000 SSE events each round. Go delivered 609,608–768,862
during the measurement windows. Go's stream CPU is therefore for less
observed work. Blood used 37% less median CPU than Rust on the full mix.
Latency was noisy. Median run p99 on that mix was 35.94, 4.97 and 5.96 ms,
respectively. Blood's three p99s ranged from 0.72 to 10.85 ms. These short
runs cannot establish a tail latency advantage or predict Fly performance.

[Raw rounds](results/rounds.jsonl) include order, CPU, RSS, status classes,
latency percentiles, generator lateness and frames. Linux x86-64, Ryzen 5
7640U, 12 logical CPUs, 23 GiB, shared host with one-minute load 18–35.
The generator and database ran on the same machine. Each sample starts a fresh
server and resets a private disposable database with 2,000 seeded keys. The
h2c generator opens connections, waits 300 ms, then samples process user and
system ticks through request completion. Startup and teardown are excluded.
Closed-loop samples run two seconds with 64 requests in flight on four
connections. The paced mix uses 32 workers for six seconds. The stream run
uses 16 workers for three seconds plus 15 subscriber connections. Flood
callers are primed before measurement. About 2% of badge keys fail the
minimum length check. The 10 ms CPU tick limits resolution at low rates.

Use Go 1.25.14 at `35e7066`, the release server and `examples/load` from
`rust-rewrite` at `379af32` (`cargo build --release -j3 --bins --examples`),
and the default Blood release build. From `blood/` with those binaries built:

```sh
export LOAD="$RUST/target/release/examples/load"
python tests/measure.py go="$GO_BIN" rust="$RUST/target/release/abacus" blood=./abacus >rounds.jsonl
python tests/summary.py rounds.jsonl
```

`CASES=full,paced` selects a subset and `ROUNDS=1` runs one rotation.
An initial pilot with a missing SSE key stalled because Go waits for the
first value. The measured fixture seeds that key.

`blood profile abacus.main --alloc --release --runs 1 --warmup 0 --limit 30`
identified 63 MiB of HPACK field arrays, about 48 MiB of response header
arrays and 45 MiB of waiter arrays in one instrumented run. Caching headers,
reusing waiters and writing RESP directly reduced median CPU from 5.71
to 4.74 µs on a separate [tuning run](results/tuning.jsonl). Three full-mix
samples each of `--opt 3`, `--opt 3 --lto thin` and PGO gave 4.84, 4.80
and 4.42 µs. PGO ranged from 4.14 to 5.03, overlapping the default's
4.72–5.07. The profile trained for three seconds on the full mix and left
1,351 functions unprofiled. Keep the default build pending stronger evidence.

## Rollout and rollback

Before rollout, verify the CPU target, restart policy and available memory
on a non-production machine. Build with `blood/Dockerfile`, run the comparison
on private data and canary with the same Valkey settings. Compare 5xx rates,
CPU, memory, p99, drop counters and counter continuity. Avoid replaying live
writes. Roll back to the previous Go image with the same database. No data
migration is needed. Expect local rate windows, caches and SSE connections
to reset. No deployment is part of this change.
