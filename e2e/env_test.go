package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Environment variables:
//
//	E2E_REUSE=1         use an already running emulator (see emulator-openwrt.sh start) instead of booting one
//	E2E_KEEP=1          leave the emulator running after the tests
//	E2E_PKG=path        install this package (.ipk or .apk) instead of building one (alias: E2E_IPK)
//	E2E_UPGRADE_PKG=p   revision-2 package (.ipk or .apk) for TestOpenWrtLiveUpgrade
//	E2E_WEBUI_SMOKE=1   run Playwright browser smoke test against the live router WebUI
//	E2E_SKIP_INSTALL=1  keep the package already installed on the router
//	E2E_PLATFORM=name   override detected platform (openwrt, keenetic, entware)
//	E2E_SSH_KEY=path    SSH private key for router authentication (falls back to password)
//	E2E_SSH_PASS=pass   root password for HTTP auth and SSH fallback (default: openwrt / keenetic)
//	E2E_GOARCH=arch     override helper GOARCH (auto-detected via uname -m when unset)
const (
	sshAddr       = "127.0.0.1:8022"
	upstreamAddr  = "127.0.0.1:5454"
	subscribePort = "8099"
)

var (
	// wan is the kernel name of the WAN interface.
	wan string
	// nfqueueSupported: the kernel has NFQUEUE, so mode auto picks it.
	nfqueueSupported bool
)

// slirpWANAddr is the address QEMU's user-mode network gives the WAN.
const slirpWANAddr = "10.0.2.15"

// detectBoard finds the WAN by the address slirp hands out. The WAN gets it by DHCP, so this waits for it.
func detectBoard() error {
	deadline := time.Now().Add(90 * time.Second)
	for wan == "" {
		if time.Now().After(deadline) {
			return fmt.Errorf("no interface with %s", slirpWANAddr)
		}
		if out, err := rt.Run("ip -o -4 addr show"); err == nil {
			for _, line := range strings.Split(out, "\n") {
				f := strings.Fields(line)
				if len(f) > 3 && strings.HasPrefix(f[3], slirpWANAddr+"/") {
					wan = f[1]
				}
			}
		}
		if wan == "" {
			time.Sleep(2 * time.Second)
		}
	}
	// iptables-nft does not load ip_tables, so ask the tool itself.
	_, err := rt.Run("iptables -t mangle -N MT_E2E_PROBE && iptables -t mangle -A MT_E2E_PROBE -j NFQUEUE --queue-num 1 --queue-bypass; " +
		"r=$?; iptables -t mangle -F MT_E2E_PROBE; iptables -t mangle -X MT_E2E_PROBE; exit $r")
	nfqueueSupported = err == nil

	_, err = rt.Run("ip6tables -t filter -L >/dev/null 2>&1 && ip6tables -t mangle -L >/dev/null 2>&1 && ip6tables -t nat -L >/dev/null 2>&1 && ip -6 rule show >/dev/null 2>&1")
	ipv6Supported = err == nil

	_, err = rt.Run("ip link add mt_pv0 type veth peer name mt_pv1 && ip link del mt_pv0")
	vethSupported = err == nil

	_, err = rt.Run("ip netns add mt_pns && ip netns del mt_pns")
	netnsSupported = err == nil

	vpnLinkType = probeVPNLinkType()
	captureBaseIPRules()

	platform := "openwrt"
	if isKeenetic {
		platform = "keenetic"
	} else if isEntware {
		platform = "entware"
	}
	pkgMgr := "opkg"
	if useAPK {
		pkgMgr = "apk"
	}
	fmt.Fprintf(os.Stderr, "board: platform %s, LAN %s, WAN %s, NFQUEUE %v, IPv6 %v, veth %v, netns %v, vpnLink %q, pkg %s\n",
		platform, lanIface, wan, nfqueueSupported, ipv6Supported, vethSupported, netnsSupported, vpnLinkType, pkgMgr)
	return nil
}

