package mobile

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"github.com/ugzv/ublockdnsclient/internal/api"
	"github.com/ugzv/ublockdnsclient/internal/config"
	"github.com/ugzv/ublockdnsclient/internal/db"
	"github.com/ugzv/ublockdnsclient/internal/resolver"
	"github.com/ugzv/ublockdnsclient/internal/updater"
)

var (
	GlobalServer  *resolver.Server
	GlobalUpdater *updater.Updater

	mu              sync.Mutex
	opsMu           sync.Mutex
	globalAPIServer *api.Server
	cancelFunc      context.CancelFunc
	isRunning       bool

	activeServer    atomic.Pointer[resolver.Server]
	vpnStartEpochMs atomic.Int64
)

// Start initializes the UblockDNS backend with an auto-generated ephemeral API token.
func Start(dataDir string) {
	StartWithToken(dataDir, "")
}

// StartWithToken initializes the UblockDNS backend and configures the HTTP API
// to require apiToken (an ephemeral per-launch token passed from Android).
func StartWithToken(dataDir string, apiToken string) {
	opsMu.Lock()
	defer opsMu.Unlock()

	apiToken = strings.TrimSpace(apiToken)

	mu.Lock()
	if isRunning {
		if globalAPIServer != nil && apiToken != "" {
			globalAPIServer.SetSessionToken(apiToken)
		}
		mu.Unlock()
		log.Println("Mobile: Backend already running")
		return
	}
	mu.Unlock()

	if apiToken == "" {
		raw := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, raw); err != nil {
			log.Printf("Mobile: Failed to generate session token: %v", err)
			return
		}
		apiToken = hex.EncodeToString(raw)
	}

	log.Printf("Mobile: Starting UblockDNS in %s", dataDir)

	configPath := filepath.Join(dataDir, "config.yaml")
	cfg, err := config.Load(configPath)
	if err != nil || cfg == nil || config.ValidateConfig(cfg) != nil {
		cfg = &config.Config{
			UpstreamDNS: "1.1.1.1:853,8.8.8.8:853",
			ListenAddr:  "127.0.0.1:10053",
		}
	}

	if err := db.InitEncryption(dataDir); err != nil {
		log.Printf("Mobile: Failed to initialize encryption: %v", err)
		return
	}
	if err := db.InitDB(dataDir); err != nil {
		log.Printf("Mobile: Failed to initialize DB: %v", err)
		return
	}

	mu.Lock()

	ctx, cancel := context.WithCancel(context.Background())
	cancelFunc = cancel

	// Initialize GlobalServer BEFORE GlobalUpdater.Start so sync callbacks never race on a nil server.
	srv := resolver.NewServer("127.0.0.1:10053", cfg.GetUpstreamDNS(), nil)
	GlobalServer = srv
	activeServer.Store(srv)

	upd := updater.NewUpdater(dataDir, func() {
		mu.Lock()
		curSrv := GlobalServer
		mu.Unlock()
		if curSrv != nil {
			cfgCopy, err := config.Load(configPath)
			if err == nil && cfgCopy != nil && config.ValidateConfig(cfgCopy) == nil {
				_ = curSrv.ReloadConfig(cfgCopy, dataDir)
			}
		}
	})
	upd.SetCustomURLs(cfg.GetBlocklists())
	GlobalUpdater = upd

	apiSrv := api.NewServer("127.0.0.1:8080", cfg, srv, configPath, upd, "1.0")
	apiSrv.SetAuthDir(dataDir)
	apiSrv.SetSessionToken(apiToken)
	globalAPIServer = apiSrv

	isRunning = true
	mu.Unlock()

	// Start HTTP API server without blocking UI/caller thread.
	go func() {
		if err := apiSrv.Start(); err != nil {
			log.Printf("Mobile: API server error: %v", err)
		}
	}()

	// Load blocklists asynchronously so UI and VpnService start immediately.
	go func() {
		if err := srv.ReloadConfig(cfg, dataDir); err != nil {
			log.Printf("Mobile: Failed to reload config: %v", err)
		}
	}()

	// Start updater AFTER GlobalServer is initialized.
	upd.Start(ctx)

	log.Println("Mobile: Backend successfully initialized")
}

