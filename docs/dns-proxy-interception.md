# Intercepting external DNS in proxy mode

`app.dnsProxy.interceptAll` is opt-in and defaults to `false`. It handles ordinary UDP and TCP queries to port 53, including queries addressed to an external resolver. It does not intercept DoH or DoT.

```yaml
app:
  link: [br0]
  dnsProxy:
    mode: proxy
    host: {address: "[::]", port: 3553}
    upstream: {address: 127.0.0.1, port: 53}
    interceptAll: true
    interceptExclude: [192.168.1.2, "fd00::2"]
    disableRemap53: false
```

With the flag off, existing router-address-only DNAT rules are unchanged. With it on, incoming DNS on exactly the interfaces in `app.link` is redirected to the configured proxy port, regardless of its destination address. An unlisted interface is outside this opt-in scope, including requests from it to a router address. The proxy forwards these requests to `dnsProxy.upstream`; the DNS server requested by the client is replaced by that upstream. Router-originated OUTPUT traffic and loopback are not intercepted.

In `mode: auto`, enabling the flag selects the proxy even when NFQUEUE is available. Disabling it restores normal automatic selection. In explicit `mode: nfqueue`, or with `disableRemap53: true`, the flag and exclusions are preserved but dormant. Their presence alone does not change those modes.

The active feature requires a wildcard listener: `[::]` or `::`, or `0.0.0.0` if `netfilter.disableIPv6` is true. An IPv6 socket that cannot bind is an apply error when IPv6 interception is enabled. Exact `link` names are required; the iptables `+` interface wildcard is rejected.

## Local DNS servers and exclusions

`interceptExclude` contains **source** IP addresses or CIDRs of clients whose queries must bypass DNS interception. Add the addresses of local Pi-hole or AdGuard servers if the router's resolver forwards requests to them: their own upstream requests must not be sent back into the same resolver chain. Include both IPv4 and IPv6 addresses where applicable. The exclusions do not disable normal group or subscription routing for those clients.

The proxy's configured upstream is automatically excluded as a source. A hostname upstream is resolved before installing the interception rules; the proxy and exemption use the same selected numeric address for that runtime. Restart the service after the upstream hostname changes address; saving unchanged interception settings does not restart DNS. A router forwarding indirectly through another local DNS server still requires that server in `interceptExclude`; it cannot be inferred from the proxy's loopback upstream.

At most 128 entries are accepted, each a literal address or CIDR. Hostnames, zone suffixes, brackets, whitespace and malformed prefixes are rejected. CIDRs have host bits cleared, `/32` and `/128` become host addresses, and entries are sorted and deduplicated. IPv4-mapped IPv6 entries remain IPv6 entries. The automatically resolved upstream exemption uses its actual wire family.

## Keenetic policies and rule recovery

The existing Keenetic policy guard remains in front of the NAT redirects. Candidate DNS requests bypass MagiTrickle's route-mark rewrite in mangle PREROUTING, preserving the original policy mark for NAT. Excluded sources tail-call the ordinary routing dispatcher, so their routing rules still apply. RETURN continues through the router's other mangle rules; this feature does not terminate them with ACCEPT or allocate packet-mark bits.

All rules belong to the existing netfilter lifecycle. A netfilter.d rebuild recreates them. Disabling the flag restores the legacy rules and removes the auxiliary mangle dispatcher. Stopping the daemon removes its redirects.

## WebUI API

`GET /api/v1/system/dns/proxy` returns:

- `settings`: `interceptAll` and `interceptExclude`;
- `revision`: an opaque token covering these settings and their DNS/interface context;
- `context`: configured mode, remap flag, links, listen endpoint and upstream;
- `runtime.mode`: the effective `proxy`, `nfqueue`, or `stopped` state.

`PUT` accepts `{ "settings": { "interceptAll": true, "interceptExclude": [] }, "revision": "…" }` and returns the same canonical structure. It applies the runtime configuration and saves the complete existing config. The mode, upstream, listener and interface list are read-only in this focused endpoint. Both responses are marked `Cache-Control: no-store`.

Stale revisions return 409 `REVISION_CONFLICT`. Invalid input returns 400 `INVALID_SETTINGS`. A failed apply recreates the previous runtime and returns 500 `APPLY_FAILED` with `applied: false`; if rollback also fails, `ROLLBACK_FAILED` reports `runtime.mode: stopped` and the daemon shuts down. If applying succeeds but writing the config fails, 500 `PERSISTENCE_FAILED` returns `applied: true` with the current state. Retry saving with the returned revision. A live YAML reload changing DNS runtime settings is rejected; use this API or restart the service.

The endpoint requires JSON and rejects cross-site browser requests. It uses the existing API authentication middleware. It does not grant additional access or alter authentication settings.