func probeVPNLinkType() string {
	for _, tc := range []struct {
		kind string
		add  string
	}{
		{"dummy", "ip link add mt_pvpn type dummy && ip link set mt_pvpn up"},
		{"veth", "ip link add mt_pvpn type veth peer name mt_pvpnp && ip link set mt_pvpnp up && ip link set mt_pvpn up"},
		{"bridge", "ip link add mt_pvpn type bridge && ip link set mt_pvpn up"},
	} {
		cmd := tc.add + " && ip route replace default dev mt_pvpn table 1298229090; r=$?; ip route flush table 1298229090 2>/dev/null; ip link del mt_pvpn 2>/dev/null; exit $r"
		if _, err := rt.Run(cmd); err == nil {
			return tc.kind
		}
	}
	return ""
}

var (
	rt  *Router
	api *API

	repoRoot string

	helperDNS, helperHTTP *Process
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	wd, _ := os.Getwd()
	repoRoot = filepath.Dir(wd)

	pkg := os.Getenv("E2E_PKG")
	if pkg == "" {
		pkg = os.Getenv("E2E_IPK")
	}
	if pkg == "" && os.Getenv("E2E_SKIP_INSTALL") == "" {
		var err error
		if pkg, err = buildPackage(); err != nil {
			fmt.Fprintln(os.Stderr, "build package:", err)
			return 1
		}
	}

	if os.Getenv("E2E_REUSE") == "" {
		if out, err := exec.Command(filepath.Join(wd, "emulator-openwrt.sh"), "start").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "emulator start: %v\n%s", err, out)
			return 1
		}
		if os.Getenv("E2E_KEEP") == "" {
			defer exec.Command(filepath.Join(wd, "emulator-openwrt.sh"), "stop").Run()
		}
	}

	var err error
	rt, err = dialWithRetry(sshAddr, 90*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ssh:", err)
		return 1
	}
	api = newAPI()

	detectPlatform()
	goarch, gomips, err := detectRouterArch()
	if err != nil {
		fmt.Fprintln(os.Stderr, "detect arch:", err)
		return 1
	}
	helper, err := buildHelper(goarch, gomips)
	if err != nil {
		fmt.Fprintln(os.Stderr, "build helper:", err)
		return 1
	}

	if err := provision(pkg, helper); err != nil {
		fmt.Fprintln(os.Stderr, "provision:", err)
		return 1
	}
	if err := detectBoard(); err != nil {
		fmt.Fprintln(os.Stderr, "board:", err)
		return 1
	}
	code := m.Run()
	stopSharedDaemon()
	if out := os.Getenv("E2E_COVER_OUT"); out != "" {
		fetchCoverage(out)
	}
	return code
}

// fetchCoverage downloads the GOCOVERDIR counters of the instrumented daemon (go tool covdata textfmt -i=<dir>).
func fetchCoverage(dir string) {
	StopAllQuiet()
	// busybox tar cannot create archives, so move the files one by one.
	list, err := rt.Run("ls /opt/tmp/cov")
	if err != nil {
		fmt.Fprintln(os.Stderr, "coverage fetch:", err)
		return
	}
	_ = os.MkdirAll(dir, 0o755)
	for _, name := range strings.Fields(list) {
		b64, err := rt.Run("base64 /opt/tmp/cov/" + name)
		if err != nil {
			fmt.Fprintln(os.Stderr, "coverage fetch:", name, err)
			continue
		}
		cmd := exec.Command("base64", "-d")
		cmd.Stdin = strings.NewReader(b64)
		data, err := cmd.Output()
		if err != nil {
			fmt.Fprintln(os.Stderr, "coverage decode:", name, err)
			continue
		}
		_ = os.WriteFile(filepath.Join(dir, name), data, 0o644)
	}
}

// StopAllQuiet stops the daemon with SIGTERM so that it flushes its coverage counters.
func StopAllQuiet() {
	rt.Run("killall magitrickled; sleep 3")
}

func dialWithRetry(addr string, d time.Duration) (*Router, error) {
	deadline := time.Now().Add(d)
	for {
		r, err := dialRouter(addr)
		if err == nil {
			return r, nil
		}
		if time.Now().After(deadline) {
			return nil, err
		}
		time.Sleep(2 * time.Second)
	}
}

func buildPackage() (string, error) {
	const version = "0.0.0-e2e"
	// package would also make an .apk, which refuses this version.
	cmd := exec.Command("make", "build", "package_ipk", "PKG_VERSION="+version, "PLATFORM=openwrt", "TARGET=x86_64", "GOOS=linux", "GOARCH=amd64")
	cmd.Dir = repoRoot
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", err
	}
	matches, _ := filepath.Glob(filepath.Join(repoRoot, ".build", "magitrickle_"+version+"-*_openwrt_x86_64.ipk"))
	if len(matches) == 0 {
		return "", fmt.Errorf("package not found after make")
	}
	return matches[0], nil
}

