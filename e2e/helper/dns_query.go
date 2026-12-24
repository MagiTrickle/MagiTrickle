package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/miekg/dns"
)

// dnsQuery runs inside a client namespace, so requests cross real PREROUTING.
func dnsQuery(network, server, name, qtype string) error {
	typeID, ok := dns.StringToType[strings.ToUpper(qtype)]
	if !ok {
		return fmt.Errorf("unknown query type %q", qtype)
	}
	req := new(dns.Msg)
	req.SetQuestion(dns.Fqdn(name), typeID)
	response, _, err := (&dns.Client{Net: network, Timeout: 4 * time.Second}).Exchange(req, server)
	if err != nil {
		return err
	}
	addresses := []string{}
	for _, rr := range response.Answer {
		switch rr := rr.(type) {
		case *dns.A:
			addresses = append(addresses, rr.A.String())
		case *dns.AAAA:
			addresses = append(addresses, rr.AAAA.String())
		}
	}
	out, err := json.Marshal(struct {
		RCode   string   `json:"rcode"`
		Answers []string `json:"answers"`
	}{dns.RcodeToString[response.Rcode], addresses})
	if err != nil {
		return err
	}
	fmt.Println(string(out))
	return nil
}

func forwardingDNS(upstream string) dns.Handler {
	return dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		network := "udp"
		if strings.HasPrefix(w.RemoteAddr().Network(), "tcp") {
			network = "tcp"
		}
		response, _, err := (&dns.Client{Net: network, Timeout: 3 * time.Second}).Exchange(req, upstream)
		if err != nil {
			response = new(dns.Msg)
			response.SetRcode(req, dns.RcodeServerFailure)
		}
		_ = w.WriteMsg(response)
	})
}
