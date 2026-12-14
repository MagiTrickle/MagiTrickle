# E2E tests on an emulated Keenetic KN-1012 and on an OpenWrt x86_64 VM

`E2E_PLATFORM` picks the router (one suite for both): `keenetic` (default, described below) or `openwrt`
([OpenWrt on x86_64](#openwrt-x86_64), QEMU with KVM).

The suite installs the real `.ipk` (entware `aarch64-3.10_kn`) into KeeneticOS running under
[router-emulator](https://github.com/stavultras/router-emulator) and drives it over SSH, the Keenetic RCI
and MagiTrickle's own API. It covers the package/init script, DNS -> ipset -> iptables/ip rule plumbing,
every rule type, subscriptions (including downloading a list through a chosen interface), the DNS journal stream, auth, persistence, and the `ndm/netfilter.d` hook (triggered both by running
the script and by switching interfaces through RCI so that ndm calls it for real).

## Prerequisites

- built `qemu-system-aarch64` and the NAND image in `$EMU_DIR` (default `~/Projects/router-emulator`), see its guide;
- a base USB image with `ipset ip-full bind-dig curl tcpdump` on top of the reference Entware stick,
  in `~/.cache/magitrickle-e2e/usb-base.img` (`E2E_USB_BASE` to override; `prepare-base.sh` creates it, needs `-w user`);
- `go`, `make`, `socat`, `sshpass` (only for `prepare-base.sh`).

Credentials baked into the image: web/RCI `admin:E2ETests`, Entware SSH (host port 8022) `root:keenetic`.

## Running

    cd e2e
    go test -count=1 -timeout 30m -v .                 # boots a throw-away emulator in /dev/shm, builds and installs the package
    E2E_REUSE=1 go test -run Hook -v .    # use an emulator started with ./emulator.sh start
    E2E_REUSE=1 E2E_SKIP_INSTALL=1 ...    # ... and keep the package already installed there

`magitrickled` is started by the tests themselves (not by the package), so its stdout/stderr are captured and
printed when a test fails. A scripted upstream DNS server and a list server (`helper/`, cross-compiled to arm64)
run on the router, which keeps everything offline. A full run takes 10-12 minutes, so pass `-timeout 30m` (the default 10m is not enough).

## OpenWrt x86_64

    ./prepare-base-openwrt.sh                          # once: downloads OpenWrt 24.10.5, installs the tools (needs internet)
    cd e2e && E2E_PLATFORM=openwrt go test -count=1 -timeout 40m -v .
    ./emulator-openwrt.sh start; E2E_PLATFORM=openwrt E2E_REUSE=1 go test -run Routing -v .   # keep the VM between runs

The VM (`emulator-openwrt.sh`: QEMU + KVM, 512 MiB, a throw-away copy of `~/.cache/magitrickle-e2e/openwrt-base.img` in
`/dev/shm`) has two NICs like a router: LAN `br-lan` 192.168.1.1 (SSH 8022, the API 8081, DNS 8053 are forwarded) and an
offline WAN (`eth1`, 10.0.2.15 from QEMU's DHCP). Needs `qemu-system-x86_64`, `/dev/kvm`, `socat`, `sshpass`; SSH is
`root:keenetic`. The suite installs the real `openwrt_x86_64` `.ipk` and starts the daemon itself, as on Keenetic.

What differs from Keenetic:

- paths and the LAN bridge (`platform_test.go`): `/etc/magitrickle/state`, `/usr/bin`, `br-lan`; the scratch directory
  `/opt/tmp` is the tests' own and is created on both platforms;
- no ndm: `fw4` is disabled for the run (the test interfaces belong to no firewall zone, so it would drop their traffic),
  a link toggle is `ip link set`, a tunnel is a dummy device named `nwgN`, the router's own resolver is dnsmasq
  (stopped for the tests that put a helper on port 53, given static names through `/tmp/dnsmasq.d`);
- skipped (`requireKeenetic`): the `netfilter.d` hook, ndm rewriting the tables (`TestNDM*`, `*SurviveNDMRewrite`,
  Keenetic interface descriptions), Entware packaging (`RESTART_SERVICE_ON_INSTALL`);
- OpenWrt-only (`install_openwrt_test.go`): procd service, the UCI switch, respawn, conffiles on upgrade, removal;
- NFQUEUE works here, so the `nfqueue` tests run (and `dnsProxy.mode: auto` picks it).

## Boards

Board-specific names (the WAN interface in the kernel and in ndm) and NFQUEUE support are detected from the router at
start-up and printed as `board: ...`. The default board is the Keenetic KN-1012; another one can be selected with
`E2E_PRESET` and `E2E_NAND` (see `emulator.sh`).

NFQUEUE is supported by the KN-1012, but it is disabled in the default emulator configuration, so `dnsProxy.mode: auto`
falls back to the DNS proxy.

The general suite pins `mode: proxy`: it feeds answers through the proxy's upstream (the scripted helper DNS).
NFQUEUE interception has its own tests:

- `dns_mode_test.go` — `auto` picks NFQUEUE where the kernel has it and the proxy otherwise; `nfqueue` refuses to
  start without kernel support;
- `nfqueue_test.go` (skipped where the kernel has no NFQUEUE) — answers of the router's port 53 to the LAN, over UDP
  and TCP, from ndm's own DNS server and from a helper that takes port 53 over (`opkg dns-override`); answers on an
  interface left out of `link` (the queue takes every interface but `lo`); AAAA dropping
  and untouched PTR; the queue rules coming back after ndm rewrites the tables; DNS surviving `kill -9`.

## Subscriptions fetched through an interface

`fetch_interface_test.go` needs a list reachable only through one interface. The router kernel has no network
namespaces, so a veth (`mtfetch0`) carries the address of a helper HTTP server that is itself bound to it
(`SO_BINDTODEVICE`): a bound socket accepts only packets sent through the same device, so the server refuses
direct connections and answers those bound to `mtfetch0`. The test checks this model before relying on it.

## Fake IP

`fake_ip_test.go` checks the traffic, not only the rules. A LAN client and the CDN server are modelled on veth pairs by
the helper (`helper ask`, `helper echo`), which sends raw frames: without network namespaces the kernel would route
ordinary sockets to itself. The same CDN address is reachable through the "VPN" and directly, and the answer tells
which way the packet took and what source address the server saw. ndm's own rule accepting DNAT traffic is removed
meanwhile, otherwise it would hide a missing rule of MagiTrickle. `TestFakeIPNFQueue` needs a board with NFQUEUE.
Every path check sends 50 packets in one connection: ndm's fastnat takes over after the first few, and a single packet
would not show what it breaks. The hardware NAT (`hw_nat`) is not emulated.

## Known flakiness

The suite runs against an emulated router whose ndm daemon and QEMU user-mode network have timing of their own.
In most full runs one test fails for a reason that has nothing to do with MagiTrickle: a UDP reply lost on the
forwarded port, a TCP segment that never made it through the forwarder, ndm rewriting netfilter rules at the moment
a test starts. The failure message and the daemon log tell which one it was (for example, the daemon has logged
the request it was then not able to answer). Re-run the failed test on its own, e.g.
`go test -run TestName -count=10 .`; a real bug reproduces.

## Coverage

`./cover.sh` builds an instrumented `magitrickled`, runs the suite with it and prints the total (profile in `/tmp/e2e-cov.txt`).

## CI

The Keenetic tests are not run in CI: they need QEMU, a KeeneticOS NAND image and an Entware USB image that live
outside this repository. The OpenWrt ones need only QEMU with KVM and the public OpenWrt image. Run them locally before merging changes to the netfilter, DNS proxy, API or packaging code.
