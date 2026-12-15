package main

// B1sTeam LocketGold (Free) — DoH rieng tren may Fly (du phong/chuyen doi
// tu Cloudflare Worker b1steam-dns de giam request cost):
//
//	/fly/dns-query  GET ?dns=BASE64URL | POST dns-message | GET ?name=&type=
//	/health/fly     probe doi chieu IP Fly (giong Worker ban hien tai)
//
// Host trong allow-list (supplementalMatchDomains) -> tra IP FLY_PROXY_IP
// (MITM noi bo). Host ngoai allow-list: duong token theo tai khoan thi forward
// sang ho upstream duoc phan bo co dinh (Google DNS hoac Cloudflare chan ma
// doc 1.1.1.2, gom IPv4+IPv6; loi thi fallback ho con lai + cache RAM 60s);
// duong public /fly khong token van REFUSED (khong phai open resolver).
// Rate limit rieng cho DNS (burst 600, refill 10/s/IP).

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const dohTTL = 60

var dohSuffixHosts = []string{
	".firebaseremoteconfig.googleapis.com",
	".firebaseremoteconfig.google.com",
	".remoteconfig.googleapis.com",
}

func dohWhitelisted(host string) bool {
	h := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(host, ".")))
	if h == "" {
		return false
	}
	for _, d := range supplementalMatchDomains {
		if h == d {
			return true
		}
	}
	for _, suf := range dohSuffixHosts {
		if h == suf[1:] || strings.HasSuffix(h, suf) {
			return true
		}
	}
	return false
}

func dohFlyIPString() string {
	return strings.TrimSpace(os.Getenv("FLY_PROXY_IP"))
}

// Chế độ MITM local qua IPv6 (chỉ bật trên máy nhà bằng LOCAL_MITM_IPV6=1):
// DoH trả thêm bản ghi AAAA = IPv6 toàn cầu hiện tại của chính máy này cho host
// allow-list. iPhone có IPv6 sẽ nối thẳng tới MITM local trên cổng 443; chưa có
// IPv6 hoặc máy nhà chết → bản ghi A (IPv4 local hoặc Fly) vẫn là fallback.
// Địa chỉ đọc từ hệ điều hành theo thời gian thực (cache 15s) nên prefix có đổi
// theo phiên PPPoE cũng tự cập nhật — không cần IP tĩnh hay port-forward IPv4.
// Tự động xoay: thứ tự trả lời là [địa chỉ preferred MỚI NHẤT của Windows,
// địa chỉ ổn định theo MAC] — địa chỉ đầu đổi thì iPhone vẫn còn bản dự phòng.
var (
	localV6Mu         sync.Mutex
	localV6Cache      []string
	localV6Cached     time.Time
	localV6Refreshing bool
)

// localOnlyMode: khi LOCAL_ONLY=1 (chi dat tren may nha), DoH TAM AN duong Fly:
// khong tra ban ghi A tro Fly nua — chi con AAAA tro MITM local. Dung de thu
// nghiem/chuyen doi tam thoi; bo env + restart local la Fly xuat hien lai ngay
// (TTL 60s). Luu y: iPhone chi co IPv4 se fallback DNS nha mang (khong qua MITM).
func localOnlyMode() bool {
	return strings.TrimSpace(os.Getenv("LOCAL_ONLY")) == "1"
}

// localIPv6OnlyMode: chỉ dùng IPv6 (chỉ máy nhà đặt LOCAL_IPV6_ONLY=1). Khi bật:
// KHÔNG bao giờ trả bản ghi A — không Fly, không IPv4 local. Đây là trạng thái
// vận hành chính hiện tại: mọi đường truyền đi qua MITM local theo IPv6; mạng
// không có IPv6 sẽ fallback DNS nhà mạng (không qua MITM) thay vì qua Fly.
func localIPv6OnlyMode() bool {
	return strings.TrimSpace(os.Getenv("LOCAL_IPV6_ONLY")) == "1"
}

// localAutoAllocMode: phân bổ tự động (chỉ máy nhà đặt LOCAL_AUTO_ALLOC=1).
// Khi bật kèm LOCAL_ONLY: Fly chỉ xuất hiện trong đáp án A lúc máy nhà mất cả
// IPv6 lẫn IPv4 local (tự cứu, tránh sập); local khỏe thì Fly vẫn ẩn như cũ.
func localAutoAllocMode() bool {
	return strings.TrimSpace(os.Getenv("LOCAL_AUTO_ALLOC")) == "1"
}

