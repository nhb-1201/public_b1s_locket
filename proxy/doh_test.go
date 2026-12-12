package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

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
	q := buildWireQueryForTest(0x1234, "api.revenuecat.com", 1)
	req := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
	req.Header.Set("Content-Type", "application/dns-message")
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, req)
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
	q := buildWireQueryForTest(0x2222, "api.locketcamera.com", 28)
	req := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
	req.Header.Set("Content-Type", "application/dns-message")
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if an := int(binary.BigEndian.Uint16(rec.Body.Bytes()[6:])); an != 0 {
		t.Fatalf("AAAA whitelist phải NODATA (ANCOUNT=0), được %d", an)
	}
}

func TestDoHNonWhitelistedWireCache(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		q, err := parseDoHQuestion(body)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		resp := buildDoHWireResponse(body, q, [4]byte{198, 51, 100, 23}, true)
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(resp)
	}))
	defer upstream.Close()

	oldUpstreams := dohUpstreams
	dohUpstreams = []string{upstream.URL}
	defer func() { dohUpstreams = oldUpstreams }()

	for _, id := range []uint16{0x1111, 0x2222} {
		q := buildWireQueryForTest(id, "cache-test.example.com", 1)
		req := httptest.NewRequest(http.MethodPost, "/fly/dns-query", bytes.NewReader(q))
		req.Header.Set("Content-Type", "application/dns-message")
		rec := httptest.NewRecorder()
		handleFlyDNS(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("id %x: status %d", id, rec.Code)
		}
		body := rec.Body.Bytes()
		if binary.BigEndian.Uint16(body[0:]) != id {
			t.Fatalf("ID response phải là %x, được %x", id, binary.BigEndian.Uint16(body[0:]))
		}
		ip, an := parseAnswerIPForTest(t, body)
		if an != 1 || ip != [4]byte{198, 51, 100, 23} {
			t.Fatalf("answer sai: ancount=%d ip=%v", an, ip)
		}
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream chỉ phải bị gọi 1 lần nhờ cache, được %d", got)
	}
}

func TestDoHJSONWhitelisted(t *testing.T) {
	t.Setenv("FLY_PROXY_IP", "203.0.113.9")
	req := httptest.NewRequest(http.MethodGet, "/fly/dns-query?name=api.revenuecat.com&type=A", nil)
	rec := httptest.NewRecorder()
	handleFlyDNS(rec, req)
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