// Stop shuts down the backend gracefully.
func Stop() {
	opsMu.Lock()
	defer opsMu.Unlock()

	mu.Lock()
	cancel := cancelFunc
	srv := GlobalServer
	apiSrv := globalAPIServer
	cancelFunc = nil
	GlobalServer = nil
	GlobalUpdater = nil
	globalAPIServer = nil
	isRunning = false
	activeServer.Store(nil)
	vpnStartEpochMs.Store(0)
	mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if apiSrv != nil {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = apiSrv.Shutdown(shutdownCtx)
		shutdownCancel()
	}
	if srv != nil {
		srv.Close()
	}
	_ = db.CloseDB()
	log.Println("Mobile: Backend stopped")
}

// SyncMaster triggers a blocklist update, to be called by Android's WorkManager.
func SyncMaster() {
	mu.Lock()
	upd := GlobalUpdater
	mu.Unlock()
	if upd != nil {
		upd.SyncMaster()
	}
}

// SetVpnRunning records VPN tunnel start/stop timestamps in epoch milliseconds.
func SetVpnRunning(active bool) {
	if active {
		vpnStartEpochMs.CompareAndSwap(0, time.Now().UnixMilli())
	} else {
		vpnStartEpochMs.Store(0)
	}
}

// GetVpnStartEpochMs returns the epoch millisecond timestamp when VPN protection became active, or 0.
func GetVpnStartEpochMs() int64 {
	return vpnStartEpochMs.Load()
}

var bufPool = sync.Pool{
	New: func() interface{} {
		b := make([]byte, 2048)
		return &b
	},
}

// ProcessPacket takes a raw IPv4 or IPv6 packet from Android's TUN interface,
// parses the UDP payload as a DNS query on port 53, processes it, and returns
// a crafted IPv4 or IPv6 UDP response packet. Returns nil for unsupported/invalid packets.
func ProcessPacket(packet []byte, length int) []byte {
	srv := activeServer.Load()
	if srv == nil || length < 28 || length > len(packet) {
		return nil
	}

	packetData := packet[:length]
	version := packetData[0] >> 4

	switch version {
	case 4:
		return processIPv4Packet(srv, packetData)
	case 6:
		return processIPv6Packet(srv, packetData)
	default:
		return nil
	}
}