// flyAIncluded quyết định có đưa IPv4 của FLY vào đáp án A hay không (khi máy
// nhà không có IPv4 local — IPv4 local luôn được trả khi bật LOCAL_IPV4).
// Hàm thuần để khóa ma trận bằng unit test. hasV6 = máy nhà còn IPv6 usable.
func flyAIncluded(localOnly, autoAlloc, hasV6 bool) bool {
	if !localOnly {
		return true
	}
	return autoAlloc && !hasV6
}

// localMITMIPv6Addrs: cache 60 giây + stale-while-revalidate.
// Việc hỏi Windows (tiến trình PowerShell) tốn vài trăm ms và KHÔNG BAO GIỜ chạy
// dưới khóa đang giữ của đường trả lời: hết hạn mà còn cache cũ (<5 phút) thì trả
// cache ngay và làm tươi ở goroutine nền (tối đa 1 lần mỗi đợt).
func localMITMIPv6Addrs() []string {
	if strings.TrimSpace(os.Getenv("LOCAL_MITM_IPV6")) != "1" {
		return nil
	}
	localV6Mu.Lock()
	if !localV6Cached.IsZero() && time.Since(localV6Cached) < 60*time.Second {
		defer localV6Mu.Unlock()
		return append([]string(nil), localV6Cache...)
	}
	if len(localV6Cache) > 0 && time.Since(localV6Cached) < 5*time.Minute {
		if !localV6Refreshing {
			localV6Refreshing = true
			go refreshLocalV6()
		}
		defer localV6Mu.Unlock()
		return append([]string(nil), localV6Cache...)
	}
	localV6Mu.Unlock()
	// Không còn gì để trả (lần đầu hoặc cache quá cũ): lấy đồng bộ một lần.
	picked := pickLocalGUAs()
	localV6Mu.Lock()
	defer localV6Mu.Unlock()
	if len(picked) > 0 {
		localV6Cache = picked
	} else {
		localV6Cache = nil
	}
	localV6Cached = time.Now()
	return append([]string(nil), localV6Cache...)
}

func refreshLocalV6() {
	picked := pickLocalGUAs()
	localV6Mu.Lock()
	if len(picked) > 0 {
		localV6Cache = picked
	}
	localV6Cached = time.Now()
	localV6Refreshing = false
	localV6Mu.Unlock()
}

// localMITMIPv6 giữ hợp đồng cũ: địa chỉ đầu tiên (mới nhất) hoặc "".
func localMITMIPv6() string {
	addrs := localMITMIPv6Addrs()
	if len(addrs) == 0 {
		return ""
	}
	return addrs[0]
}

func parseLocalIPv6Addrs() []netip.Addr {
	var out []netip.Addr
	for _, s := range localMITMIPv6Addrs() {
		if addr, err := netip.ParseAddr(s); err == nil && addr.Is6() && !addr.Is4In6() {
			out = append(out, addr)
		}
	}
	return out
}

// pickLocalGUAs: [preferred mới nhất, ổn định theo MAC]. Ưu tiên hỏi Windows
// (Get-NetIPAddress có PreferredLifetime) để luôn lấy địa chỉ mới nhất; lỗi
// (không phải Windows / lệnh hỏng) thì fallback quét interface như cũ.
func pickLocalGUAs() []string {
	if list := pickViaPowerShell(); len(list) > 0 {
		return list
	}
	if one := pickLocalGUA(); one != "" {
		return []string{one}
	}
	return nil
}

func pickViaPowerShell() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	script := `$a = Get-NetIPAddress -AddressFamily IPv6 -ErrorAction SilentlyContinue | Where-Object { $_.IPAddress -like '*:*' -and $_.IPAddress -ne '::1' -and $_.PrefixOrigin -ne 'WellKnown' -and $_.IPAddress -notlike 'fe80:*' -and $_.IPAddress -notlike 'fd*:' -and $_.IPAddress -notlike 'fc*:' }; $new = $a | Where-Object { $_.PreferredLifetime.TotalSeconds -gt 0 } | Sort-Object PreferredLifetime -Descending | Select-Object -First 1 -ExpandProperty IPAddress; $stable = $a | Where-Object { $_.SuffixOrigin -eq 'Link' } | Select-Object -First 1 -ExpandProperty IPAddress; @($new, $stable) | Where-Object { $_ } | Select-Object -Unique`
	out, err := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		return nil
	}
	var list []string
	for _, f := range strings.Fields(string(out)) {
		addr, err := netip.ParseAddr(f)
		if err != nil || !addr.Is6() || addr.Is4In6() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsPrivate() || !addr.IsGlobalUnicast() {
			continue
		}
		list = append(list, addr.String())
	}
	return list
}

