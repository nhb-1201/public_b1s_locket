package main

// B1sTeam LocketGold (Free) — DoH rieng tren may Fly (du phong/chuyen doi
// tu Cloudflare Worker b1steam-dns de giam request cost):
//
//	/fly/dns-query  GET ?dns=BASE64URL | POST dns-message | GET ?name=&type=
//	/health/fly     probe doi chieu IP Fly (giong Worker ban hien tai)
//
// Host trong allow-list (supplementalMatchDomains) -> tra IP FLY_PROXY_IP
// (MITM noi bo). Moi host khac -> forward upstream 1.1.1.1 kem cache RAM
// 60s (ke ca wire). Rate limit rieng cho DNS (burst 600, refill 10/s/IP).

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
	"strings"
	"sync"
	"time"
)

var dohUpstreams = []string{"https://1.1.1.1/dns-query", "https://1.0.0.1/dns-query"}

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
// IPv6 hoặc máy nhà chết → bản ghi A trỏ Fly vẫn là fallback (Happy Eyeballs).
// Địa chỉ đọc từ hệ điều hành theo thời gian thực (cache 15s) nên prefix có đổi
// theo phiên PPPoE cũng tự cập nhật — không cần IP tĩnh hay port-forward IPv4.
var (
	localV6Mu     sync.Mutex
	localV6Cache  string
	localV6Cached time.Time
)

// localOnlyMode: khi LOCAL_ONLY=1 (chi dat tren may nha), DoH TAM AN duong Fly:
// khong tra ban ghi A tro Fly nua — chi con AAAA tro MITM local. Dung de thu
// nghiem/chuyen doi tam thoi; bo env + restart local la Fly xuat hien lai ngay
// (TTL 60s). Luu y: iPhone chi co IPv4 se fallback DNS nha mang (khong qua MITM).
func localOnlyMode() bool {
	return strings.TrimSpace(os.Getenv("LOCAL_ONLY")) == "1"
}

func localMITMIPv6() string {
	if strings.TrimSpace(os.Getenv("LOCAL_MITM_IPV6")) != "1" {
		return ""
	}
	localV6Mu.Lock()
	defer localV6Mu.Unlock()
	if !localV6Cached.IsZero() && time.Since(localV6Cached) < 15*time.Second {
		return localV6Cache
	}
	localV6Cache = pickLocalGUA()
	localV6Cached = time.Now()
	return localV6Cache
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

// buildDoHWireResponseAAAA dựng response wire cho bản ghi AAAA (RDATA 16 byte).
func buildDoHWireResponseAAAA(query []byte, q *dohQuestion, ip [16]byte) []byte {
	questionBytes := query[12:q.end]
	out := make([]byte, 12+len(questionBytes)+28)
	copy(out[0:2], query[0:2])
	flags := uint16(0x8000) // QR
	if len(query) >= 3 && query[2]&0x01 != 0 {
		flags |= 0x0100 // RD copy
	}
	flags |= 0x0080 // RA
	binary.BigEndian.PutUint16(out[2:], flags)
	binary.BigEndian.PutUint16(out[4:], 1) // QDCOUNT
	binary.BigEndian.PutUint16(out[6:], 1) // ANCOUNT
	copy(out[12:], questionBytes)
	off := 12 + len(questionBytes)
	out[off] = 0xc0
	out[off+1] = 0x0c
	binary.BigEndian.PutUint16(out[off+2:], 28) // TYPE AAAA
	binary.BigEndian.PutUint16(out[off+4:], 1)  // CLASS IN
	binary.BigEndian.PutUint32(out[off+6:], dohTTL)
	binary.BigEndian.PutUint16(out[off+10:], 16)
	copy(out[off+12:], ip[:])
	return out
}

func dohForwardWire(ctx context.Context, query []byte) ([]byte, error) {
	var lastErr error
	for _, ep := range dohUpstreams {
		c, cancel := context.WithTimeout(ctx, 4*time.Second)
		req, err := http.NewRequestWithContext(c, http.MethodPost, ep, bytes.NewReader(query))
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("Content-Type", "application/dns-message")
		req.Header.Set("Accept", "application/dns-message")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			lastErr = err
			cancel()
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		cancel()
		if err == nil && resp.StatusCode == http.StatusOK && len(body) >= 12 {
			return body, nil
		}
		lastErr = fmt.Errorf("upstream %d", resp.StatusCode)
	}
	return nil, lastErr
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

// dohUserTokenValid kiem chung token theo tai khoan + danh sach chan rieng.
func dohUserTokenValid(tok string) bool {
	secret := strings.TrimSpace(os.Getenv("DOH_TOKEN_SECRET"))
	if secret == "" {
		return false
	}
	parts := strings.SplitN(tok, ".", 2)
	if len(parts) != 2 || len(parts[1]) != 32 {
		return false
	}
	uidBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	uid := string(uidBytes)
	if uid == "" {
		return false
	}
	for _, denied := range strings.Split(os.Getenv("DOH_DENY_USERS"), ",") {
		if strings.TrimSpace(denied) == uid {
			return false
		}
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(uid))
	expect := hex.EncodeToString(mac.Sum(nil))[:32]
	return subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expect)) == 1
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
				if v6 := localMITMIPv6(); v6 != "" {
					if addr, err := netip.ParseAddr(v6); err == nil && addr.Is6() && !addr.Is4In6() {
						_, _ = w.Write(buildDoHWireResponseAAAA(query, q, addr.As16()))
						return
					}
				}
			}
			hasIP := q.qtype == 1 && q.class == 1 && !localOnlyMode()
			_, _ = w.Write(buildDoHWireResponse(query, q, dohFlyIPBytes(), hasIP))
			return
		}
		// Ngoài allow-list: REFUSED — resolver này chỉ phục vụ host Locket
		// trong hồ sơ iOS; tên khác đi DNS nhà mạng (client tự fallback).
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
		if (qtype == "A" || qtype == "ANY") && !localOnlyMode() {
			answer["Answer"] = []any{map[string]any{"name": name, "type": "A", "TTL": dohTTL, "data": dohFlyIPString()}}
		}
		if qtype == "AAAA" || (qtype == "ANY" && localOnlyMode()) {
			if v6 := localMITMIPv6(); v6 != "" {
				answer["Answer"] = []any{map[string]any{"name": name, "type": "AAAA", "TTL": dohTTL, "data": v6}}
			}
		}
		_ = json.NewEncoder(w).Encode(answer)
		return
	}
	// Ngoài allow-list: REFUSED (Status 5) — không còn là open resolver.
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
