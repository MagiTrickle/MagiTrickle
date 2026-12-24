package magitrickle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"magitrickle/app"
	"magitrickle/constant"
	"magitrickle/models"
	"magitrickle/utils/dnsMITMProxy"

	"github.com/miekg/dns"
	"github.com/vishvananda/netlink"
	"go.yaml.in/yaml/v2"
)

func dnsSettingsTestApp() *App {
	a := &App{}
	cfg := constant.DefaultAppConfig
	a.config.Store(&cfg)
	return a
}

func TestDNSProxySettingsRevisionNormalizationAndPersistenceFailure(t *testing.T) {
	a := dnsSettingsTestApp()
	before := a.DNSProxyStatus()
	wanted := models.DNSProxyInterceptionSettings{InterceptAll: true, InterceptExclude: []string{"192.0.2.129/24", "192.0.2.0/24"}}
	status, err := a.SetDNSProxySettings(context.Background(), wanted, before.Revision)
	var applyErr *app.DNSProxyApplyError
	if !errors.As(err, &applyErr) || applyErr.Code != "PERSISTENCE_FAILED" || !applyErr.Applied {
		t.Fatalf("failed persistence = %+v, %v", status, err)
	}
	if !status.Settings.InterceptAll || !reflect.DeepEqual(status.Settings.InterceptExclude, []string{"192.0.2.0/24"}) || status.Revision == before.Revision {
		t.Fatalf("status=%+v", status)
	}
	status.Settings.InterceptExclude[0] = "0.0.0.0/0"
	if a.cfg().DNSProxy.InterceptExclude[0] != "192.0.2.0/24" {
		t.Fatal("status exposes mutable configuration")
	}
	_, err = a.SetDNSProxySettings(context.Background(), models.DNSProxyInterceptionSettings{}, before.Revision)
	if !errors.Is(err, app.ErrDNSProxyRevision) || !a.cfg().DNSProxy.InterceptAll {
		t.Fatal("stale form changed config")
	}
	current := a.DNSProxyStatus()
	_, err = a.SetDNSProxySettings(context.Background(), models.DNSProxyInterceptionSettings{InterceptExclude: []string{"dns.local"}}, current.Revision)
	if !errors.Is(err, app.ErrDNSProxyInvalid) || a.DNSProxyStatus().Revision != current.Revision {
		t.Fatal("invalid source changed config")
	}
}

func TestDNSProxyInterceptionModeSelection(t *testing.T) {
	for _, tc := range []struct {
		mode          string
		all, disabled bool
		want          string
	}{
		{"", false, false, "auto"}, {"auto", true, false, "proxy"}, {"auto", false, true, "proxy"},
		{"nfqueue", true, false, "nfqueue"}, {"proxy", true, false, "proxy"},
	} {
		if got := dnsInterceptionMode(models.AppConfigDNSProxy{Mode: tc.mode, InterceptAll: tc.all, DisableRemap53: tc.disabled}); got != tc.want {
			t.Fatalf("%+v -> %s", tc, got)
		}
	}
}