func pickLocalGUA() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipnet.IP
		if ip.To4() != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsPrivate() {
			continue
		}
		if ip.IsGlobalUnicast() {
			return ip.String()
		}
	}
	return ""
}

// ---- IPv4 công cộng của máy nhà (đường A song song với AAAA) ----
// Chỉ bật khi LOCAL_IPV4=1 VÀ modem đã forward cổng 443 tới máy này — đặt trước
// lúc forward xong sẽ làm client IPv4 nối vào cổng chưa mở và treo tới timeout.
// Ưu tiên env tĩnh LOCAL_IPV4_ADDR; không đặt thì tự detect qua dịch vụ echo IP
// (cache 5 phút, giữ giá trị cũ tối đa 30 phút khi detect lỗi để tránh sập đáp án).
var (
	localV4Mu         sync.Mutex
	localV4Cache      string
	localV4Cached     time.Time
	localV4Refreshing bool
)

// fetchLocalV4 lấy giá trị IPv4 mới (env tĩnh trước, detect sau) — không khóa.
func fetchLocalV4() string {
	if st := strings.TrimSpace(os.Getenv("LOCAL_IPV4_ADDR")); st != "" {
		if addr, err := netip.ParseAddr(st); err == nil && addr.Is4() && addr.IsGlobalUnicast() {
			return addr.String()
		}
	}
	return detectPublicIPv4()
}

// localPublicIPv4: cache 5 phút + stale-while-revalidate như IPv6 (detect tốn
// thời gian mạng, không bao giờ chặn đường trả lời khi còn cache cũ <30 phút).
func localPublicIPv4() string {
	if strings.TrimSpace(os.Getenv("LOCAL_IPV4")) != "1" {
		return ""
	}
	localV4Mu.Lock()
	if localV4Cache != "" && time.Since(localV4Cached) < 5*time.Minute {
		defer localV4Mu.Unlock()
		return localV4Cache
	}
	if localV4Cache != "" && time.Since(localV4Cached) < 30*time.Minute {
		if !localV4Refreshing {
			localV4Refreshing = true
			go func() {
				if v := fetchLocalV4(); v != "" {
					localV4Mu.Lock()
					localV4Cache = v
					noteLocalV4Fresh()
					localV4Mu.Unlock()
				} else {
					localV4Mu.Lock()
					localV4Refreshing = false
					localV4Mu.Unlock()
				}
			}()
		}
		defer localV4Mu.Unlock()
		return localV4Cache
	}
	localV4Mu.Unlock()
	v := fetchLocalV4()
	localV4Mu.Lock()
	defer localV4Mu.Unlock()
	if v != "" {
		localV4Cache = v
	}
	localV4Cached = time.Now()
	return localV4Cache
}

// noteLocalV4Fresh đánh dấu cache IPv4 vừa làm tươi (gọi khi đang giữ localV4Mu).
func noteLocalV4Fresh() {
	localV4Cached = time.Now()
	localV4Refreshing = false
}

func detectPublicIPv4() string {
	for _, u := range []string{"https://api.ipify.org", "https://www.cloudflare.com/cdn-cgi/trace"} {
		if v := fetchPublicIP(u); v != "" {
			return v
		}
	}
	return ""
}

func fetchPublicIP(u string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return ""
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return ""
	}
	s := string(body)
	if strings.Contains(s, "ip=") { // cloudflare trace: nhiều dòng key=value
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(line, "ip=") {
				s = strings.TrimSpace(strings.TrimPrefix(line, "ip="))
				break
			}
		}
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || !addr.Is4() || !addr.IsGlobalUnicast() {
		return ""
	}
	return addr.String()
}