func detectRouterArch() (goarch, gomips string, err error) {
	if a := os.Getenv("E2E_GOARCH"); a != "" {
		return a, os.Getenv("E2E_GOMIPS"), nil
	}
	out, err := rt.Run("uname -m")
	if err != nil {
		return "", "", err
	}
	switch m := strings.TrimSpace(out); m {
	case "x86_64", "amd64":
		return "amd64", "", nil
	case "aarch64", "arm64":
		return "arm64", "", nil
	case "mips", "mipsel":
		// ELF EI_DATA (byte 5): 1 = little-endian (mipsle), 2 = big-endian (mips).
		if hdr, err := rt.Run("b=$(command -v busybox || command -v sh); head -c 6 \"$b\""); err == nil && len(hdr) >= 6 && hdr[5] == 1 {
			return "mipsle", "softfloat", nil
		}
		return "mips", "softfloat", nil
	default:
		return "", "", fmt.Errorf("unsupported router arch %q (set E2E_GOARCH)", m)
	}
}

func buildHelper(goarch, gomips string) (string, error) {
	out := filepath.Join(os.TempDir(), "magitrickle-e2e-helper-"+goarch)
	cmd := exec.Command("go", "build", "-ldflags=-s -w", "-o", out, "./helper")
	env := append(os.Environ(), "GOOS=linux", "GOARCH="+goarch, "CGO_ENABLED=0")
	if gomips != "" {
		env = append(env, "GOMIPS="+gomips)
	}
	cmd.Env = env
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%v\n%s", err, b)
	}
	return out, nil
}

// provision installs the package without starting the service and starts the helper processes.
func provision(pkgPath, helperPath string) error {
	helper, err := os.ReadFile(helperPath)
	if err != nil {
		return err
	}
	// The tests start the daemon themselves. On OpenWrt fw4 is stopped for good: it would drop the traffic
	// of the test interfaces, which belong to no zone, and a hotplug event would start it again.
	cmds := []string{
		"mkdir -p /opt/tmp /opt/tmp/www",
		"killall magitrickled helper 2>/dev/null; true",
		initd + " stop 2>/dev/null; true",
	}
	if !isEntware {
		cmds = append(cmds,
			initd+" disable 2>/dev/null; true",
			"/etc/init.d/firewall disable; /etc/init.d/firewall stop; true",
		)
	}
	for _, c := range cmds {
		if out, err := rt.Run(c); err != nil {
			return fmt.Errorf("%s: %v\n%s", c, err, out)
		}
	}
	if err := rt.Put("/opt/tmp/helper", helper, 0o755); err != nil {
		return err
	}
	if cov := os.Getenv("E2E_COVER_BIN"); cov != "" {
		b, err := os.ReadFile(cov)
		if err != nil {
			return err
		}
		rt.Run("rm -rf /opt/tmp/cov; mkdir -p /opt/tmp/cov /opt/tmp/covbin")
		if err := rt.Put("/opt/tmp/covbin/magitrickled", b, 0o755); err != nil {
			return err
		}
	}
	if pkgPath != "" {
		pkg, err := os.ReadFile(pkgPath)
		if err != nil {
			return err
		}
		if err := rt.Put(pkgOnDisk, pkg, 0o644); err != nil {
			return err
		}
		if out, err := pkgInstall(true); err != nil {
			return fmt.Errorf("package install: %v\n%s", err, out)
		}
		// postinst/post-install enables and starts the service; stop it so tests own the daemon lifecycle.
		stopCmd := initd + " stop 2>/dev/null; "
		if !isEntware {
			stopCmd += initd + " disable 2>/dev/null; "
		}
		rt.Run(stopCmd + "killall magitrickled 2>/dev/null; true")
	}
	rt.MustPut(nil, "/opt/tmp/zone.json", []byte("[]"), 0o644)
	var err2 error
	if helperDNS, err2 = rt.Spawn("helper-dns", "/opt/tmp/helper dns "+upstreamAddr+" /opt/tmp/zone.json"); err2 != nil {
		return err2
	}
	if helperHTTP, err2 = rt.Spawn("helper-http", "/opt/tmp/helper http 127.0.0.1:"+subscribePort+" /opt/tmp/www"); err2 != nil {
		return err2
	}
	time.Sleep(time.Second)
	for _, p := range []*Process{helperDNS, helperHTTP} {
		if p.Exited() {
			return fmt.Errorf("helper exited: %s", p.Log.String())
		}
	}
	return waitSettled(60 * time.Second)
}