func TestDNSProxySettingsRuntimeRollback(t *testing.T) {
	for _, failure := range []string{"start", "stop", "rollback", "rollback-pending", "success"} {
		t.Run(failure, func(t *testing.T) {
			a := dnsSettingsTestApp()
			d := &a.dnsControl
			d.ctx = context.Background()
			d.ready = true
			// No receiver is running yet, just as after Start marks DNS ready
			// but before its main select begins consuming fatal errors.
			d.errChan = make(chan error, 1)
			rollbackFailure := failure == "rollback" || failure == "rollback-pending"
			pendingErr := errors.New("earlier fatal error")
			launchErr := errors.New("bind failed")
			if failure == "rollback-pending" {
				d.errChan <- pendingErr
			}
			stopped, launches := 0, 0
			d.run = &dnsInterceptionRun{mode: "nfqueue", stop: func() error {
				stopped++
				if failure == "stop" {
					return errors.New("netfilter remove failed")
				}
				return nil
			}}
			d.launch = func(_ context.Context, _ chan error, cfg models.AppConfig, _ []netlink.Addr) (*dnsInterceptionRun, error) {
				launches++
				if rollbackFailure || (failure == "start" && cfg.DNSProxy.InterceptAll) {
					return nil, launchErr
				}
				mode := "nfqueue"
				if cfg.DNSProxy.InterceptAll {
					mode = "proxy"
				}
				return &dnsInterceptionRun{mode: mode, stop: func() error { return nil }}, nil
			}
			before := a.DNSProxyStatus()
			status, err := a.SetDNSProxySettings(context.Background(), models.DNSProxyInterceptionSettings{InterceptAll: true}, before.Revision)
			var apply *app.DNSProxyApplyError
			if !errors.As(err, &apply) {
				t.Fatalf("expected structured error, got %v", err)
			}
			if stopped != 1 {
				t.Fatalf("stops=%d", stopped)
			}
			if failure == "success" {
				if apply.Code != "PERSISTENCE_FAILED" || !apply.Applied || status.Runtime.Mode != "proxy" || !status.Settings.InterceptAll {
					t.Fatalf("new active runtime not reported: %+v %+v", status, apply)
				}
			} else {
				if apply.Applied || status.Settings.InterceptAll || status.Revision != before.Revision {
					t.Fatalf("failed apply published config: %+v %+v", status, apply)
				}
				if rollbackFailure {
					if apply.Code != "ROLLBACK_FAILED" || status.Runtime.Mode != "stopped" || d.ready {
						t.Fatal("rollback failure hidden")
					}
					wantFatal := launchErr
					if failure == "rollback-pending" {
						wantFatal = pendingErr
					}
					select {
					case fatal := <-d.errChan:
						if !errors.Is(fatal, wantFatal) {
							t.Fatalf("pending fatal error = %v, want %v", fatal, wantFatal)
						}
					default:
						t.Fatal("fatal error was lost before the main consumer started")
					}
				} else if apply.Code != "APPLY_FAILED" || status.Runtime.Mode != "nfqueue" {
					t.Fatal("previous runtime not restored")
				}
			}
			select {
			case fatal := <-d.errChan:
				t.Fatalf("unexpected extra fatal error: %v", fatal)
			default:
			}
			if launches < 1 {
				t.Fatal("lifecycle never restarted")
			}
		})
	}
}

func TestDNSProxyDormantSettingDoesNotRestart(t *testing.T) {
	a := dnsSettingsTestApp()
	c := *a.cfg()
	c.DNSProxy.Mode = "nfqueue"
	a.config.Store(&c)
	a.dnsControl.run = &dnsInterceptionRun{mode: "nfqueue", stop: func() error { t.Fatal("dormant change stopped interception"); return nil }}
	status, err := a.SetDNSProxySettings(context.Background(), models.DNSProxyInterceptionSettings{InterceptAll: true, InterceptExclude: []string{"192.0.2.2"}}, a.DNSProxyStatus().Revision)
	var apply *app.DNSProxyApplyError
	if !errors.As(err, &apply) || !apply.Applied || status.Runtime.Mode != "nfqueue" || !status.Settings.InterceptAll {
		t.Fatalf("dormant status=%+v err=%v", status, err)
	}
}

func TestDNSProxyInterceptionYAMLRoundTrip(t *testing.T) {
	for _, all := range []bool{false, true} {
		cfg := constant.DefaultAppConfig
		cfg.DNSProxy.InterceptAll = all
		cfg.DNSProxy.InterceptExclude = []string{"192.0.2.2", "2001:db8::/64"}
		var out bytes.Buffer
		if err := writeConfigYAML(&out, "0.9.0", &cfg, nil, nil); err != nil {
			t.Fatal(err)
		}
		var decoded models.Config
		if err := yaml.Unmarshal(out.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decoded.App.DNSProxy, cfg.DNSProxy) {
			t.Fatalf("round trip=%+v", decoded.App.DNSProxy)
		}
	}
}

func TestDNSInterceptExemptsPinnedUpstream(t *testing.T) {
	cfg := constant.DefaultAppConfig
	cfg.DNSProxy.InterceptAll = true
	cfg.DNSProxy.Upstream.Address = "192.0.2.53"
	cfg.DNSProxy.InterceptExclude = []string{"192.0.2.2"}
	options, proxy, err := dnsInterceptOptions(context.Background(), cfg)
	if err != nil || proxy.Upstream.Address != "192.0.2.53" || !reflect.DeepEqual(options.Sources, []string{"192.0.2.2", "192.0.2.53"}) {
		t.Fatalf("options=%+v proxy=%+v err=%v", options, proxy, err)
	}
	cfg.DNSProxy.Upstream.Address = "::ffff:192.0.2.53"
	options, proxy, err = dnsInterceptOptions(context.Background(), cfg)
	if err != nil || proxy.Upstream.Address != "192.0.2.53" || !reflect.DeepEqual(options.Sources, []string{"192.0.2.2", "192.0.2.53"}) {
		t.Fatal("mapped upstream must exempt its IPv4 source")
	}
	cfg.DNSProxy.Upstream.Address = "127.0.0.1"
	options, _, err = dnsInterceptOptions(context.Background(), cfg)
	if err != nil || !reflect.DeepEqual(options.Sources, []string{"192.0.2.2"}) {
		t.Fatal("loopback upstream should need no source exception")
	}
}