// dohAAnswer chọn giá trị cho bản ghi A: IPv4 local (khi bật LOCAL_IPV4 và lấy
// được địa chỉ) luôn được trả và thắng Fly — LOCAL_ONLY chỉ ẩn Fly chứ không ẩn
// local. Không có IPv4 local thì Fly xuất hiện theo quy tắc flyAIncluded (song
// song mặc định, hoặc tự cứu khi LOCAL_ONLY nhưng mất IPv6 local).
func dohAAnswer() (string, bool) {
	if localIPv6OnlyMode() {
		return "", false
	}
	if v4 := localPublicIPv4(); v4 != "" {
		return v4, true
	}
	hasV6 := len(localMITMIPv6Addrs()) > 0
	if !flyAIncluded(localOnlyMode(), localAutoAllocMode(), hasV6) {
		return "", false
	}
	return dohFlyIPString(), true
}

func dohAAnswerBytes() ([4]byte, bool) {
	var out [4]byte
	s, ok := dohAAnswer()
	if !ok {
		return out, false
	}
	addr, err := netip.ParseAddr(s)
	if err != nil || !addr.Is4() {
		return out, false
	}
	return addr.As4(), true
}

func dohFlyIPBytes() [4]byte {
	var out [4]byte
	ip := net.ParseIP(dohFlyIPString()).To4()
	if ip != nil {
		copy(out[:], ip)
	}
	return out
}

// ── Cache upstream (key: name|type|class) ──────────────────────────────────

type dohCacheEntry struct {
	resp    []byte
	expires time.Time
}

var (
	dohCacheMu sync.Mutex
	dohCache   = map[string]dohCacheEntry{}
)

func dohCacheGet(key string) []byte {
	dohCacheMu.Lock()
	defer dohCacheMu.Unlock()
	e, ok := dohCache[key]
	if !ok {
		return nil
	}
	if time.Now().After(e.expires) {
		delete(dohCache, key)
		return nil
	}
	out := make([]byte, len(e.resp))
	copy(out, e.resp)
	return out
}

func dohCacheSet(key string, resp []byte) {
	dohCacheMu.Lock()
	defer dohCacheMu.Unlock()
	if len(dohCache) > 8192 {
		now := time.Now()
		for k, e := range dohCache {
			if now.After(e.expires) {
				delete(dohCache, k)
			}
		}
		for len(dohCache) > 4096 {
			for k := range dohCache {
				delete(dohCache, k)
				break
			}
		}
	}
	cp := make([]byte, len(resp))
	copy(cp, resp)
	dohCache[key] = dohCacheEntry{resp: cp, expires: time.Now().Add(dohTTL * time.Second)}
}

// ── Rate limit DNS theo IP (token bucket trong RAM) ───────────────────────

type dohBucket struct {
	tokens float64
	last   time.Time
}

var (
	dohLimitMu sync.Mutex
	dohBuckets = map[string]*dohBucket{}
)

func dohRateAllow(remoteAddr string) bool {
	ip, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		ip = remoteAddr
	}
	dohLimitMu.Lock()
	defer dohLimitMu.Unlock()
	if len(dohBuckets) > 10000 {
		cut := time.Now().Add(-10 * time.Minute)
		for k, b := range dohBuckets {
			if b.last.Before(cut) {
				delete(dohBuckets, k)
			}
		}
	}
	now := time.Now()
	b := dohBuckets[ip]
	if b == nil {
		b = &dohBucket{tokens: 600, last: now}
		dohBuckets[ip] = b
	}
	b.tokens = min(600, b.tokens+now.Sub(b.last).Seconds()*10)
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true
	}
	return false
}

// ── Wire format ─────────────────────────────────────────────────────────────

type dohQuestion struct {
	name  string
	qtype uint16
	class uint16
	end   int // offset sau question section
}

func parseDoHQuestion(msg []byte) (*dohQuestion, error) {
	if len(msg) < 12 {
		return nil, fmt.Errorf("short dns")
	}
	var labels []string
	pos := 12
	for guard := 0; guard < 128; guard++ {
		if pos >= len(msg) {
			return nil, fmt.Errorf("truncated name")
		}
		l := int(msg[pos])
		if l == 0 {
			pos++
			break
		}
		if l&0xc0 == 0xc0 {
			return nil, fmt.Errorf("pointer in question")
		}
		start := pos + 1
		if start+l > len(msg) {
			return nil, fmt.Errorf("label overflow")
		}
		labels = append(labels, string(msg[start:start+l]))
		pos = start + l
	}
	if pos+4 > len(msg) {
		return nil, fmt.Errorf("missing qtype/qclass")
	}
	return &dohQuestion{
		name:  strings.ToLower(strings.Join(labels, ".")),
		qtype: binary.BigEndian.Uint16(msg[pos:]),
		class: binary.BigEndian.Uint16(msg[pos+2:]),
		end:   pos + 4,
	}, nil
}

