# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

MagiTrickle is a DNS-based traffic routing utility for routers (Entware/OpenWrt). It intercepts DNS queries via a MITM proxy, caches resolved IPs, matches them against domain rules, and programs iptables/ipset to route matched traffic through a specified network interface.

## Build System

The project uses a Makefile with stamp-based incremental builds. Before building, copy and configure `.config.example` to `.config`:

```sh
cp .config.example .config
# Edit PLATFORM, TARGET, GOOS, GOARCH etc.
```

Key make targets:
```sh
make all              # download deps + build + package
make build            # build backend and frontend only
make build_backend    # Go binary only
make build_frontend   # Svelte frontend only
make package          # create .ipk / .apk packages
make clean            # remove all build artifacts
make clear            # remove build dir for current PLATFORM/TARGET + frontend dist
```

Build outputs land in `.build/<PLATFORM>_<TARGET>/`. The final packages appear in `.build/`.

Two supported platforms (set via `PLATFORM` in `.config`):
- `entware` — Keenetic and similar; targets like `mipsel-3.4`, `aarch64-3.10`. The `_kn` suffix targets add `entware_kn` build tag and require `socat`.
- `openwrt` — targets like `aarch64_cortex-a53`.

Backend binary is compressed with UPX during build (skipped for riscv64, mips64, mips64le, loong64).

## Backend

**Entry point**: `src/backend/cmd/magitrickled/main.go`  
**Go module**: `magitrickle` (Go 1.23)

Run tests:
```sh
cd src/backend
go test -tags testing ./...      # all tests (the tag enables the fake iptables)
go test ./models/...             # single package
go test ./tests/ -run TestInteg  # specific integration test
```

API docs (`docs/swagger.yaml`) are generated from the `@Summary`/`@Router` annotations on the handlers; regenerate after changing the API:
```sh
cd src/backend
go run github.com/swaggo/swag/cmd/swag@v1.16.6 init -g api/v1/router.go -d . -o ../../docs --outputTypes yaml
```

**Every backend feature must come with E2E tests** in `e2e/` (Go, on an OpenWrt x86_64 VM; see `e2e/README.md`), not only unit tests: they show the feature working on a real router (real kernel, iptables, the installed package). Add them in the same change and run them (`./emulator-openwrt.sh start`, then `E2E_REUSE=1 go test -run <Name> -v .`) before calling the feature done. If a case cannot be reproduced on the emulator, say so in the test (`t.Skip` with the reason) and in `e2e/README.md`. Frontend changes get Playwright tests (`src/frontend/tests/e2e/`).

### Architecture

The root package (`src/backend/*.go`) contains the `App` struct — the central coordinator:

- **`app.go`** — `App` struct and CRUD methods for groups and subscriptions; every change ends in `commitLocked`, which rebuilds rule sets and applies them to routing (rolling the model back if the change itself failed to apply). Published `models.Group` and `models.Subscription` values are immutable — changes replace them (`Clone`); `UpdateGroup(id, fn)` runs `fn` under the state lock so concurrent edits are not lost. `SaveConfig` refuses to write until `LoadConfig` has succeeded, so a config that failed to load is never overwritten
- **`config.go`** — `LoadConfig`/`SaveConfig`: `Start` refuses to run until a load has succeeded; load reads YAML directly into `models.Group`/`models.Subscription`, repairs hand-edit leftovers (nil entries, missing/duplicate rule IDs), validates everything (including kernel-name prefix lengths) and only then swaps settings, groups and subscriptions together; settings live in an `atomic.Pointer` snapshot (`a.cfg()`). Save marshals live data under `stateMu.RLock()`
- **`start.go`** — `App.Start()`: wires up DNS MITM proxy, iptables helper, `netfilterTools.Router`, `routing.Table`, HTTP/Unix API servers, and the netlink watcher. Netlink events are read in their own goroutines (`watchUpdates`, which subscribes again if the socket overflows): they are queued per interface (`interfaceEvents`, latest event wins) and passed to the Router in a separate goroutine, so waiting for the Router never stops event reading. `retryLoop` (every minute and after events, with a 2s pause that merges a burst into one run) checks the interface routes against the interfaces (`Router.Refresh`: a gateway may appear after the last event, events may get lost) and retries routing
- **`dns.go`** — DNS hooks for both interception modes; resolved addresses go to the cache and then to `routing.Table.AddAddresses`
- **`dns_journal.go`** — while recording is enabled, writes A/AAAA/CNAME answers received by the client into the DNS journal with the rule sets they matched (`routing.Table.Match`, in apply order: the last one wins)
- **`fake_ip.go`** — fake IP (`dnsProxy.fakeIP`, experimental, off by default): rewrites A/AAAA in answers to addresses of a pool (see "Fake IP" below)
- **`dns_interception.go`** — picks the DNS interception mode (`dnsProxy.mode`: `auto`, `nfqueue`, `proxy`) and starts it
- **`subscriptions.go`** — subscription fetching and auto-update scheduling. A subscription's `fetch_interface` binds the download to that interface (`SO_BINDTODEVICE`, like `curl --interface`; the host name still resolves through the system DNS), for lists not reachable directly. `subscriptionSyncMu` only serializes syncs and is held during the download instead of `stateMu`, so edits don't wait for a slow source. A download is applied only if the subscription's URL and rule objects are still the same (`sameFetchInput`); otherwise it is dropped — auto-update retries on the next tick, a manual sync returns `ErrSubscriptionChanged` (409)

