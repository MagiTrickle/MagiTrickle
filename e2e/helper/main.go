// Command helper runs on the router during E2E tests.
//
//	helper dns  <listen> <zone.json>   scripted upstream DNS server (zone is re-read on every query)
//	helper http <listen> <dir>         static file server for subscription lists
//	helper slowhttp <listen> <dir> <delay-ms>
//	                                   static file server that delays each response
//	helper https <listen> <dir> <cert-out.pem>
//	                                   self-signed HTTPS file server (writes PEM cert for 127.0.0.1)
//	helper flock <path>                holds an exclusive flock until killed (prints LOCKED)
//	helper echo <dev>                  answers every UDP packet arriving on dev with "<dev><-<source address it sees>" (see peer.go)
//	helper ask  <dev> <routerDev> <src> <dst> <count> [dscp] [port]
//	                                   sends a UDP packet to the router as host src behind dev and prints the answer
package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/miekg/dns"
)

// Record is one zone entry: {"name":"a.test","type":"A","value":"192.0.2.1","ttl":60}.
// An entry with type "NXDOMAIN" makes the name answer with rcode NXDOMAIN.
type Record struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
	TTL   uint32 `json:"ttl"`
	// NoFollow keeps the server from chasing a CNAME to its target.
	NoFollow bool `json:"nofollow"`
}

var (
	zoneMu   sync.Mutex
	zoneRaw  []byte
	zoneRecs []Record
)

func loadZone(path string) []Record {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	zoneMu.Lock()
	defer zoneMu.Unlock()
	if bytes.Equal(data, zoneRaw) {
		return zoneRecs
	}
	var zone []Record
	_ = json.Unmarshal(data, &zone)
	zoneRaw = data
	zoneRecs = zone
	return zone
}

func rr(r Record) dns.RR {
	ttl := r.TTL
	if ttl == 0 {
		ttl = 60
	}
	hdr := func(t uint16) dns.RR_Header {
		return dns.RR_Header{Name: dns.Fqdn(r.Name), Rrtype: t, Class: dns.ClassINET, Ttl: ttl}
	}
	switch strings.ToUpper(r.Type) {
	case "A":
		return &dns.A{Hdr: hdr(dns.TypeA), A: net.ParseIP(r.Value).To4()}
	case "AAAA":
		return &dns.AAAA{Hdr: hdr(dns.TypeAAAA), AAAA: net.ParseIP(r.Value)}
	case "CNAME":
		return &dns.CNAME{Hdr: hdr(dns.TypeCNAME), Target: dns.Fqdn(r.Value)}
	case "HTTPS", "SVCB":
		rec, err := dns.NewRR(fmt.Sprintf("%s %d IN %s %s", dns.Fqdn(r.Name), ttl, strings.ToUpper(r.Type), r.Value))
		if err == nil {
			return rec
		}
	}
	return nil
}

func answer(zone []Record, name string, qtype uint16, m *dns.Msg) {
	name = strings.ToLower(dns.Fqdn(name))
	for depth := 0; depth < 8; depth++ {
		var next string
		for _, r := range zone {
			if strings.ToLower(dns.Fqdn(r.Name)) != name {
				continue
			}
			if strings.EqualFold(r.Type, "NXDOMAIN") {
				m.Rcode = dns.RcodeNameError
				return
			}
			rec := rr(r)
			if rec == nil {
				continue
			}
			t := rec.Header().Rrtype
			if t == dns.TypeCNAME {
				m.Answer = append(m.Answer, rec)
				if !r.NoFollow {
					next = strings.ToLower(dns.Fqdn(r.Value))
				}
			} else if t == qtype {
				m.Answer = append(m.Answer, rec)
			}
		}
		if next == "" {
			return
		}
		name = next
	}
}

func generateSelfSignedCert() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tlsCert, certPEM, nil
}

func runFlock(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	fmt.Println("LOCKED")
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	return nil
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "flock" {
		if err := runFlock(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, "helper flock:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 5 && os.Args[1] == "https" {
		cert, certPEM, err := generateSelfSignedCert()
		if err != nil {
			fmt.Fprintln(os.Stderr, "helper https cert:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(os.Args[4], certPEM, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "helper https write cert:", err)
			os.Exit(1)
		}
		ln, err := tls.Listen("tcp", os.Args[2], &tls.Config{Certificates: []tls.Certificate{cert}})
		if err != nil {
			fmt.Fprintln(os.Stderr, "helper https listen:", err)
			os.Exit(1)
		}
		fmt.Println("READY")
		fmt.Fprintln(os.Stderr, "helper https:", http.Serve(ln, http.FileServer(http.Dir(os.Args[3]))))
		os.Exit(1)
	}
	if len(os.Args) == 5 && os.Args[1] == "slowhttp" {
		ms, err := strconv.Atoi(os.Args[4])
		if err != nil || ms < 0 {
			fmt.Fprintln(os.Stderr, "helper slowhttp: invalid delay")
			os.Exit(2)
		}
		fs := http.FileServer(http.Dir(os.Args[3]))
		ln, err := net.Listen("tcp", os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, "helper slowhttp listen:", err)
			os.Exit(1)
		}
		fmt.Println("READY")
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Println("HIT")
			time.Sleep(time.Duration(ms) * time.Millisecond)
			fs.ServeHTTP(w, r)
		})
		fmt.Fprintln(os.Stderr, "helper slowhttp:", http.Serve(ln, h))
		os.Exit(1)
	}
	if len(os.Args) == 3 && os.Args[1] == "echo" {
		fmt.Fprintln(os.Stderr, "helper echo:", echo(os.Args[2]))
		os.Exit(1)
	}
	if len(os.Args) >= 7 && len(os.Args) <= 9 && os.Args[1] == "ask" {
		count, err := strconv.Atoi(os.Args[6])
		var dscp uint8
		var srcPort uint16
		if err == nil && len(os.Args) >= 8 {
			var v uint64
			v, err = strconv.ParseUint(os.Args[7], 10, 8)
			if err == nil && v > 63 {
				err = fmt.Errorf("dscp %d out of range 0..63", v)
			}
			dscp = uint8(v)
		}
		if err == nil && len(os.Args) == 9 {
			var v uint64
			v, err = strconv.ParseUint(os.Args[8], 10, 16)
			if err == nil && v == 0 {
				err = fmt.Errorf("port %d out of range 1..65535", v)
			}
			srcPort = uint16(v)
		}
		if err == nil {
			err = ask(os.Args[2], os.Args[3], os.Args[4], os.Args[5], count, dscp, srcPort)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "helper ask:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: helper dns|http <listen> <zone.json|dir>")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "dns":
		zonePath := os.Args[3]
		h := dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
			m := new(dns.Msg)
			m.SetReply(req)
			m.RecursionAvailable = true
			if len(req.Question) == 1 {
				answer(loadZone(zonePath), req.Question[0].Name, req.Question[0].Qtype, m)
			}
			_ = w.WriteMsg(m)
		})
		errc := make(chan error, 2)
		for _, n := range []string{"udp", "tcp"} {
			srv := &dns.Server{Addr: os.Args[2], Net: n, Handler: h}
			go func() { errc <- srv.ListenAndServe() }()
		}
		fmt.Fprintln(os.Stderr, "helper dns:", <-errc)
		os.Exit(1)
	case "http":
		err := http.ListenAndServe(os.Args[2], http.FileServer(http.Dir(os.Args[3])))
		fmt.Fprintln(os.Stderr, "helper http:", err)
		os.Exit(1)
	}
}