// buildDoHWireResponse dung HTTP status-200 DNS response tu query goc.
// ip="" nghia la NODATA (ANCOUNT=0).
func buildDoHWireResponse(query []byte, q *dohQuestion, ip [4]byte, hasIP bool) []byte {
	questionBytes := query[12:q.end]
	answerLen := 0
	if hasIP {
		answerLen = 16
	}
	out := make([]byte, 12+len(questionBytes)+answerLen)
	copy(out[0:2], query[0:2])
	flags := uint16(0x8000) // QR
	if len(query) >= 3 && query[2]&0x01 != 0 {
		flags |= 0x0100 // RD copy
	}
	flags |= 0x0080 // RA
	binary.BigEndian.PutUint16(out[2:], flags)
	binary.BigEndian.PutUint16(out[4:], 1) // QDCOUNT
	if hasIP {
		binary.BigEndian.PutUint16(out[6:], 1) // ANCOUNT
	}
	copy(out[12:], questionBytes)
	if hasIP {
		off := 12 + len(questionBytes)
		out[off] = 0xc0
		out[off+1] = 0x0c
		binary.BigEndian.PutUint16(out[off+2:], 1) // TYPE A
		binary.BigEndian.PutUint16(out[off+4:], 1) // CLASS IN
		binary.BigEndian.PutUint32(out[off+6:], dohTTL)
		binary.BigEndian.PutUint16(out[off+10:], 4)
		copy(out[off+12:], ip[:])
	}
	return out
}

// buildDoHWireResponseAAAAList dựng response wire với 1..n bản ghi AAAA
// (thứ tự = mức ưu tiên: phần tử đầu là địa chỉ mới nhất nên iOS thử trước).
func buildDoHWireResponseAAAAList(query []byte, q *dohQuestion, ips []netip.Addr) []byte {
	questionBytes := query[12:q.end]
	out := make([]byte, 12+len(questionBytes)+28*len(ips))
	copy(out[0:2], query[0:2])
	flags := uint16(0x8000) // QR
	if len(query) >= 3 && query[2]&0x01 != 0 {
		flags |= 0x0100 // RD copy
	}
	flags |= 0x0080 // RA
	binary.BigEndian.PutUint16(out[2:], flags)
	binary.BigEndian.PutUint16(out[4:], 1)                // QDCOUNT
	binary.BigEndian.PutUint16(out[6:], uint16(len(ips))) // ANCOUNT
	copy(out[12:], questionBytes)
	off := 12 + len(questionBytes)
	for _, addr := range ips {
		out[off] = 0xc0
		out[off+1] = 0x0c
		binary.BigEndian.PutUint16(out[off+2:], 28) // TYPE AAAA
		binary.BigEndian.PutUint16(out[off+4:], 1)  // CLASS IN
		binary.BigEndian.PutUint32(out[off+6:], dohTTL)
		binary.BigEndian.PutUint16(out[off+10:], 16)
		b := addr.As16()
		copy(out[off+12:], b[:])
		off += 28
	}
	return out
}

func dohJSONHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/dns-json")
	w.Header().Set("Cache-Control", "public, max-age=60, s-maxage=60")
}

// dohBlockedUA chặn client desktop/tool (trình duyệt máy tính, curl,
// script...) — chỉ thiết bị đã cài hồ sơ iOS (Apple CFNetwork/Mobile)
// và probe hệ thống (UA rỗng) mới qua được.
func dohBlockedUA(ua string) bool {
	u := strings.ToLower(ua)
	if u == "" {
		return false
	}
	if strings.Contains(u, "mozilla/") && !strings.Contains(u, "iphone") && !strings.Contains(u, "ipad") && !strings.Contains(u, "ipod") {
		return true
	}
	for _, bad := range []string{"windows nt", "macintosh", "x11;", "cros ", "android", "curl/", "wget", "python-", "go-http-client", "powershell", "postman", "insomnia", "deno/", "node-fetch", "java/", "okhttp", "libwww-perl"} {
		if strings.Contains(u, bad) {
			return true
		}
	}
	return false
}

