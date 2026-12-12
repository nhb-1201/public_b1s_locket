package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func TestDoHNonWhitelistedRefused(t *testing.T) {
	t.Setenv("DOH_PATH_TOKEN", "testtoken123")
	// Ngoài allow-list: REFUSED (RCODE 5), không có answer, ID khớp request.
	q := buildWireQueryForTest(0x3333, "example.com", 1)
	req := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
	req.Header.Set("Content-Type", "application/dns-message")
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, withDoHToken(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.Bytes()
	if binary.BigEndian.Uint16(body[0:]) != 0x3333 {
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
	rec2 := httptest.NewRecorder()
	handleFlyDNS(rec2, withDoHToken(req2))
	var parsed struct {
		Status int `json:"Status"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &parsed); err != nil || parsed.Status != 5 {
		t.Fatalf("JSON phải Status 5, được err=%v body=%s", err, rec2.Body.String())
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