func processIPv4Packet(srv *resolver.Server, packetData []byte) []byte {
	ihl := int(packetData[0] & 0x0F)
	if ihl < 5 {
		return nil
	}
	ipHeaderLen := ihl * 4
	if len(packetData) < ipHeaderLen+8 {
		return nil
	}

	totalLen := int(binary.BigEndian.Uint16(packetData[2:4]))
	if totalLen < ipHeaderLen+8 || totalLen > len(packetData) {
		return nil
	}

	// Ignore fragmented IPv4 packets (MF flag or fragment offset != 0)
	flagsFrag := binary.BigEndian.Uint16(packetData[6:8])
	if (flagsFrag & 0x3FFF) != 0 {
		return nil
	}

	if packetData[9] != 17 { // 17 = UDP
		return nil
	}

	srcIP := packetData[12:16]
	dstIP := packetData[16:20]

	udpStart := ipHeaderLen
	srcPort := packetData[udpStart : udpStart+2]
	dstPort := packetData[udpStart+2 : udpStart+4]
	if dstPort[0] != 0 || dstPort[1] != 53 {
		return nil
	}

	udpLen := int(binary.BigEndian.Uint16(packetData[udpStart+4 : udpStart+6]))
	if udpLen < 8 || ipHeaderLen+udpLen > totalLen {
		return nil
	}

	dnsQueryBytes := packetData[udpStart+8 : ipHeaderLen+udpLen]
	respBytes, ok := resolveDNSPayload(srv, dnsQueryBytes)
	if !ok {
		return nil
	}

	respUDPLen := 8 + len(respBytes)
	respPacketLen := ipHeaderLen + respUDPLen
	if respPacketLen > 65535 {
		return nil
	}

	respPacket := make([]byte, respPacketLen)
	copy(respPacket, packetData[:ipHeaderLen])

	// Set Total Length, clear fragmentation flags, set TTL
	binary.BigEndian.PutUint16(respPacket[2:4], uint16(respPacketLen))
	respPacket[6] = 0
	respPacket[7] = 0
	respPacket[8] = 64

	// Swap Source and Destination IPs
	copy(respPacket[12:16], dstIP)
	copy(respPacket[16:20], srcIP)

	// Recompute IPv4 header checksum
	respPacket[10] = 0
	respPacket[11] = 0
	ipChecksum := onesComplementChecksum(respPacket[:ipHeaderLen])
	binary.BigEndian.PutUint16(respPacket[10:12], ipChecksum)

	// Set UDP header and payload
	copy(respPacket[ipHeaderLen:ipHeaderLen+2], dstPort)
	copy(respPacket[ipHeaderLen+2:ipHeaderLen+4], srcPort)
	binary.BigEndian.PutUint16(respPacket[ipHeaderLen+4:ipHeaderLen+6], uint16(respUDPLen))
	respPacket[ipHeaderLen+6] = 0
	respPacket[ipHeaderLen+7] = 0
	copy(respPacket[ipHeaderLen+8:], respBytes)

	// Compute UDPv4 checksum
	udpSum := udpIPv4Checksum(respPacket[12:16], respPacket[16:20], respPacket[ipHeaderLen:])
	binary.BigEndian.PutUint16(respPacket[ipHeaderLen+6:ipHeaderLen+8], udpSum)

	return respPacket
}

func processIPv6Packet(srv *resolver.Server, packetData []byte) []byte {
	const ipv6HeaderLen = 40
	if len(packetData) < ipv6HeaderLen+8 {
		return nil
	}

	payloadLen := int(binary.BigEndian.Uint16(packetData[4:6]))
	if payloadLen < 8 || ipv6HeaderLen+payloadLen > len(packetData) {
		return nil
	}

	nextHeader := packetData[6]
	if nextHeader != 17 { // 17 = UDP
		return nil
	}

	srcIP := packetData[8:24]
	dstIP := packetData[24:40]

	srcPort := packetData[ipv6HeaderLen : ipv6HeaderLen+2]
	dstPort := packetData[ipv6HeaderLen+2 : ipv6HeaderLen+4]
	if dstPort[0] != 0 || dstPort[1] != 53 {
		return nil
	}

	udpLen := int(binary.BigEndian.Uint16(packetData[ipv6HeaderLen+4 : ipv6HeaderLen+6]))
	if udpLen < 8 || udpLen > payloadLen {
		return nil
	}

	dnsQueryBytes := packetData[ipv6HeaderLen+8 : ipv6HeaderLen+udpLen]
	respBytes, ok := resolveDNSPayload(srv, dnsQueryBytes)
	if !ok {
		return nil
	}

	respUDPLen := 8 + len(respBytes)
	if respUDPLen > 65535 {
		return nil
	}

	respPacket := make([]byte, ipv6HeaderLen+respUDPLen)

	// Version 6, Traffic Class 0, Flow Label 0
	respPacket[0] = 0x60
	binary.BigEndian.PutUint16(respPacket[4:6], uint16(respUDPLen))
	respPacket[6] = 17 // Next Header = UDP
	respPacket[7] = 64 // Hop Limit

	// Swap Source and Destination IPv6 addresses
	copy(respPacket[8:24], dstIP)
	copy(respPacket[24:40], srcIP)

	// UDP Header
	copy(respPacket[ipv6HeaderLen:ipv6HeaderLen+2], dstPort)
	copy(respPacket[ipv6HeaderLen+2:ipv6HeaderLen+4], srcPort)
	binary.BigEndian.PutUint16(respPacket[ipv6HeaderLen+4:ipv6HeaderLen+6], uint16(respUDPLen))
	respPacket[ipv6HeaderLen+6] = 0
	respPacket[ipv6HeaderLen+7] = 0
	copy(respPacket[ipv6HeaderLen+8:], respBytes)

	// Mandatory RFC 8200 UDPv6 checksum (0x0000 transmitted as 0xFFFF)
	udpSum := udpIPv6Checksum(respPacket[8:24], respPacket[24:40], respPacket[ipv6HeaderLen:])
	binary.BigEndian.PutUint16(respPacket[ipv6HeaderLen+6:ipv6HeaderLen+8], udpSum)

	return respPacket
}