func TestDNSListenersBindFailureReleasesOtherTransport(t *testing.T) {
	occupied, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	proxy := dnsMITMProxy.NewDNSMITMProxy("127.0.0.1:53", 1, 1, constant.DefaultAppConfig.DNSProxy.Timeout)
	_, err = startDNSListeners(context.Background(), make(chan error, 1), proxy, models.AppConfigDNSProxyServer{Address: "127.0.0.1", Port: uint16(port)}, false)
	if err == nil {
		t.Fatal("accepted occupied TCP port")
	}
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatalf("failed TCP bind leaked UDP listener: %v", err)
	}
	udp.Close()
}

func TestDNSListenersReadyServeAndStop(t *testing.T) {
	probe, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	probe.Close()
	proxy := dnsMITMProxy.NewDNSMITMProxy("127.0.0.1:53", 1, 4, time.Second)
	proxy.RequestHook = func(_ net.Addr, req dns.Msg, _ string) (*dns.Msg, *dns.Msg, error) {
		response := new(dns.Msg)
		response.SetReply(&req)
		response.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: req.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.IPv4(192, 0, 2, 9)}}
		return nil, response, nil
	}
	stop, err := startDNSListeners(context.Background(), make(chan error, 1), proxy, models.AppConfigDNSProxyServer{Address: "[::]", Port: uint16(port)}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for _, network := range []string{"udp", "tcp"} {
		for _, host := range []string{"127.0.0.1", "::1"} {
			request := new(dns.Msg)
			request.SetQuestion("ready.test.", dns.TypeA)
			response, _, err := (&dns.Client{Net: network, Timeout: time.Second}).Exchange(request, net.JoinHostPort(host, fmt.Sprint(port)))
			if err != nil || len(response.Answer) != 1 {
				t.Fatalf("%s %s after ready: %v", network, host, err)
			}
		}
	}
	stop()
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv6zero, Port: port})
	if err != nil {
		t.Fatalf("stop did not release TCP listener: %v", err)
	}
	listener.Close()
}

func TestDNSProxyFileReloadCannotOverwriteConcurrentApply(t *testing.T) {
	a := dnsSettingsTestApp()
	d := &a.dnsControl
	d.ctx = context.Background()
	d.ready = true
	d.run = &dnsInterceptionRun{mode: "nfqueue", stop: func() error { return nil }}
	entered, release := make(chan struct{}), make(chan struct{})
	d.launch = func(context.Context, chan error, models.AppConfig, []netlink.Addr) (*dnsInterceptionRun, error) {
		close(entered)
		<-release
		return &dnsInterceptionRun{mode: "proxy", stop: func() error { return nil }}, nil
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("configVersion: 0.9.0\napp:\n  dnsProxy:\n    interceptAll: false\ngroups: []\nsubscriptions: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	applyDone := make(chan error, 1)
	revision := a.DNSProxyStatus().Revision
	go func() {
		_, err := a.SetDNSProxySettings(context.Background(), models.DNSProxyInterceptionSettings{InterceptAll: true}, revision)
		applyDone <- err
	}()
	<-entered
	loadDone := make(chan error, 1)
	go func() { loadDone <- a.loadConfigFile(path) }()
	close(release)
	var persistence *app.DNSProxyApplyError
	if err := <-applyDone; !errors.As(err, &persistence) || !persistence.Applied {
		t.Fatalf("apply failed: %v", err)
	}
	if err := <-loadDone; err == nil {
		t.Fatal("live file reload replaced DNS settings without a restart")
	}
	if status := a.DNSProxyStatus(); !status.Settings.InterceptAll || status.Runtime.Mode != "proxy" {
		t.Fatalf("lost accepted runtime config: %+v", status)
	}
}