Key sub-packages:

| Package | Purpose |
|---|---|
| `app/` | `Main` interface (used by the API layer) and shared errors |
| `api/` | HTTP server (chi, port 8080) and Unix socket; mounts `api/v1` |
| `models/` | Data types: `Group`, `Rule`, `Subscription`, `Config`/`AppConfig` (the config file layout); `Group`, `Rule`, `Subscription` carry YAML struct tags (no custom `UnmarshalYAML`: an absent `enable` key is loaded as `false`; the HTTP API, by contrast, treats an absent `enable` in a request as `true`) |
| `constant/` | Default config values; platform-conditional paths and ignored interfaces via build tags (`entware`, `entware_kn`, `openwrt`) |
| `subscriptions/` | Fetches, parses, and validates external domain lists |
| `rulesets/` | Domain layer: turns subscriptions and groups into `RuleSet` snapshots (only enabled rules; domain rules indexed in `Matcher`, subnets parsed into `Subnets`); `Build` decides which are active and their order, `Builder` caches rule sets per (immutable) model pointer. Knows nothing about netfilter |
| `routing/` | Glue: `Table` maps rule sets to routes, fills ipsets from the DNS cache, routes DNS answers. The only package that knows both sides. A route whose fill failed does not replace the live one. `Apply` fails only for rule sets changed since the previous call (`ApplyError.Fatal` for routing as a whole); still-broken unchanged ones are logged and retried by `App` every minute and on netlink events, so they don't block unrelated edits |
| `utils/dnsMITMProxy/` | UDP/TCP DNS proxy with request/response hooks (mode `proxy`) |
| `utils/dnsNFQueue/` | Reads DNS answers from an NFQUEUE, rewrites UDP ones (lengths and checksums recomputed) (mode `nfqueue`) |
| `utils/netfilterTools/` | iptables chain management, ipset CRUD, port remap (53→3553); `Router` — ordered set of routes (ipset → interface) changed in two phases. Knows nothing about groups. Host entries are written with CIDR 0 (the kernel reports them as /32 or /128) |
| `utils/fakeIP/` | Pool of fake addresses leased per (question name, real address); installs translations in batches through `netfilterTools.FakeNAT` and frees an address only after its translation is gone |
| `utils/dnsJournal/` | Ring buffer of at most `app.dnsJournal.size` DNS answers (0 disables recording). Only an explicit `PUT /api/v1/system/dns/capture` enables recording. It continues without viewers until stopped or the daemon exits. Stopping frees the buffer. `DELETE /api/v1/system/dns/queries` clears history while preserving the recording state. The status GET and the SSE stream at `GET /api/v1/dns/journal` are read-only. Changes to recording, capacity or history resets invalidate the previous `Last-Event-ID` (`<epoch>:<id>`) and send a fresh `hello` to all viewers. Subscribers read entries with `Resume` after a wake-up signal. Replayed entries use current rules (`App.MatchDNS`), live entries keep the original matches. |
| `utils/recordsCache/` | In-memory DNS A/AAAA/CNAME cache with TTL cleanup |
| `utils/intID/` | 4-byte ID type used for groups and rules |
| `utils/iptables/` | Low-level iptables wrapper with batched commit |

### DNS flow

DNS answers are intercepted in one of two ways, chosen by `dnsProxy.mode` (`dns_interception.go`):