func resolveDNSPayload(srv *resolver.Server, queryBytes []byte) ([]byte, bool) {
	req := new(dns.Msg)
	if err := req.Unpack(queryBytes); err != nil {
		return nil, false
	}

	resp := srv.ProcessDNSMsg(req)
	if resp == nil {
		return nil, false
	}

	bufPtr := bufPool.Get().(*[]byte)
	defer bufPool.Put(bufPtr)
	buf := (*bufPtr)[:0]

	respBytes, err := resp.PackBuffer(buf)
	if err != nil {
		return nil, false
	}
	out := make([]byte, len(respBytes))
	copy(out, respBytes)
	return out, true
}

func addBytes16Sum(sum uint32, b []byte) uint32 {
	n := len(b)
	for i := 0; i+1 < n; i += 2 {
		sum += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if n%2 == 1 {
		sum += uint32(b[n-1]) << 8
	}
	return sum
}

func foldChecksum(sum uint32) uint16 {
	for sum > 0xffff {
		sum = (sum >> 16) + (sum & 0xffff)
	}
	return ^uint16(sum)
}

func onesComplementChecksum(data []byte) uint16 {
	return foldChecksum(addBytes16Sum(0, data))
}

func udpIPv4Checksum(srcIP, dstIP, udpSegment []byte) uint16 {
	var sum uint32
	sum = addBytes16Sum(sum, srcIP)
	sum = addBytes16Sum(sum, dstIP)
	sum += 17 // Protocol UDP
	sum += uint32(len(udpSegment))
	sum = addBytes16Sum(sum, udpSegment)
	csum := foldChecksum(sum)
	if csum == 0 {
		return 0xffff
	}
	return csum
}

func udpIPv6Checksum(srcIP, dstIP, udpSegment []byte) uint16 {
	var sum uint32
	sum = addBytes16Sum(sum, srcIP)
	sum = addBytes16Sum(sum, dstIP)
	udpLen := uint32(len(udpSegment))
	sum += udpLen >> 16
	sum += udpLen & 0xffff
	sum += 17 // Next Header = UDP
	sum = addBytes16Sum(sum, udpSegment)
	csum := foldChecksum(sum)
	if csum == 0 {
		return 0xffff
	}
	return csum
}

func toInt(v interface{}) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case int32:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func GetNotificationText() string {
	srv := activeServer.Load()
	if srv == nil {
		return "Starting..."
	}
	stats := srv.GetStats(24)
	if stats == nil {
		return "Blocking trackers and ads locally"
	}

	total, okTotal := toInt(stats["total_queries"])
	blocked, okBlocked := toInt(stats["blocked"])
	if !okTotal || !okBlocked || total == 0 {
		return "Blocking trackers and ads locally"
	}

	txt := fmt.Sprintf("%d Queries | %d Blocked", total, blocked)
	if topB, ok := stats["top_blocked"].([]resolver.DomainCount); ok && len(topB) > 0 {
		txt += "\nBlocked: "
		for i, v := range topB {
			if i > 0 {
				txt += ", "
			}
			txt += v.Domain
			if i >= 2 {
				break
			}
		}
	}
	return txt
}