// settleAfter makes the test wait, when it is over and everything it started has been torn down, until the router
// stops reacting to what the test did to the interfaces. Call it first in the test: cleanups run in reverse order.
func settleAfter(t *testing.T) {
	t.Cleanup(func() {
		if err := waitSettled(60 * time.Second); err != nil {
			t.Logf("%v", err)
		}
	})
}

// waitSettled waits until netfilter rules and interface addresses stop changing.
func waitSettled(timeout time.Duration) error {
	const snapshot = `(iptables-save; ip6tables-save; ip -o addr | awk '{print $2, $3, $4}') 2>&1 | grep -v '^#' | sed 's/\[[0-9:]*\]//' | md5sum`
	deadline := time.Now().Add(timeout)
	last, stable := "", 0
	for time.Now().Before(deadline) {
		out, err := rt.Run(snapshot)
		if err == nil && out == last {
			if stable++; stable >= 3 {
				return nil
			}
		} else {
			last, stable = out, 0
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("router did not settle within %v", timeout)
}

// DaemonConfig is rendered into config.yaml. Zero values pick test-friendly defaults.
type DaemonConfig struct {
	// Mode is dnsProxy.mode. It defaults to "proxy": the suite feeds answers through the proxy's upstream (the
	// scripted helper DNS), which mode nfqueue does not use. The NFQUEUE path has its own tests (nfqueue_test.go).
	Mode           string
	DisableRemap53 bool
	DisableIPv4    bool
	DisableIPv6    bool
	DisableAAAA    bool // disableDropAAAA: keep AAAA records in responses
	DisableFakePTR bool
	AdditionalTTL  string // e.g. "1h"
	Links          []string
	ShowAll        bool
	Upstream       string // host:port, defaults to the scripted helper DNS
	Auth           bool
	Groups         string // raw YAML list items (already indented under "groups:")
	Subscriptions  string
	LogLevel       string
	FakeIP         string // flow YAML of app.dnsProxy.fakeIP, e.g. "{enabled: true}"; empty leaves the key out
	KeeneticPolicy string // flow YAML of app.keeneticPolicy, e.g. "{enabled: true, policyId: Policy0, mode: include}"
}

func (c DaemonConfig) AppYAML() string {
	if c.AdditionalTTL == "" {
		c.AdditionalTTL = "1h"
	}
	if len(c.Links) == 0 {
		c.Links = []string{lanIface}
	}
	if c.Upstream == "" {
		c.Upstream = upstreamAddr
	}
	if c.LogLevel == "" {
		c.LogLevel = "debug"
	}
	if c.Mode == "" {
		c.Mode = "proxy"
	}
	fakeIP := ""
	if c.FakeIP != "" {
		fakeIP = "    fakeIP: " + c.FakeIP + "\n"
	}
	keeneticPolicy := ""
	if c.KeeneticPolicy != "" {
		keeneticPolicy = "  keeneticPolicy: " + c.KeeneticPolicy + "\n"
	}
	host, port, _ := strings.Cut(c.Upstream, ":")
	var links strings.Builder
	for _, l := range c.Links {
		fmt.Fprintf(&links, "    - %s\n", l)
	}
	return fmt.Sprintf(`configVersion: 0.7.0
app:
  httpWeb:
    enabled: true
    auth:
      enabled: %t
    host:
      address: "[::]"
      port: 8080
    skin: default
  dnsProxy:
    mode: %s
    host:
      address: "[::]"
      port: 3553
    upstream:
      address: %s
      port: %s
    disableRemap53: %t
    disableFakePTR: %t
    disableDropAAAA: %t
    maxIdleConns: 10
    maxConcurrent: 100
    timeout: 5s
%s  netfilter:
    iptables:
      chainPrefix: MT_
    ipset:
      tablePrefix: mt_
      additionalTTL: %s
    disableIPv4: %t
    disableIPv6: %t
    startMarkTableIndex: 1298229097
  link:
%s  showAllInterfaces: %t
  logLevel: %s
`, c.Auth, c.Mode, host, port, c.DisableRemap53, c.DisableFakePTR, c.DisableAAAA, fakeIP+keeneticPolicy, c.AdditionalTTL, c.DisableIPv4, c.DisableIPv6,
		links.String(), c.ShowAll, c.LogLevel)
}

func (c DaemonConfig) rulesBodyYAML() string {
	groups := c.Groups
	if groups == "" {
		groups = "[]"
	} else {
		groups = "\n" + groups
	}
	subs := c.Subscriptions
	if subs == "" {
		subs = "[]"
	} else {
		subs = "\n" + subs
	}
	return fmt.Sprintf("groups: %s\nsubscriptions: %s\n", groups, subs)
}

func (c DaemonConfig) RulesYAML() string {
	return "configVersion: 0.7.0\n" + c.rulesBodyYAML()
}

func (c DaemonConfig) YAML() string {
	return c.AppYAML() + c.rulesBodyYAML()
}

// Daemon is a magitrickled process started by a test with its output captured.
type Daemon struct {
	*Process
	t         testing.TB
	logOffset int
}

var (
	sharedDaemon     *Process
	sharedDaemonYAML string
)

func stopSharedDaemon() {
	if sharedDaemon != nil {
		if !sharedDaemon.Exited() {
			_ = sharedDaemon.Stop(15 * time.Second)
		}
		sharedDaemon = nil
		sharedDaemonYAML = ""
	}
}

// UseDaemon reuses a running daemon with identical config when possible, resetting mutable state
// (groups, subscriptions, DNS journal capture, upstream zone) through the API between tests.
// Use StartDaemon instead for tests that stop/kill/restart the daemon or assert on config.yaml.
func UseDaemon(t testing.TB, cfg DaemonConfig) *Daemon {
	t.Helper()
	yaml := cfg.YAML()
	if sharedDaemon != nil && !sharedDaemon.Exited() && sharedDaemonYAML == yaml {
		api.OK(t, "PUT", "/groups", map[string]any{"groups": []Group{}}, nil)
		api.OK(t, "PUT", "/subscriptions?save=false", map[string]any{"subscriptions": []Subscription{}}, nil)
		api.OK(t, "PUT", "/system/dns/capture", map[string]bool{"enabled": false}, nil)
		SetZone(t)
		d := &Daemon{Process: sharedDaemon, t: t, logOffset: len(sharedDaemon.Log.String())}
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("---- magitrickled output ----\n%s", d.Output())
			}
		})
		return d
	}

	StopAll(t)
	rt.Run("rm -rf /tmp/magitrickle/dns-cache.gob " + subCacheDir)
	rt.MustPut(t, configPath, []byte(cfg.AppYAML()), 0o644)
	rt.MustPut(t, rulesPath, []byte(cfg.RulesYAML()), 0o644)
	d := spawnDaemonInternal(t, "", yaml, false)
	sharedDaemon = d.Process
	sharedDaemonYAML = yaml
	return d
}

