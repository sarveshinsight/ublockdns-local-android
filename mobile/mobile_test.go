package mobile

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/miekg/dns"
	"github.com/ugzv/ublockdnsclient/internal/db"
	"github.com/ugzv/ublockdnsclient/internal/filtering"
	"github.com/ugzv/ublockdnsclient/internal/resolver"
)

func setupMobileTestServer(t *testing.T, blocked []string) {
	t.Helper()
	dir := t.TempDir()
	if err := db.InitDB(dir); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}

	var eng *filtering.Engine
	if len(blocked) > 0 {
		listPath := filepath.Join(dir, "blocked.txt")
		content := ""
		for _, d := range blocked {
			content += d + "\n"
		}
		if err := os.WriteFile(listPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		var err error
		eng, err = filtering.NewEngine([]string{listPath}, nil, dir)
		if err != nil {
			t.Fatal(err)
		}
	}

	srv := resolver.NewServer("127.0.0.1:0", "127.0.0.1:1", eng)
	mu.Lock()
	GlobalServer = srv
	activeServer.Store(srv)
	mu.Unlock()

	t.Cleanup(func() {
		mu.Lock()
		GlobalServer = nil
		activeServer.Store(nil)
		mu.Unlock()
		srv.Close()
		_ = db.CloseDB()
	})
}

func buildIPv4UDPPacket(srcIP, dstIP net.IP, srcPort, dstPort uint16, payload []byte) []byte {
	udpLen := 8 + len(payload)
	totalLen := 20 + udpLen
	pkt := make([]byte, totalLen)
	pkt[0] = 0x45 // IPv4, IHL=5 (20 bytes)
	binary.BigEndian.PutUint16(pkt[2:4], uint16(totalLen))
	pkt[8] = 64
	pkt[9] = 17 // UDP
	copy(pkt[12:16], srcIP.To4())
	copy(pkt[16:20], dstIP.To4())
	binary.BigEndian.PutUint16(pkt[10:12], onesComplementChecksum(pkt[:20]))

	binary.BigEndian.PutUint16(pkt[20:22], srcPort)
	binary.BigEndian.PutUint16(pkt[22:24], dstPort)
	binary.BigEndian.PutUint16(pkt[24:26], uint16(udpLen))
	copy(pkt[28:], payload)
	binary.BigEndian.PutUint16(pkt[26:28], udpIPv4Checksum(pkt[12:16], pkt[16:20], pkt[20:]))
	return pkt
}

func buildIPv6UDPPacket(srcIP, dstIP net.IP, srcPort, dstPort uint16, payload []byte) []byte {
	udpLen := 8 + len(payload)
	pkt := make([]byte, 40+udpLen)
	pkt[0] = 0x60 // IPv6
	binary.BigEndian.PutUint16(pkt[4:6], uint16(udpLen))
	pkt[6] = 17 // Next Header = UDP
	pkt[7] = 64 // Hop Limit
	copy(pkt[8:24], srcIP.To16())
	copy(pkt[24:40], dstIP.To16())

	binary.BigEndian.PutUint16(pkt[40:42], srcPort)
	binary.BigEndian.PutUint16(pkt[42:44], dstPort)
	binary.BigEndian.PutUint16(pkt[44:46], uint16(udpLen))
	copy(pkt[48:], payload)
	binary.BigEndian.PutUint16(pkt[46:48], udpIPv6Checksum(pkt[8:24], pkt[24:40], pkt[40:]))
	return pkt
}

func TestProcessPacketIPv4RoundTrip(t *testing.T) {
	setupMobileTestServer(t, []string{"ads.ipv4.test"})

	q := new(dns.Msg)
	q.SetQuestion("ads.ipv4.test.", dns.TypeA)
	qBytes, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}

	srcIP := net.ParseIP("10.0.0.2")
	dstIP := net.ParseIP("10.0.0.1")
	pkt := buildIPv4UDPPacket(srcIP, dstIP, 54321, 53, qBytes)

	respPkt := ProcessPacket(pkt, len(pkt))
	if respPkt == nil || len(respPkt) < 28 {
		t.Fatalf("expected valid IPv4 DNS response packet, got %v", respPkt)
	}
	if respPkt[0]>>4 != 4 || respPkt[9] != 17 {
		t.Fatalf("unexpected IPv4 header fields")
	}
	if !net.IP(respPkt[12:16]).Equal(dstIP) || !net.IP(respPkt[16:20]).Equal(srcIP) {
		t.Fatalf("IPv4 addresses were not swapped")
	}
	if onesComplementChecksum(respPkt[:20]) != 0 {
		t.Fatalf("invalid IPv4 header checksum")
	}
	if binary.BigEndian.Uint16(respPkt[20:22]) != 53 || binary.BigEndian.Uint16(respPkt[22:24]) != 54321 {
		t.Fatalf("UDP ports were not swapped")
	}

	respDNS := new(dns.Msg)
	if err := respDNS.Unpack(respPkt[28:]); err != nil {
		t.Fatalf("failed to unpack DNS response: %v", err)
	}
	if respDNS.Id != q.Id || len(respDNS.Answer) != 1 {
		t.Fatalf("unexpected DNS response: %+v", respDNS)
	}
	aRec, ok := respDNS.Answer[0].(*dns.A)
	if !ok || !aRec.A.Equal(net.ParseIP("0.0.0.0")) {
		t.Fatalf("expected 0.0.0.0 block answer, got %v", respDNS.Answer[0])
	}
}

