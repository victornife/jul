//go:build ignore

// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// fault-dnsd is a tiny authoritative DNS responder for #422 DNS fault evidence.
// It answers A queries for one decoy name and is meant to run on 127.0.0.1:53
// inside an unshared network namespace, never on a shared resolver.
//
// Its behavior is read from -state on every query, so a harness flips modes
// with a file write instead of a restart:
//
//	ok 127.0.0.2,127.0.0.3   answer with these A records (TTL -ttl)
//	empty                     answer NOERROR with no records
//	servfail                  answer SERVFAIL
//	nxdomain                  answer NXDOMAIN
//	drop                      read the query and never answer (resolver timeout)
//
// Every query is appended to -log as "unix_ms qtype mode", which is the query
// load evidence (queries per refresh, retries during failure).
//
//	go run scripts/fault-dnsd.go -name jul-decoy.test -state /tmp/dns.state -log /tmp/dns.log
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:53", "UDP listen address")
	name := flag.String("name", "jul-decoy.test", "decoy name answered")
	state := flag.String("state", "", "mode file (see package doc)")
	queryLog := flag.String("log", "", "query log file")
	ttl := flag.Uint("ttl", 5, "TTL of answers, seconds")
	srvPort := flag.Uint("srv-port", 0, "also answer _jul._tcp.<name> SRV queries at this port")
	flag.Parse()
	if *srvPort > 65535 {
		log.Fatal("invalid SRV port")
	}

	fqdn, err := dnsmessage.NewName(strings.TrimSuffix(*name, ".") + ".")
	if err != nil {
		log.Fatal(err)
	}
	srvName, err := dnsmessage.NewName("_jul._tcp." + fqdn.String())
	if err != nil && *srvPort != 0 {
		log.Fatal(err)
	}
	pc, err := net.ListenPacket("udp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	go func() {
		<-ctx.Done()
		_ = pc.Close()
	}()
	var lf *os.File
	if *queryLog != "" {
		if lf, err = os.OpenFile(*queryLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
			log.Fatal(err)
		}
	}
	fmt.Println(pc.LocalAddr())
	var mu sync.Mutex
	buf := make([]byte, 1500)
	for {
		n, peer, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Fatal(err)
		}
		var p dnsmessage.Parser
		hdr, err := p.Start(buf[:n])
		if err != nil {
			continue
		}
		q, err := p.Question()
		if err != nil {
			continue
		}
		name := strings.ToLower(q.Name.String())
		base := strings.ToLower(fqdn.String())
		isBase := name == base
		isSRV := *srvPort > 0 && strings.EqualFold(name, srvName.String())
		node, nodeErr := netip.ParseAddr(strings.ReplaceAll(strings.TrimSuffix(name, "."+base), "-", "."))
		isNode := *srvPort > 0 && strings.HasSuffix(name, "."+base) && nodeErr == nil && node.Is4() && node.IsLoopback()
		mode, ips := readState(*state)
		if isNode {
			mode = "node"
		}
		if lf != nil {
			mu.Lock()
			fmt.Fprintf(lf, "%d %s %s\n", time.Now().UnixMilli(), q.Type, mode)
			mu.Unlock()
		}
		if mode == "drop" {
			continue
		}
		resp := dnsmessage.Message{
			Header:    dnsmessage.Header{ID: hdr.ID, Response: true, Authoritative: true, RecursionDesired: hdr.RecursionDesired},
			Questions: []dnsmessage.Question{q},
		}
		answer := func(typ dnsmessage.Type, body dnsmessage.ResourceBody) {
			resp.Answers = append(resp.Answers, dnsmessage.Resource{
				Header: dnsmessage.ResourceHeader{Name: q.Name, Type: typ, Class: dnsmessage.ClassINET, TTL: uint32(*ttl)},
				Body:   body,
			})
		}
		switch {
		case mode == "servfail":
			resp.RCode = dnsmessage.RCodeServerFailure
		case mode == "nxdomain" || !isBase && !isSRV && !isNode:
			resp.RCode = dnsmessage.RCodeNameError
		case isBase && q.Type == dnsmessage.TypeA:
			for _, ip := range ips {
				answer(dnsmessage.TypeA, &dnsmessage.AResource{A: ip.As4()})
			}
		case isSRV && q.Type == dnsmessage.TypeSRV:
			for _, ip := range ips {
				label := strings.ReplaceAll(ip.String(), ".", "-")
				target, err := dnsmessage.NewName(label + "." + base)
				if err == nil {
					answer(dnsmessage.TypeSRV, &dnsmessage.SRVResource{Target: target, Port: uint16(*srvPort), Weight: 1})
				}
			}
		case isNode && q.Type == dnsmessage.TypeA:
			answer(dnsmessage.TypeA, &dnsmessage.AResource{A: node.As4()})
		}
		// AAAA and other types for the decoy get NOERROR with no answers.
		out, err := resp.Pack()
		if err != nil {
			continue
		}
		_, _ = pc.WriteTo(out, peer)
	}
}

func readState(path string) (string, []netip.Addr) {
	if path == "" {
		return "servfail", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "servfail", nil
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return "servfail", nil
	}
	mode := fields[0]
	var ips []netip.Addr
	if mode == "ok" && len(fields) > 1 {
		for _, s := range strings.Split(fields[1], ",") {
			if a, err := netip.ParseAddr(s); err == nil && a.Is4() {
				ips = append(ips, a)
			}
		}
	}
	return mode, ips
}