- `nfqueue` — `utils/dnsNFQueue`: answers leaving port 53 (UDP and TCP) through any interface but `lo` (not only `link`: clients also sit in guest segments and behind VPN servers; `lo` carries the router's own lookups) are sent by `mangle POSTROUTING` (chain `MT_DNSQ`, appended at the end so ndm's own mangle rules still apply; matched by source port 53 and, where the kernel has conntrack, by the original query's port 53 too: ndm redirects queries of clients in a non-default policy to its own resolver on port 41100, and the answer still carries that port in mangle POSTROUTING — if the conntrack rules are refused, they are left out with a warning) to NFQUEUE `nfqueue.queueNum` (default 3553) with `--queue-bypass`, and the queue is fail-open, so DNS keeps working when the daemon is gone or slow. `dnsQueueHook` processes each answer before the client gets it; UDP answers can be rewritten (AAAA dropped; PTR passes as is, the fake PTR is for the proxy only), TCP answers are only observed. Covers the router's DNS server and external servers queried directly by clients
- `proxy` — iptables `nat PREROUTING` redirects port 53 on the router's addresses → 3553 (`disableRemap53` turns it off), and `dnsMITMProxy` forwards queries to upstream (default `127.0.0.1:53`); `dnsRequestHook`/`dnsResponseHook` intercept them
- `auto` (default) — `nfqueue` if the queue can be bound and the NFQUEUE target exists, otherwise `proxy`; always `proxy` with `disableRemap53`. On Keenetic, NFQUEUE is supported but may be disabled in the router's configuration; `e2e/nfqueue_test.go` covers the mode on OpenWrt (see `e2e/README.md`)

Then, in both modes:

1. `handleMessage` processes A/AAAA/CNAME records of what the client actually receives
2. Matching IPs are added to the group's ipset with TTL = DNS TTL + `AdditionalTTL` (default 3600s)
3. iptables routes packets from the ipset through the group's configured interface

### Fake IP

With `dnsProxy.fakeIP.enabled` the client gets a pool address instead of the real one, so domains sharing a CDN address are routed separately. `mode`: `all` or `routed` (only names/addresses matching the rules now); `maxAddresses` limits how many fake addresses per family the answer keeps (0 — all).

- `MT_ROUTING` in mangle `PREROUTING` still sees the fake address, which is what goes to ipsets; `MT_FAKEIP` (nat `PREROUTING`/`OUTPUT`) then does the DNAT. After it the packet carries the real address, so the routes' `ACCEPT` and `MASQUERADE` also match by mark (`Helper.FakeIP`)
- Keenetic's fastnat leads an established connection past iptables and, if it has DNAT, puts the connection's mark on replies too. The `ip rule` `fwmark N iif <interface> lookup main suppress_prefixlength 0` keeps them from going back into the route's interface
- Addresses are cached under the **question** name, not the record owner: domains often share the CNAME target, and by it they can't be told apart. `recordsCache.GetTargets` lets rules for the target still match
- Subnet rules are written for real addresses, so `routing.Address.Real`/`recordsCache.Address.Real` are matched against them
- The translation is in place before the answer leaves; if it can't be installed, the client gets the real address
- `ipv4hint`/`ipv6hint` are removed from HTTPS/SVCB records of faked names; client TTL is capped at 60 s; TCP answers in mode `nfqueue` can't be rewritten and stay real

### Rule set order

Built-in chains (`FORWARD`, mangle `PREROUTING`, nat `POSTROUTING`) jump to a single `MT_ROUTING` chain, which jumps to the per-route chains in the order given to `Router.Apply`. A packet passes all of them and the **last** matching route's mark wins. `rulesets.Build` orders rule sets by ascending `Priority` (1–999, `models/priority.go`; default 300 for groups and 100 for subscriptions), so the higher number wins; at equal priorities user groups override subscriptions and a lower group in the list overrides an upper one. Routes change in two phases, and live ipsets are never edited in place: `Router.Prepare` brings up what is needed without touching traffic, `routing.Table` fills the new (empty) ipsets, then `Router.Commit` switches everything at once and only then removes stale instances. Instances live in two slots, `<id>-0`/`<id>-1`: an interface change brings up a whole new instance in the other slot and `Commit` switches `MT_ROUTING` to it; a rule change brings up only an ipset in the other slot and `Commit` swaps it with the live one (`ipset swap`), leaving iptables alone. A failed `Commit` undoes both. Unchanged routes are left alone, and an unchanged order causes no iptables call at all. While a route is being replaced, DNS answers are matched against both the old and the new rules, each written to its own route.

### Rule types

Defined in `models/rule.go`: `domain` (exact), `namespace` (domain + subdomains), `wildcard` (`*` — any sequence, `?` — exactly one char, `.` is literal), `regex` (dlclark/regexp2), `subnet` (IPv4 CIDR), `subnet6` (IPv6 CIDR).

## Frontend

The `src/frontend` submodule pins MagiTrickle/webui. Use the `magitrickle` target for the Go backend.

```sh
git submodule update --init -- src/frontend
cd src/frontend
bun install --frozen-lockfile
bun run dev:mt          # Vite with the mock API
bun run check
bun run format:check
bun run test:unit
bun x --bun --no-install playwright install chromium
bun run test:e2e:mt
```

From the repository root, `make build_frontend` writes the versioned skin to `.build/frontend`. Packages install it under `usr/share/magitrickle/skins/default/` in the platform prefix.

## Configuration

Runtime config is YAML; platform-specific default paths are in `constant/path_*.go`. Default values are in `constant/constant.go`:
- DNS interception mode `auto`, NFQUEUE number 3553; the DNS proxy listens on `[::]`:3553, upstream `127.0.0.1:53`
- Fake IP disabled; mode `routed`, pool `198.19.0.0/16` and `2001:2::/112`
- HTTP WebUI at `[::]`:8080
- iptables chain prefix `MT_`, ipset prefix `mt_`
- Default monitored interface: `br0`

## CI

GitHub Actions (`.github/workflows/build.yml`) builds a matrix of all configs under `config/*/`. To add a new target, add a `.config` file in the appropriate `config/<platform>/` directory.