// ── Pool upstream duoc phan bo theo tai khoan (Google | Cloudflare) ────────
// Cloudflare dung dai chan ma doc 1.1.1.2/1.0.0.2 (IPv6 ::1112/::1002); Google
// 8.8.8.8/8.8.4.4 (IPv6 2001:4860:4860::8888/::8844). JSON API cua Google la
// /resolve (khac /dns-query cua Cloudflare) nen hai map tach rieng — test co
// the ghi de ca hai de tro vao stub server.
var (
	dohWirePools = map[string][]string{
		"cloudflare": {
			"https://1.1.1.2/dns-query",
			"https://1.0.0.2/dns-query",
			"https://[2606:4700:4700::1112]/dns-query",
			"https://[2606:4700:4700::1002]/dns-query",
		},
		"google": {
			"https://8.8.8.8/dns-query",
			"https://8.8.4.4/dns-query",
			"https://[2001:4860:4860::8888]/dns-query",
			"https://[2001:4860:4860::8844]/dns-query",
		},
	}
	dohJSONPools = map[string][]string{
		"cloudflare": {
			"https://1.1.1.2/dns-query",
			"https://1.0.0.2/dns-query",
			"https://[2606:4700:4700::1112]/dns-query",
			"https://[2606:4700:4700::1002]/dns-query",
		},
		"google": {
			"https://8.8.8.8/resolve",
			"https://8.8.4.4/resolve",
			"https://[2001:4860:4860::8888]/resolve",
			"https://[2001:4860:4860::8844]/resolve",
		},
	}
)

// dohStableHash32: FNV-1a 32-bit tren byte UTF-8 — cung thuat toan voi backend
// (lib/dnsalloc) va DoH Worker (dns-resolver) de phan bo khop nhau o moi tang.
func dohStableHash32(s string) uint32 {
	var h uint32 = 0x811c9dc5
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 0x01000193
	}
	return h
}

// dohFamilyForKey: ho upstream co dinh cho 1 khoa phan bo (userId tu token,
// hoac IP client voi token dung chung).
func dohFamilyForKey(key string) string {
	if dohStableHash32("b1steam:dns-alloc:"+key)%2 == 0 {
		return "cloudflare"
	}
	return "google"
}

// dohOrderedEndpoints: thu ho duoc phan bo truoc, ho con lai fallback.
func dohOrderedEndpoints(pools map[string][]string, family string) []string {
	other := "google"
	if family == "google" {
		other = "cloudflare"
	}
	out := append([]string(nil), pools[family]...)
	return append(out, pools[other]...)
}

// dohForwardWire forward nguyen van query wire sang upstream theo ho phan bo.
func dohForwardWire(query []byte, family string) []byte {
	client := &http.Client{Timeout: 3500 * time.Millisecond}
	for _, ep := range dohOrderedEndpoints(dohWirePools, family) {
		ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep, bytes.NewReader(query))
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("Content-Type", "application/dns-message")
		req.Header.Set("Accept", "application/dns-message")
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		cancel()
		if err == nil && resp.StatusCode == http.StatusOK && len(body) >= 12 {
			return body
		}
	}
	return nil
}

// dohForwardJSON truy van upstream JSON API theo ho phan bo, tra nguyen van body.
func dohForwardJSON(name, qtype, family string) []byte {
	client := &http.Client{Timeout: 3500 * time.Millisecond}
	for _, ep := range dohOrderedEndpoints(dohJSONPools, family) {
		ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
		u := ep + "?name=" + encodeQuery(name) + "&type=" + encodeQuery(qtype)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("Accept", "application/dns-json")
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		cancel()
		if err == nil && resp.StatusCode == http.StatusOK && len(body) > 0 {
			return body
		}
	}
	return nil
}

// dohAllocKey tra khoa phan bo upstream tu request:
//   - token theo tai khoan hop le -> userId trong token.
//   - token dung chung DOH_PATH_TOKEN -> IP client (phan bo on dinh theo IP).
//   - duong public /fly khong token -> ("", false): khong phan bo, giu REFUSED.
func dohAllocKey(r *http.Request) (string, bool) {
	tok := r.PathValue("token")
	if tok == "" {
		return "", false
	}
	if uid, ok := dohUserTokenUID(tok); ok {
		return uid, true
	}
	if want := strings.TrimSpace(os.Getenv("DOH_PATH_TOKEN")); want != "" && len(tok) == len(want) && subtle.ConstantTimeCompare([]byte(tok), []byte(want)) == 1 {
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			ip = r.RemoteAddr
		}
		return ip, true
	}
	return "", false
}

