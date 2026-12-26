# E2E tests on an OpenWrt x86_64 VM

The suite installs the real `openwrt_x86_64` `.ipk` into OpenWrt running under QEMU/KVM and drives it over SSH and
MagiTrickle's own API. It covers the package/init script, DNS -> ipset -> iptables/ip rule plumbing, every rule type,
subscriptions (including downloading a list through a chosen interface), the DNS journal stream, auth and persistence.

## Prerequisites

- `qemu-system-x86_64`, `/dev/kvm`, `go`, `make`, `socat`, `sshpass`;
- a base image in `~/.cache/magitrickle-e2e/openwrt-base.img` (`E2E_OPENWRT_BASE` to override);
  `./prepare-base-openwrt.sh` creates it once: downloads OpenWrt 24.10.5 and installs the tools (needs internet).

## Running

    cd e2e
    go test -count=1 -timeout 40m -v .                    # boots a throw-away VM in /dev/shm, builds and installs the package
    ./emulator-openwrt.sh start                           # or keep a VM between runs:
    E2E_REUSE=1 go test -run Routing -v .                 # use the running VM
    E2E_REUSE=1 E2E_SKIP_INSTALL=1 go test -run Routing . # ... and keep the package already installed there

`magitrickled` is started by the tests themselves (not by the package), so its stdout/stderr are captured and
printed when a test fails. A scripted upstream DNS server and a list server (`helper/`) run on the router, which keeps
everything offline.

## The VM

`emulator-openwrt.sh` boots a throw-away copy of the base image (512 MiB) with two NICs like a router: LAN `br-lan`
192.168.1.1 (SSH 8022, the API 8081, DNS 8053 are forwarded) and an offline WAN (`eth1`, 10.0.2.15 from QEMU's DHCP).
The SSH credentials are in `router_test.go`.

`fw4` is disabled for the run (the test interfaces belong to no firewall zone, so it would drop their traffic), a
tunnel is a dummy device named `nwgN`, the router's own resolver is dnsmasq (stopped for the tests that put a helper on
port 53, given static names through UCI).

## DNS interception

The general suite pins `mode: proxy`: it feeds answers through the proxy's upstream (the scripted helper DNS).
NFQUEUE interception has its own tests:

- `dns_mode_test.go` — `auto` picks NFQUEUE where the kernel has it and the proxy otherwise; `nfqueue` refuses to
  start without kernel support;
- `nfqueue_test.go` (skipped where the kernel has no NFQUEUE) — answers of the router's port 53 to the LAN, over UDP
  and TCP, from dnsmasq and from a helper that takes port 53 over; answers on an interface left out of `link` (the
  queue takes every interface but `lo`); answers to queries redirected to another port; AAAA dropping and untouched
  PTR; DNS surviving `kill -9`.

## DNS journal

Run `go test -count=1 -run '^(TestJournal|TestNFQueueJournal)' -v .` to check the journal in the VM.
The tests send DNS queries before and after explicit recording starts, with and without connected viewers.
They check that clearing history resets every viewer and keeps recording active, that stopping clears history
and disables recording, and that restarting the daemon invalidates old cursors and leaves recording off.
They also cover authentication, the configured size limit, replay, rule changes and NFQUEUE where available.

## Subscriptions fetched through an interface

`fetch_interface_test.go` needs a list reachable only through one interface: the list server runs in a network
namespace behind a veth (`mtfetch0`), and the router has no route to it, so only a socket bound to the veth finds the
way. The test checks this model before relying on it.

## Fake IP

`fake_ip_test.go` checks the traffic, not only the rules. A LAN client and the CDN server are modelled on veth pairs by
the helper (`helper ask`, `helper echo`), which sends raw frames. The same CDN address is reachable through the "VPN"
and directly, and the answer tells which way the packet took and what source address the server saw. Every path check
sends 50 packets in one connection.

## Keenetic policy filter & RCI auth

The OpenWrt VM builds and installs the `openwrt` target (without `entware_kn`), so `keenetic_policy_test.go` checks
that `/api/v1/keenetic/*` routes stay disabled and an imported `keeneticPolicy` block does not break startup; full
RCI-driven policy filtering (`TestKeeneticPolicyFiltering`) and Keenetic RCI token auth (`TestKeeneticRCIAuthToken`)
are skipped on the OpenWrt emulator and covered by backend unit tests (`go test -tags "testing entware_kn" ./...`) and
Playwright tests (`test:e2e:mt:kn`).

## Coverage

`./cover.sh` builds an instrumented `magitrickled`, runs the suite with it and prints the total (profile in `/tmp/e2e-cov.txt`).

## CI

The suite is not run in CI: it needs QEMU with KVM. Run it locally before merging changes to the netfilter, DNS proxy,
API or packaging code.