// Start writes the config, starts the daemon and waits until the HTTP API answers.
func StartDaemon(t testing.TB, cfg DaemonConfig) *Daemon {
	t.Helper()
	StopAll(t)
	rt.Run("rm -rf /tmp/magitrickle/dns-cache.gob " + subCacheDir)
	appYAML := cfg.AppYAML()
	rt.MustPut(t, configPath, []byte(appYAML), 0o644)
	rt.MustPut(t, rulesPath, []byte(cfg.RulesYAML()), 0o644)
	return spawnDaemonInternal(t, "", appYAML, true)
}

func StartDaemonRaw(t testing.TB, yaml string) *Daemon {
	t.Helper()
	StopAll(t)
	// Clear persisted tmpfs DNS cache and split files so raw monolithic YAML is loaded directly.
	rt.Run("rm -rf /tmp/magitrickle/dns-cache.gob " + configPath + ".bak " + rulesPath + " " + subCacheDir)
	rt.MustPut(t, configPath, []byte(yaml), 0o644)
	return spawnDaemonInternal(t, "", yaml, true)
}

// Restart starts the daemon again with the config left on disk.
func Restart(t testing.TB) *Daemon {
	t.Helper()
	StopAll(t)
	return spawnDaemon(t)
}

func spawnDaemon(t testing.TB) *Daemon {
	t.Helper()
	return spawnDaemonInternal(t, "", "", true)
}