// dohTokenOK kiem tra quyen goi DoH:
//   - Token rieng theo tai khoan: <base64url(userId)>.<hmac32> voi
//     DOH_TOKEN_SECRET (backend sinh, local nay kiem chung — khong can DB).
//   - Token dung chung DOH_PATH_TOKEN (ho so tai bang Fly static).
//   - Duong cu /fly/dns-query (ho so da cai truoc day): chi chap nhan khi
//     Host la doh.b1s.id.vn — hostname chinh da cutover sang tunnel local,
//     giu nguyen tuong thich cho may da cai ho so ma khong phai cai lai.
//
// Khong dat secret nao (may Fly production) -> token route tat han 404.
func dohTokenOK(r *http.Request) bool {
	tok := r.PathValue("token")
	if tok != "" {
		if dohUserTokenValid(tok) {
			return true
		}
		if want := strings.TrimSpace(os.Getenv("DOH_PATH_TOKEN")); want != "" && len(tok) == len(want) && subtle.ConstantTimeCompare([]byte(tok), []byte(want)) == 1 {
			return true
		}
	}
	if r.Host == "doh.b1s.id.vn" && (r.URL.Path == "/fly/dns-query" || r.URL.Path == "/health/fly") {
		return true
	}
	return false
}

// dohUserTokenUID kiem chung token theo tai khoan + danh sach chan rieng,
// tra ve userId gia tri khi hop le (de phan bo upstream co dinh theo tai khoan).
func dohUserTokenUID(tok string) (string, bool) {
	secret := strings.TrimSpace(os.Getenv("DOH_TOKEN_SECRET"))
	if secret == "" {
		return "", false
	}
	parts := strings.SplitN(tok, ".", 2)
	if len(parts) != 2 || len(parts[1]) != 32 {
		return "", false
	}
	uidBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", false
	}
	uid := string(uidBytes)
	if uid == "" {
		return "", false
	}
	for _, denied := range strings.Split(os.Getenv("DOH_DENY_USERS"), ",") {
		if strings.TrimSpace(denied) == uid {
			return "", false
		}
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(uid))
	expect := hex.EncodeToString(mac.Sum(nil))[:32]
	if subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expect)) != 1 {
		return "", false
	}
	return uid, true
}

func dohUserTokenValid(tok string) bool {
	_, ok := dohUserTokenUID(tok)
	return ok
}

