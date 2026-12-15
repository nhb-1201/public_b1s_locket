package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func makeUserTokenForTest(uid, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(uid))
	sig := hex.EncodeToString(mac.Sum(nil))[:32]
	return base64.RawURLEncoding.EncodeToString([]byte(uid)) + "." + sig
}

func withDoHToken(req *http.Request) *http.Request {
	req.SetPathValue("token", "testtoken123")
	return req
}

func buildWireQueryForTest(id uint16, name string, qtype uint16) []byte {
	var b bytes.Buffer
	hdr := make([]byte, 12)
	binary.BigEndian.PutUint16(hdr[0:], id)
	binary.BigEndian.PutUint16(hdr[2:], 0x0100)
	binary.BigEndian.PutUint16(hdr[4:], 1)
	b.Write(hdr)
	for _, label := range splitNameForTest(name) {
		b.WriteByte(byte(len(label)))
		b.WriteString(label)
	}
	b.WriteByte(0)
	tail := make([]byte, 4)
	binary.BigEndian.PutUint16(tail[0:], qtype)
	binary.BigEndian.PutUint16(tail[2:], 1)
	b.Write(tail)
	return b.Bytes()
}

func splitNameForTest(name string) []string {
	var out []string
	cur := ""
	for _, c := range name {
		if c == '.' {
			out = append(out, cur)
			cur = ""
		} else {
			cur += string(c)
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func parseAnswerIPForTest(t *testing.T, resp []byte) ([4]byte, int) {
	t.Helper()
	if len(resp) < 12 {
		t.Fatalf("response quá ngắn: %d bytes", len(resp))
	}
	ancount := int(binary.BigEndian.Uint16(resp[6:]))
	if ancount < 1 {
		return [4]byte{}, ancount
	}
	var ip [4]byte
	copy(ip[:], resp[len(resp)-4:])
	return ip, ancount
}

func TestDoHWhitelistedA(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	q := buildWireQueryForTest(0x1234, "api.revenuecat.com", 1)
	req := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
	req.Header.Set("Content-Type", "application/dns-message")
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, withDoHToken(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.Bytes()
	if binary.BigEndian.Uint16(body[0:]) != 0x1234 {
		t.Fatalf("response ID phải khớp request, được %x", binary.BigEndian.Uint16(body[0:]))
	}
	ip, an := parseAnswerIPForTest(t, body)
	if an != 1 || ip != [4]byte{203, 0, 113, 9} {
		t.Fatalf("answer sai: ancount=%d ip=%v", an, ip)
	}
}

func TestDoHWhitelistedAAAANodata(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	q := buildWireQueryForTest(0x2222, "api.locketcamera.com", 28)
	req := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
	req.Header.Set("Content-Type", "application/dns-message")
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, withDoHToken(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if an := int(binary.BigEndian.Uint16(rec.Body.Bytes()[6:])); an != 0 {
		t.Fatalf("AAAA whitelist phải NODATA (ANCOUNT=0), được %d", an)
	}
}

// stubUpstreamDung cho test phan bo: wire -> tra A 192.0.2.55; JSON -> Status 0 cung dia chi.
func stubUpstreamForTest(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "resolve") {
			w.Header().Set("Content-Type", "application/dns-json")
			_, _ = w.Write([]byte(`{"Status":0,"Question":[{"name":"alloc-test.example","type":1}],"Answer":[{"name":"alloc-test.example","type":1,"TTL":60,"data":"192.0.2.55"}]}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		q, err := parseDoHQuestion(body)
		if err != nil {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(buildDoHWireResponse(body, q, [4]byte{192, 0, 2, 55}, true))
	}))
}

func withStubUpstreamPools(t *testing.T, srv *httptest.Server) {
	t.Helper()
	oldWire, oldJSON := dohWirePools, dohJSONPools
	t.Cleanup(func() { dohWirePools, dohJSONPools = oldWire, oldJSON })
	wire := srv.URL + "/dns-query"
	dohWirePools = map[string][]string{"cloudflare": {wire}, "google": {wire}}
	dohJSONPools = map[string][]string{
		"cloudflare": {srv.URL + "/dns-query"},
		"google":     {srv.URL + "/resolve"},
	}
}

func TestDoHNonWhitelistedTokenForwardsUpstream(t *testing.T) {
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	srv := stubUpstreamForTest(t)
	defer srv.Close()
	withStubUpstreamPools(t, srv)
	// Token dùng chung hợp lệ -> phân bổ theo IP: forward upstream, có answer.
	q := buildWireQueryForTest(0x3333, "alloc-test.example", 1)
	req := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
	req.Header.Set("Content-Type", "application/dns-message")
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, withDoHToken(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.Bytes()
	ip, an := parseAnswerIPForTest(t, body)
	if an != 1 || ip != [4]byte{192, 0, 2, 55} {
		t.Fatalf("phải forward upstream có answer: ancount=%d ip=%v", an, ip)
	}

	// JSON: Status 0 từ upstream.
	req2 := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=alloc-test.example&type=A", nil)
	rec2 := httptest.NewRecorder()
	handleFlyDNS(rec2, withDoHToken(req2))
	var parsed struct {
		Status int `json:"Status"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &parsed); err != nil || parsed.Status != 0 {
		t.Fatalf("JSON phải Status 0 từ upstream, được err=%v body=%s", err, rec2.Body.String())
	}
}

func TestDoHNonWhitelistedPublicRefused(t *testing.T) {
	// Đường public /fly không token (Host doh.b1s.id.vn): REFUSED như cũ.
	q := buildWireQueryForTest(0x4444, "example.com", 1)
	req := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
	req.Host = "doh.b1s.id.vn"
	req.Header.Set("Content-Type", "application/dns-message")
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.Bytes()
	if binary.BigEndian.Uint16(body[0:]) != 0x4444 {
		t.Fatalf("ID response phải khớp request, được %x", binary.BigEndian.Uint16(body[0:]))
	}
	if rcode := body[3] & 0x0f; rcode != 5 {
		t.Fatalf("RCODE phải là 5 (REFUSED), được %d", rcode)
	}
	if an := int(binary.BigEndian.Uint16(body[6:])); an != 0 {
		t.Fatalf("REFUSED phải không có answer, ANCOUNT=%d", an)
	}

	// JSON: Status 5.
	req2 := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=example.com&type=A", nil)
	req2.Host = "doh.b1s.id.vn"
	rec2 := httptest.NewRecorder()
	handleFlyDNS(rec2, req2)
	var parsed struct {
		Status int `json:"Status"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &parsed); err != nil || parsed.Status != 5 {
		t.Fatalf("JSON phải Status 5, được err=%v body=%s", err, rec2.Body.String())
	}
}

func TestDoHFamilyForKey(t *testing.T) {
	// Vector doi chieu da kiem chung voi ban JS/TS (cung FNV-1a + namespace).
	cases := map[string]string{
		"user-123":                                  "google",
		"b1steam-user-1":                            "cloudflare",
		"203.0.113.7":                               "cloudflare",
		"550e8400-e29b-41d4-a716-446655440000":      "cloudflare",
	}
	for key, want := range cases {
		if got := dohFamilyForKey(key); got != want {
			t.Fatalf("key %q: got %s want %s (on dinh ke ca khi goi lai: %s)", key, got, want, dohFamilyForKey(key))
		}
	}
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		seen[dohFamilyForKey("user-" + string(rune('0'+i%10)) + "-" + string(rune('A'+i/10)))] = true
	}
	if !seen["google"] || !seen["cloudflare"] {
		t.Fatalf("100 khoa phai xuat hien ca 2 ho upstream: %v", seen)
	}
}

func TestDoHBlocksDesktopUA(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	// Trình duyệt desktop -> 403 ngay (không tốn xử lý DNS).
	req := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, withDoHToken(req))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("desktop UA phải bị 403, được %d", rec.Code)
	}
	// Client Apple (CFNetwork) -> qua bình thường.
	req2 := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	req2.Header.Set("User-Agent", "CFNetwork/1410.0.3 Darwin/22.3.0")
	rec2 := httptest.NewRecorder()
	handleFlyDNS(rec2, withDoHToken(req2))
	if rec2.Code != http.StatusOK {
		t.Fatalf("CFNetwork UA phải được qua, được %d", rec2.Code)
	}
}

func TestDoHJSONWhitelisted(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	req := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, withDoHToken(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var parsed struct {
		Answer []struct {
			Data string `json:"data"`
		} `json:"Answer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Answer) != 1 || parsed.Answer[0].Data != "203.0.113.9" {
		t.Fatalf("JSON answer sai: %+v", parsed.Answer)
	}
}

func TestDoHBadToken404(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	// Sai token -> 404 (khong lo endpoint that ton tai).
	req := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	req.SetPathValue("token", "wrong-token")
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("sai token phai 404, duoc %d", rec.Code)
	}
	// Khong dat token (may Fly production) -> 404 luon.
	t.Setenv("DOH_PATH_TOKEN", "")
	req2 := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuechat.com&type=A", nil)
	req2.SetPathValue("token", "testtoken123")
	rec2 := httptest.NewRecorder()
	handleFlyDNS(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("thieu env token phai 404, duoc %d", rec2.Code)
	}
}

func TestDoHPerUserToken(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_TOKEN_SECRET", "test-secret-value")
	t.Setenv("DOH_PATH_TOKEN", "")

	good := makeUserTokenForTest("user-abc-123", "test-secret-value")
	req := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	req.SetPathValue("token", good)
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("user token dung phai 200, duoc %d", rec.Code)
	}

	bad := makeUserTokenForTest("user-abc-123", "wrong-secret")
	req2 := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	req2.SetPathValue("token", bad)
	rec2 := httptest.NewRecorder()
	handleFlyDNS(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("user token sai secret phai 404, duoc %d", rec2.Code)
	}

	t.Setenv("DOH_DENY_USERS", "user-abc-123")
	req3 := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	req3.SetPathValue("token", good)
	rec3 := httptest.NewRecorder()
	handleFlyDNS(rec3, req3)
	if rec3.Code != http.StatusNotFound {
		t.Fatalf("user bi chan phai 404, duoc %d", rec3.Code)
	}
}

func TestDoHLegacyPlainPathOnDoHHost(t *testing.T) {
	// Ho so cu goi /fly/dns-query khong token tren chinh hostname
	// doh.b1s.id.vn (sau cutover sang tunnel) -> van phuc vu binh thuong.
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	req := httptest.NewRequest(http.MethodGet, "https://doh.b1s.id.vn/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("plain path tren doh.b1s.id.vn phai 200, duoc %d", rec.Code)
	}
	// Cung duong dan do nhung Host khac (locket-doh...) -> 404.
	req2 := httptest.NewRequest(http.MethodGet, "https://locket-doh.b1s.id.vn/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	rec2 := httptest.NewRecorder()
	handleFlyDNS(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("plain path ngoai doh.b1s.id.vn phai 404, duoc %d", rec2.Code)
	}
}

func TestBuildWireResponseAAAA(t *testing.T) {
	query := buildWireQueryForTest(0x4242, "api.locketcamera.com", 28)
	q, err := parseDoHQuestion(query)
	if err != nil {
		t.Fatalf("parse query: %v", err)
	}
	ip := netip.MustParseAddr("2001:db8::1").As16()
	resp := buildDoHWireResponseAAAAList(query, q, []netip.Addr{netip.AddrFrom16(ip)})
	if len(resp) != len(query)+28 {
		t.Fatalf("do dai response sai: duoc %d, mong doi %d", len(resp), len(query)+28)
	}
	if got := int(binary.BigEndian.Uint16(resp[6:])); got != 1 {
		t.Fatalf("ANCOUNT phai la 1, duoc %d", got)
	}
	off := len(query)
	if resp[off] != 0xc0 || resp[off+1] != 0x0c {
		t.Fatalf("answer khong dung con tro ten 0xc00c")
	}
	if got := binary.BigEndian.Uint16(resp[off+2:]); got != 28 {
		t.Fatalf("TYPE phai la 28 (AAAA), duoc %d", got)
	}
	if got := binary.BigEndian.Uint32(resp[off+6:]); int64(got) != dohTTL {
		t.Fatalf("TTL sai: %d", got)
	}
	if got := binary.BigEndian.Uint16(resp[off+10:]); got != 16 {
		t.Fatalf("RDLENGTH phai la 16, duoc %d", got)
	}
	var gotIP [16]byte
	copy(gotIP[:], resp[off+12:off+28])
	if gotIP != ip {
		t.Fatalf("RDATA sai: duoc %v", netip.AddrFrom16(gotIP))
	}
}

func TestDoHAAAAAnswers(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")

	// Tat che do local IPv6 -> AAAA la NODATA (Answer rong), A van tra Fly IP.
	t.Setenv("LOCAL_MITM_IPV6", "0")
	req := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=AAAA", nil)
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, withDoHToken(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("AAAA tat local phai 200, duoc %d", rec.Code)
	}
	var offResp struct {
		Answer []map[string]any `json:"Answer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &offResp); err != nil {
		t.Fatalf("JSON loi: %v", err)
	}
	if len(offResp.Answer) != 0 {
		t.Fatalf("AAAA khi tat LOCAL_MITM_IPV6 phai rong, duoc %v", offResp.Answer)
	}

	// Bat che do: neu may test co GUA -> Answer chua AAAA hop le; khong co -> rong (chap nhan).
	t.Setenv("LOCAL_MITM_IPV6", "1")
	req2 := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=AAAA", nil)
	rec2 := httptest.NewRecorder()
	handleFlyDNS(rec2, withDoHToken(req2))
	if rec2.Code != http.StatusOK {
		t.Fatalf("AAAA bat local phai 200, duoc %d", rec2.Code)
	}
	var onResp struct {
		Answer []map[string]any `json:"Answer"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &onResp); err != nil {
		t.Fatalf("JSON loi: %v", err)
	}
	if v6 := localMITMIPv6(); v6 != "" {
		if len(onResp.Answer) < 1 {
			t.Fatalf("AAAA bat local phai co it nhat 1 answer khi may co GUA %s, duoc %v", v6, onResp.Answer)
		}
		if onResp.Answer[0]["type"] != "AAAA" || onResp.Answer[0]["data"] != v6 {
			t.Fatalf("AAAA answer sai: %v (mong doi data=%s)", onResp.Answer[0], v6)
		}
		if _, err := netip.ParseAddr(v6); err != nil {
			t.Fatalf("GUA tra ra khong parse duoc: %v", err)
		}
	}

	// Wire format cung duong: query AAAA nhan duoc ANCOUNT hop le theo cung dieu kien.
	q := buildWireQueryForTest(0x3333, "api.revenuecat.com", 28)
	wreq := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
	wreq.Header.Set("Content-Type", "application/dns-message")
	wrec := httptest.NewRecorder()
	handleFlyDNS(wrec, withDoHToken(wreq))
	if wrec.Code != http.StatusOK {
		t.Fatalf("wire AAAA phai 200, duoc %d", wrec.Code)
	}
	ancount := int(binary.BigEndian.Uint16(wrec.Body.Bytes()[6:]))
	if localMITMIPv6() != "" && ancount < 1 {
		t.Fatalf("wire AAAA phai co ANCOUNT>=1 khi may co GUA, duoc %d", ancount)
	}
}

func TestDoHLocalOnlyHidesFlyA(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	t.Setenv("LOCAL_MITM_IPV6", "1")
	t.Setenv("LOCAL_ONLY", "1")

	// JSON A: Fly bi an -> Answer rong.
	req := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, withDoHToken(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("JSON A LOCAL_ONLY phai 200, duoc %d", rec.Code)
	}
	var aResp struct {
		Answer []map[string]any `json:"Answer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &aResp); err != nil {
		t.Fatalf("JSON loi: %v", err)
	}
	if len(aResp.Answer) != 0 {
		t.Fatalf("LOCAL_ONLY phai an ban ghi Fly A, duoc %v", aResp.Answer)
	}

	// JSON AAAA: van co IPv6 local khi may co GUA.
	reqA := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=AAAA", nil)
	recA := httptest.NewRecorder()
	handleFlyDNS(recA, withDoHToken(reqA))
	var aaaaResp struct {
		Answer []map[string]any `json:"Answer"`
	}
	if err := json.Unmarshal(recA.Body.Bytes(), &aaaaResp); err != nil {
		t.Fatalf("JSON loi: %v", err)
	}
	if v6 := localMITMIPv6(); v6 != "" {
		if len(aaaaResp.Answer) != 1 || aaaaResp.Answer[0]["data"] != v6 {
			t.Fatalf("LOCAL_ONLY AAAA phai tro IPv6 local %s, duoc %v", v6, aaaaResp.Answer)
		}
	}

	// Wire A: ANCOUNT=0; wire AAAA: ANCOUNT=1 khi co GUA.
	qA := buildWireQueryForTest(0x4444, "api.revenuecat.com", 1)
	wreqA := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(qA))
	wreqA.Header.Set("Content-Type", "application/dns-message")
	wrecA := httptest.NewRecorder()
	handleFlyDNS(wrecA, withDoHToken(wreqA))
	if got := int(binary.BigEndian.Uint16(wrecA.Body.Bytes()[6:])); got != 0 {
		t.Fatalf("wire A LOCAL_ONLY phai ANCOUNT=0, duoc %d", got)
	}
	qAAAA := buildWireQueryForTest(0x4545, "api.revenuecat.com", 28)
	wreqAAAA := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(qAAAA))
	wreqAAAA.Header.Set("Content-Type", "application/dns-message")
	wrecAAAA := httptest.NewRecorder()
	handleFlyDNS(wrecAAAA, withDoHToken(wreqAAAA))
	if localMITMIPv6() != "" {
		if got := int(binary.BigEndian.Uint16(wrecAAAA.Body.Bytes()[6:])); got < 1 {
			t.Fatalf("wire AAAA LOCAL_ONLY phai ANCOUNT>=1, duoc %d", got)
		}
	}

	// Tat LOCAL_ONLY -> ban ghi Fly A xuat hien lai.
	t.Setenv("LOCAL_ONLY", "0")
	req2 := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	rec2 := httptest.NewRecorder()
	handleFlyDNS(rec2, withDoHToken(req2))
	var backResp struct {
		Answer []map[string]any `json:"Answer"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &backResp); err != nil {
		t.Fatalf("JSON loi: %v", err)
	}
	if len(backResp.Answer) != 1 || backResp.Answer[0]["data"] != "203.0.113.9" {
		t.Fatalf("tat LOCAL_ONLY phai tra lai Fly A, duoc %v", backResp.Answer)
	}
}

func TestFlyAIncludedMatrix(t *testing.T) {
	// Ma tran phan bo: Fly A xuat hien khi khong LOCAL_ONLY, hoac khi LOCAL_ONLY
	// kem AUTO_ALLOC va may nha da mat IPv6 (tu cuu tranh sap).
	cases := []struct {
		localOnly, autoAlloc, hasV6, want bool
	}{
		{false, false, false, true},
		{false, false, true, true},
		{false, true, false, true},
		{false, true, true, true},
		{true, false, false, false},
		{true, false, true, false},
		{true, true, false, true},
		{true, true, true, false},
	}
	for _, c := range cases {
		if got := flyAIncluded(c.localOnly, c.autoAlloc, c.hasV6); got != c.want {
			t.Fatalf("flyAIncluded(localOnly=%v, autoAlloc=%v, hasV6=%v)=%v, mong doi %v",
				c.localOnly, c.autoAlloc, c.hasV6, got, c.want)
		}
	}
}

func TestDoHLocalIPv4WinsOverFly(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	t.Setenv("LOCAL_MITM_IPV6", "1")
	t.Setenv("LOCAL_IPV4", "1")
	t.Setenv("LOCAL_IPV4_ADDR", "203.0.113.77")
	t.Setenv("LOCAL_ONLY", "1")
	t.Setenv("LOCAL_AUTO_ALLOC", "1")

	// JSON A: IPv4 local thang du LOCAL_ONLY=1 (LOCAL_ONLY chi an Fly).
	req := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, withDoHToken(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("JSON A local IPv4 phai 200, duoc %d", rec.Code)
	}
	var aResp struct {
		Answer []map[string]any `json:"Answer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &aResp); err != nil {
		t.Fatalf("JSON loi: %v", err)
	}
	if len(aResp.Answer) != 1 || aResp.Answer[0]["data"] != "203.0.113.77" {
		t.Fatalf("A phai la IPv4 local 203.0.113.77, duoc %v", aResp.Answer)
	}

	// Wire A: RDATA la IPv4 local, ANCOUNT=1.
	q := buildWireQueryForTest(0x5555, "api.revenuecat.com", 1)
	wreq := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
	wreq.Header.Set("Content-Type", "application/dns-message")
	wrec := httptest.NewRecorder()
	handleFlyDNS(wrec, withDoHToken(wreq))
	ip, n := parseAnswerIPForTest(t, wrec.Body.Bytes())
	if n != 1 {
		t.Fatalf("wire A local IPv4 ANCOUNT phai la 1, duoc %d", n)
	}
	if ip != [4]byte{203, 0, 113, 77} {
		t.Fatalf("wire A RDATA phai la 203.0.113.77, duoc %v", ip)
	}
}

func TestDoHIPv6OnlySuppressesAllA(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	t.Setenv("LOCAL_MITM_IPV6", "1")
	t.Setenv("LOCAL_IPV4", "1")
	t.Setenv("LOCAL_IPV4_ADDR", "203.0.113.77")
	t.Setenv("LOCAL_AUTO_ALLOC", "1")
	t.Setenv("LOCAL_IPV6_ONLY", "1")

	// JSON A: trống dù có cả IPv4 local lẫn Fly — chỉ IPv6 được phép ra đáp án.
	req := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, withDoHToken(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("JSON A IPv6-only phai 200, duoc %d", rec.Code)
	}
	var aResp struct {
		Answer []map[string]any `json:"Answer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &aResp); err != nil {
		t.Fatalf("JSON loi: %v", err)
	}
	if len(aResp.Answer) != 0 {
		t.Fatalf("IPv6-only phai an moi ban ghi A, duoc %v", aResp.Answer)
	}

	// Wire A: ANCOUNT phai bang 0.
	q := buildWireQueryForTest(0x6666, "api.revenuecat.com", 1)
	wreq := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
	wreq.Header.Set("Content-Type", "application/dns-message")
	wrec := httptest.NewRecorder()
	handleFlyDNS(wrec, withDoHToken(wreq))
	if got := int(binary.BigEndian.Uint16(wrec.Body.Bytes()[6:])); got != 0 {
		t.Fatalf("wire A IPv6-only phai ANCOUNT=0, duoc %d", got)
	}

	// AAAA van co khi may co GUA (chi-IPv6 nghia la duong AAAA la duong duy nhat).
	reqA := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=AAAA", nil)
	recA := httptest.NewRecorder()
	handleFlyDNS(recA, withDoHToken(reqA))
	var aaaaResp struct {
		Answer []map[string]any `json:"Answer"`
	}
	if err := json.Unmarshal(recA.Body.Bytes(), &aaaaResp); err != nil {
		t.Fatalf("JSON loi: %v", err)
	}
	if v6 := localMITMIPv6(); v6 != "" && len(aaaaResp.Answer) < 1 {
		t.Fatalf("IPv6-only AAAA phai co it nhat 1 answer khi may co GUA, duoc %v", aaaaResp.Answer)
	}
}