// spawnDaemonWith starts the daemon with extra `env` arguments (e.g. "PATH=...").
func spawnDaemonWith(t testing.TB, envArgs string) *Daemon {
	t.Helper()
	return spawnDaemonInternal(t, envArgs, "", true)
}

func spawnDaemonInternal(t testing.TB, envArgs, cfgYAML string, stopOnCleanup bool) *Daemon {
	t.Helper()
	cmd := daemonBin
	if os.Getenv("E2E_COVER_BIN") != "" {
		// Coverage build uploaded by provision; counters are flushed on a clean exit into /opt/tmp/cov.
		cmd = "env GOCOVERDIR=/opt/tmp/cov /opt/tmp/covbin/magitrickled"
	}
	if envArgs != "" {
		cmd = "env " + envArgs + " " + cmd
	}
	p, err := rt.Spawn("magitrickled", cmd)
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{Process: p, t: t}
	t.Cleanup(func() {
		if stopOnCleanup && !p.Exited() {
			_ = p.Stop(15 * time.Second)
		}
		if t.Failed() {
			t.Logf("---- magitrickled output ----\n%s", d.Output())
		}
	})
	WaitFor(t, 20*time.Second, "magitrickle API", func() bool {
		if p.Exited() {
			t.Fatalf("daemon exited early:\n%s", stripANSI(p.Log.String()))
		}
		code, _, err := api.Do("GET", "/groups", nil)
		return err == nil && (code == 200 || code == 401) // 401: auth enabled
	})
	// The API answers before DNS interception and routing are up; a change made in between would be accepted
	// without touching iptables and applied only when routing starts. The line is logged at info level.
	if cfgYAML == "" {
		cfgYAML, _ = rt.Run("cat " + configPath) // may be missing: the daemon then starts with defaults
	}
	if logsInfo(cfgYAML) {
		d.WaitLog(`service started`, 20*time.Second)
	}
	return d
}

var logLevelRe = regexp.MustCompile(`(?m)^\s*logLevel:\s*(\S*)`)

// logsInfo reports whether a daemon with config cfg logs at info level (an unknown or absent level means info).
func logsInfo(cfg string) bool {
	m := logLevelRe.FindStringSubmatch(cfg)
	if m == nil {
		return true
	}
	switch m[1] {
	case "warn", "error", "fatal", "panic", "disabled":
		return false
	}
	return true
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

// Output returns the daemon's log (since this test started) without color codes.
func (d *Daemon) Output() string {
	raw := d.Log.String()
	if d.logOffset > 0 && d.logOffset <= len(raw) {
		raw = raw[d.logOffset:]
	}
	return stripANSI(raw)
}

// WaitLog waits until the daemon output matches the regexp.
func (d *Daemon) WaitLog(pattern string, timeout time.Duration) {
	d.t.Helper()
	re := regexp.MustCompile(pattern)
	WaitFor(d.t, timeout, "log line /"+pattern+"/", func() bool { return re.MatchString(d.Output()) })
}

// CountLog counts matches of the regexp in the output.
func (d *Daemon) CountLog(pattern string) int {
	return len(regexp.MustCompile(pattern).FindAllString(d.Output(), -1))
}

// StopAll stops any running daemon (including ones started by init.d).
func StopAll(t testing.TB) {
	t.Helper()
	stopSharedDaemon()
	if _, err := rt.Run("if pidof magitrickled >/dev/null 2>&1; then " + initd + " stop >/dev/null 2>&1; killall magitrickled 2>/dev/null; for i in 1 2 3 4 5 6 7 8 9 10; do pidof magitrickled >/dev/null || exit 0; sleep 1; done; killall -9 magitrickled; fi"); err != nil {
		t.Logf("stopAll: %v", err)
	}
}

// WaitFor polls less often for minute-long expiry and route checks over SSH.
func WaitFor(t testing.TB, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	interval := 250 * time.Millisecond
	if timeout >= time.Minute {
		interval = time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(min(interval, time.Until(deadline)))
	}
}