func handleFlyDNS(w http.ResponseWriter, r *http.Request) {
	if !dohTokenOK(r) {
		http.NotFound(w, r)
		return
	}
	if dohBlockedUA(r.UserAgent()) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"blocked","Status":5}`))
		return
	}
	if !dohRateAllow(r.RemoteAddr) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate_limited","retry_after_seconds":60}`))
		return
	}
	ct := r.Header.Get("Content-Type")
	isWire := r.Method == http.MethodPost || strings.Contains(ct, "dns-message") || r.URL.Query().Get("dns") != ""
	if isWire {
		var query []byte
		var err error
		if r.Method == http.MethodPost {
			query, err = io.ReadAll(io.LimitReader(r.Body, 64<<10))
			if err != nil {
				http.Error(w, "bad body", http.StatusBadRequest)
				return
			}
		} else {
			enc := r.URL.Query().Get("dns")
			query, err = base64.RawURLEncoding.DecodeString(enc)
			if err != nil {
				query, err = base64.RawStdEncoding.DecodeString(enc)
			}
			if err != nil {
				http.Error(w, "invalid base64url", http.StatusBadRequest)
				return
			}
		}
		q, err := parseDoHQuestion(query)
		if err != nil {
			http.Error(w, "invalid query", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		w.Header().Set("Cache-Control", "public, max-age=60, s-maxage=60")
		if dohWhitelisted(q.name) {
			if q.qtype == 28 && q.class == 1 {
				if ips := parseLocalIPv6Addrs(); len(ips) > 0 {
					_, _ = w.Write(buildDoHWireResponseAAAAList(query, q, ips))
					return
				}
			}
			ipBytes, hasIP := dohAAnswerBytes()
			if q.qtype != 1 || q.class != 1 {
				hasIP = false
			}
			_, _ = w.Write(buildDoHWireResponse(query, q, ipBytes, hasIP))
			return
		}
		// Ngoài allow-list:
		//   - Đường token (theo tài khoản/IP): forward sang họ upstream đã phân bổ
		//     (Google hoặc Cloudflare 1.1.1.2, IPv4+IPv6), cache RAM 60s theo họ.
		//   - Đường public /fly không token: REFUSED — tên khác đi DNS nhà mạng.
		if allocKey, useAlloc := dohAllocKey(r); useAlloc {
			family := dohFamilyForKey(allocKey)
			cacheKey := fmt.Sprintf("alloc:%s|%s|%d|%d", family, q.name, q.qtype, q.class)
			if cached := dohCacheGet(cacheKey); cached != nil {
				_, _ = w.Write(cached)
				return
			}
			if resp := dohForwardWire(query, family); resp != nil {
				dohCacheSet(cacheKey, resp)
				_, _ = w.Write(resp)
				return
			}
			servfail := buildDoHWireResponse(query, q, [4]byte{}, false)
			servfail[3] |= 0x02 // RCODE SERVFAIL — mọi upstream đều lỗi
			_, _ = w.Write(servfail)
			return
		}
		refused := buildDoHWireResponse(query, q, [4]byte{}, false)
		refused[3] |= 0x05 // RCODE REFUSED
		_, _ = w.Write(refused)
		return
	}

	// JSON API (?name=&type=)
	name := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(r.URL.Query().Get("name"), ".")))
	qtype := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("type")))
	if qtype == "" {
		qtype = "A"
	}
	if name == "" {
		dohJSONHeaders(w)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"Thiếu tham số name","Status":2}`))
		return
	}
	dohJSONHeaders(w)
	if dohWhitelisted(name) {
		answer := map[string]any{
			"Status": 0, "TC": false, "RD": true, "RA": true, "AD": false, "CD": false,
			"Question": []any{map[string]any{"name": name, "type": qtype}},
			"Answer":   []any{},
			"Comment":  "B1sTeam LocketGold - allow-list host",
		}
		ans := []any{}
		if qtype == "A" || qtype == "ANY" {
			if data, ok := dohAAnswer(); ok {
				ans = append(ans, map[string]any{"name": name, "type": "A", "TTL": dohTTL, "data": data})
			}
		}
		if qtype == "AAAA" || (qtype == "ANY" && localOnlyMode()) {
			for _, s := range localMITMIPv6Addrs() {
				ans = append(ans, map[string]any{"name": name, "type": "AAAA", "TTL": dohTTL, "data": s})
			}
		}
		answer["Answer"] = ans
		_ = json.NewEncoder(w).Encode(answer)
		return
	}
	// Ngoài allow-list: đường token -> forward upstream đã phân bổ (JSON nguyên văn);
	// đường public -> REFUSED (Status 5) — không phải open resolver.
	if allocKey, useAlloc := dohAllocKey(r); useAlloc {
		family := dohFamilyForKey(allocKey)
		cacheKey := fmt.Sprintf("alloc:%s|%s|%s|1", family, name, qtype)
		if cached := dohCacheGet(cacheKey); cached != nil {
			_, _ = w.Write(cached)
			return
		}
		if resp := dohForwardJSON(name, qtype, family); resp != nil {
			dohCacheSet(cacheKey, resp)
			_, _ = w.Write(resp)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Status": 2, "TC": false, "RD": true, "RA": true, "AD": false, "CD": false,
			"Question": []any{map[string]any{"name": name, "type": qtype}},
			"Answer":   []any{},
			"Comment":  "B1sTeam LocketGold - upstream unavailable",
		})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"Status": 5, "TC": false, "RD": true, "RA": true, "AD": false, "CD": false,
		"Question": []any{map[string]any{"name": name, "type": qtype}},
		"Answer":   []any{},
		"Comment":  "B1sTeam LocketGold - allow-list only",
	})
}

func encodeQuery(v string) string {
	return strings.ReplaceAll(strings.ReplaceAll(v, "%", "%25"), "&", "%26")
}

func handleHealthFly(w http.ResponseWriter, r *http.Request) {
	if !dohTokenOK(r) {
		http.NotFound(w, r)
		return
	}
	ip := dohFlyIPString()
	matches := ip != "" && ip != "0.0.0.0" && dohWhitelisted("api.revenuecat.com")
	status := http.StatusOK
	if !matches {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=60, s-maxage=60")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": matches,
		"service": "b1steam-locketgold-mitm",
		"mode":    "doh-fly-probe",
		"detail": map[string]any{
			"host":          "api.revenuecat.com",
			"answerMatches": matches,
			"flyPath":       "doh.b1s.id.vn/fly/dns-query",
		},
		"note": "Probe đối chiếu FLY_PROXY_IP với IP Fly MITM hiện tại.",
	})
}