func TestProcessPacketIPv6RoundTripAndMandatoryChecksum(t *testing.T) {
	setupMobileTestServer(t, []string{"ads.ipv6.test"})

	q := new(dns.Msg)
	q.SetQuestion("ads.ipv6.test.", dns.TypeAAAA)
	qBytes, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}

	srcIP := net.ParseIP("fd00:7562:6c6f::2")
	dstIP := net.ParseIP("fd00:7562:6c6f::1")
	pkt := buildIPv6UDPPacket(srcIP, dstIP, 41234, 53, qBytes)

	respPkt := ProcessPacket(pkt, len(pkt))
	if respPkt == nil || len(respPkt) < 48 {
		t.Fatalf("expected valid IPv6 DNS response packet, got %v", respPkt)
	}
	if respPkt[0]>>4 != 6 || respPkt[6] != 17 {
		t.Fatalf("unexpected IPv6 header fields: ver=%d nextHdr=%d", respPkt[0]>>4, respPkt[6])
	}
	payloadLen := int(binary.BigEndian.Uint16(respPkt[4:6]))
	if payloadLen != len(respPkt)-40 {
		t.Fatalf("IPv6 PayloadLength mismatch: header=%d actual=%d", payloadLen, len(respPkt)-40)
	}
	if !net.IP(respPkt[8:24]).Equal(dstIP) || !net.IP(respPkt[24:40]).Equal(srcIP) {
		t.Fatalf("IPv6 addresses were not swapped")
	}
	if binary.BigEndian.Uint16(respPkt[40:42]) != 53 || binary.BigEndian.Uint16(respPkt[42:44]) != 41234 {
		t.Fatalf("UDPv6 ports were not swapped")
	}

	// Mandatory RFC 8200 UDPv6 checksum must be non-zero and validate across pseudo-header + UDP segment
	gotSum := binary.BigEndian.Uint16(respPkt[46:48])
	if gotSum == 0 {
		t.Fatalf("UDPv6 checksum MUST NOT be 0 in IPv6")
	}
	// Verify checksum by summing pseudo-header + entire UDP segment including checksum -> folded ~sum == 0 (or 0xFFFF in edge)
	var verifySum uint32
	verifySum = addBytes16Sum(verifySum, respPkt[8:24])
	verifySum = addBytes16Sum(verifySum, respPkt[24:40])
	udpLen := uint32(len(respPkt) - 40)
	verifySum += udpLen >> 16
	verifySum += udpLen & 0xffff
	verifySum += 17
	verifySum = addBytes16Sum(verifySum, respPkt[40:])
	for verifySum > 0xffff {
		verifySum = (verifySum >> 16) + (verifySum & 0xffff)
	}
	if verifySum != 0xffff {
		t.Fatalf("UDPv6 checksum verification failed: folded sum=0x%04x, want 0xffff", verifySum)
	}

	respDNS := new(dns.Msg)
	if err := respDNS.Unpack(respPkt[48:]); err != nil {
		t.Fatalf("failed to unpack IPv6 DNS response: %v", err)
	}
	if respDNS.Id != q.Id || len(respDNS.Answer) != 1 {
		t.Fatalf("unexpected IPv6 DNS response: %+v", respDNS)
	}
	aaaaRec, ok := respDNS.Answer[0].(*dns.AAAA)
	if !ok || !aaaaRec.AAAA.Equal(net.ParseIP("::")) {
		t.Fatalf("expected :: block AAAA answer, got %v", respDNS.Answer[0])
	}
}

func TestProcessPacketMalformedAndNotificationText(t *testing.T) {
	setupMobileTestServer(t, nil)

	// Invalid IHL < 5 must return nil without panic
	badIHL := make([]byte, 32)
	badIHL[0] = 0x41 // version 4, ihl 1
	if ProcessPacket(badIHL, len(badIHL)) != nil {
		t.Fatalf("expected nil for ihl < 5")
	}

	// Non-53 port must return nil
	nonDNS := buildIPv6UDPPacket(net.ParseIP("::1"), net.ParseIP("::1"), 1234, 443, []byte("hello"))
	if ProcessPacket(nonDNS, len(nonDNS)) != nil {
		t.Fatalf("expected nil for non-port-53 UDPv6 packet")
	}

	// Safe GetNotificationText with 0 queries
	txt := GetNotificationText()
	if txt == "" {
		t.Fatalf("expected non-empty notification text")
	}

	// VpnRunning timestamp helpers
	SetVpnRunning(true)
	if GetVpnStartEpochMs() <= 0 {
		t.Fatalf("expected positive VPN start epoch ms")
	}
	SetVpnRunning(false)
	if GetVpnStartEpochMs() != 0 {
		t.Fatalf("expected 0 after SetVpnRunning(false)")
	}
}
