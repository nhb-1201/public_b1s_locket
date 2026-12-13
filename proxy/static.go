package main

// B1sTeam LocketGold (Free) — static HTTP server (:8080). MITM-only.
//
//   /health, /healthz                  -> JSON health
//   /version                           -> JSON version (toi thieu)
//   /B1sTeam-LocketGold.mobileconfig   -> ho so cai dat iOS (.mobileconfig)
//   /robots.txt                        -> robots (disallow all)
//   /                                  -> 302 -> https://b1s.id.vn/locketvip
//
// KHONG landing page, KHONG README, KHONG show IP.
// Moi huong dan cai dat nam o https://b1s.id.vn/locketvip.
// B1sTeam — b1s.id.vn · Nguyen Hoang Bach

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nhb-1201/public_b1s_locket/handler"
)

// newStaticServer tao HTTP server TOI THIEU: chi .mobileconfig + health/version.
func (s *proxyServer) newStaticServer() *http.Server {
	mux := http.NewServeMux()

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		s.writeHealth(w)
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		s.writeHealth(w)
	})
	mux.HandleFunc("/version", func(w http.ResponseWriter, r *http.Request) {
		s.writeVersion(w)
	})

	// DoH co token tren path: chi may local (co DOH_PATH_TOKEN) phuc vu;
	// tren Fly khong dat token -> 404 (da bo du phong Fly theo chu y).
	mux.HandleFunc("/{token}/fly/dns-query", handleFlyDNS)
	mux.HandleFunc("/{token}/health/fly", handleHealthFly)
	// Duong cu khong token — chi duoc chap nhan khi Host la doh.b1s.id.vn
	// (kiem tra trong handler), giu tuong thich ho so da cai sau cutover.
	mux.HandleFunc("/fly/dns-query", handleFlyDNS)
	mux.HandleFunc("/health/fly", handleHealthFly)

	mux.HandleFunc("/robots.txt", robotsHandler)

	mux.HandleFunc("/B1sTeam-LocketGold.mobileconfig", func(w http.ResponseWriter, r *http.Request) {
		if !s.staticLimiter.Allow(handler.ClientIP(r.RemoteAddr)) {
			writeStaticRateLimited(w)
			return
		}
		body, err := os.ReadFile(s.cfg.MobileConfigPath)
		if err != nil {
			// Chua co file san -> sinh luc runtime tu Root CA trong RAM.
			body = buildMobileConfig(s.ca.RootDER(), s.cfg.DoHURL, supplementalMatchDomains)
		}
		setSecurityHeaders(w)
		w.Header().Set("Content-Type", "application/x-apple-aspen-config")
		w.Header().Set("Content-Disposition", `attachment; filename="B1sTeam-LocketGold.mobileconfig"`)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		w.Header().Set("Location", "https://b1s.id.vn/locketvip")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusFound)
	})

	return &http.Server{
		Addr:              ":" + s.cfg.StaticPort,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
}

// robotsHandler tra 404 im lang (khong index).
func robotsHandler(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("User-agent: *\nDisallow: /\n"))
}

// setSecurityHeaders gan header bao mat chuan cho static server.
func setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.Set("X-Permitted-Cross-Domain-Policies", "none")
	h.Set("X-Robots-Tag", "noindex, nofollow")
}

// writeJSON ghi JSON ra response. Không tự gọi WriteHeader(200): vài nơi đã
// ghi status (vd 4xx) trước khi gọi hàm này, gọi thêm gây cảnh báo
// "superfluous response.WriteHeader" trong log. Encode tự ghi 200 khi chưa có.
func writeJSON(w http.ResponseWriter, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(payload)
}

// writeStaticRateLimited tra 429 cho static server.
func writeStaticRateLimited(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Retry-After", "60")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"ok":false,"error":"rate_limited","service":"b1steam-locketgold"}`))
}

// supplementalMatchDomains la danh sach host DUOC gui qua DoH rieng cua
// ho so — chi gom host that su can MITM can thiep (khop whitelist DoH
// worker + SUPPLEMENTAL_MATCH_DOMAINS phia backend). Host khong can MITM
// (firestore, auth, logging...) co y khong liet ke: iOS tu phan giai bang
// DNS nha mang — nhanh hon, nhe tai DoH, khong dung toi app khac.
var supplementalMatchDomains = []string{
	"api.locketcamera.com",
	"cdn.locketcamera.com",
	"public.locketcamera.com",
	"locket.camera",
	"api.revenuecat.com",
	"api.rc-backup.com",
	"rev.cat",
	"firebasestorage.googleapis.com",
	"firebaseremoteconfig.googleapis.com",
	"firebaseremoteconfig.google.com",
	"remoteconfig.googleapis.com",
	"www.remoteconfig.googleapis.com",
	"us-central1-locket-4252a.cloudfunctions.net",
}

// buildMobileConfig sinh ho so iOS .mobileconfig (plist XML).
//
// Payload 1: com.apple.security.root (Root CA, DER base64 wrap 76 ky tu/dong).
// Payload 2: com.apple.dnsSettings.managed (DoH + SupplementalMatchDomains).
func buildMobileConfig(caDER []byte, dohURL string, domains []string) []byte {
	var b strings.Builder

	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	b.WriteString("\t<key>PayloadContent</key>\n\t<array>\n")

	// --- Payload 1: Root CA ---
	b.WriteString("\t\t<dict>\n")
	b.WriteString("\t\t\t<key>PayloadCertificateFileName</key>\n\t\t\t<string>B1sTeam-Root-CA.cer</string>\n")
	b.WriteString("\t\t\t<key>PayloadContent</key>\n\t\t\t<data>\n")
	b.WriteString(wrapBase64(base64.StdEncoding.EncodeToString(caDER), 76))
	b.WriteString("\n\t\t\t</data>\n")
	b.WriteString("\t\t\t<key>PayloadDescription</key>\n\t\t\t<string>Chứng chỉ gốc của B1sTeam — Nguyễn Hoàng Bách · 083.3399.553. Xác thực bởi Nguyễn Hoàng Bách - LocketGold Free. Cài 1 lần, bật trong Cài đặt tin cậy chứng nhận để LocketGold hoạt động vĩnh viễn.</string>\n")
	b.WriteString("\t\t\t<key>PayloadDisplayName</key>\n\t\t\t<string>B1sTeam Root CA ✦ Nguyễn Hoàng Bách</string>\n")
	b.WriteString("\t\t\t<key>PayloadEnabled</key>\n\t\t\t<true/>\n")
	b.WriteString("\t\t\t<key>PayloadIdentifier</key>\n\t\t\t<string>vn.b1steam.locketgold.rootca</string>\n")
	b.WriteString("\t\t\t<key>PayloadOrganization</key>\n\t\t\t<string>Nguyễn Hoàng Bách · B1sTeam</string>\n")
	b.WriteString("\t\t\t<key>PayloadType</key>\n\t\t\t<string>com.apple.security.root</string>\n")
	b.WriteString("\t\t\t<key>PayloadUUID</key>\n\t\t\t<string>" + newUUID() + "</string>\n")
	b.WriteString("\t\t\t<key>PayloadVersion</key>\n\t\t\t<integer>1</integer>\n")
	b.WriteString("\t\t</dict>\n")

	// --- Payload 2: DoH ---
	b.WriteString("\t\t<dict>\n")
	b.WriteString("\t\t\t<key>DNSSettings</key>\n\t\t\t<dict>\n")
	b.WriteString("\t\t\t\t<key>DNSProtocol</key>\n\t\t\t\t<string>HTTPS</string>\n")
	b.WriteString("\t\t\t\t<key>ServerURL</key>\n\t\t\t\t<string>" + xmlEscape(dohURL) + "</string>\n")
	b.WriteString("\t\t\t\t<key>SupplementalMatchDomains</key>\n\t\t\t\t<array>\n")
	for _, d := range domains {
		b.WriteString("\t\t\t\t\t<string>" + xmlEscape(d) + "</string>\n")
	}
	b.WriteString("\t\t\t\t</array>\n")
	b.WriteString("\t\t\t</dict>\n")
	b.WriteString("\t\t\t<key>PayloadDescription</key>\n\t\t\t<string>Đường truyền DNS riêng của B1sTeam (Nguyễn Hoàng Bách · 083.3399.553) — Xác thực bởi Nguyễn Hoàng Bách - LocketGold Free. LocketGold chạy MITM nội bộ, cấu hình 1 lần là xong, không cần Shadowrocket.</string>\n")
	b.WriteString("\t\t\t<key>PayloadDisplayName</key>\n\t\t\t<string>B1sTeam DNS ✦ LocketGold</string>\n")
	b.WriteString("\t\t\t<key>PayloadIdentifier</key>\n\t\t\t<string>vn.b1steam.locketgold.dns</string>\n")
	b.WriteString("\t\t\t<key>PayloadOrganization</key>\n\t\t\t<string>B1sTeam — b1s.id.vn</string>\n")
	b.WriteString("\t\t\t<key>PayloadType</key>\n\t\t\t<string>com.apple.dnsSettings.managed</string>\n")
	b.WriteString("\t\t\t<key>PayloadUUID</key>\n\t\t\t<string>" + newUUID() + "</string>\n")
	b.WriteString("\t\t\t<key>PayloadVersion</key>\n\t\t\t<integer>1</integer>\n")
	b.WriteString("\t\t\t<key>ProhibitDisablement</key>\n\t\t\t<false/>\n")
	b.WriteString("\t\t</dict>\n")

	b.WriteString("\t</array>\n")
	b.WriteString("\t<key>PayloadDescription</key>\n\t<string>✦ LOCKETGOLD FREE — Gold VIP vĩnh viễn 0₫\nXác thực bởi Nguyễn Hoàng Bách - LocketGold Free\nThiết kế bởi Nguyễn Hoàng Bách\nZalo 083.3399.553 · b1s.id.vn/locketvip\nCài 1 hồ sơ là xong:\ncài đặt → tin cậy Root CA → cài lại Locket\nKhông app lạ · Không mật khẩu · Không jailbreak</string>\n")
	b.WriteString("\t<key>PayloadDisplayName</key>\n\t<string>B1sTeam LocketGold ✦ by Nguyễn Hoàng Bách</string>\n")
	b.WriteString("\t<key>PayloadIdentifier</key>\n\t<string>vn.b1steam.locketgold.profile</string>\n")
	b.WriteString("\t<key>PayloadOrganization</key>\n\t<string>Nguyễn Hoàng Bách · B1sTeam</string>\n")
	b.WriteString("\t<key>PayloadRemovalDisallowed</key>\n\t<false/>\n")
	b.WriteString("\t<key>PayloadScope</key>\n\t<string>System</string>\n")
	b.WriteString("\t<key>PayloadType</key>\n\t<string>Configuration</string>\n")
	b.WriteString("\t<key>PayloadUUID</key>\n\t<string>" + newUUID() + "</string>\n")
	b.WriteString("\t<key>PayloadVersion</key>\n\t<integer>1</integer>\n")
	b.WriteString("</dict>\n</plist>\n")

	return []byte(b.String())
}

// wrapBase64 ngat chuoi base64 thanh nhieu dong (mac dinh 76 ky tu/dong).
func wrapBase64(s string, width int) string {
	if width <= 0 {
		width = 76
	}
	var lines []string
	for len(s) > width {
		lines = append(lines, s[:width])
		s = s[width:]
	}
	if len(s) > 0 {
		lines = append(lines, s)
	}
	return strings.Join(lines, "\n")
}

// newUUID sinh UUID v4 (uppercase) cho PayloadUUID.
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Fallback: UUID deterministic theo thoi gian (hiem xay ra).
		now := uint64(time.Now().UnixNano())
		for i := 0; i < 8; i++ {
			b[i] = byte(now >> (8 * i))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%X-%X-%X-%X-%X", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// xmlEscape escape ky tu dac biet cho XML.
func xmlEscape(s string) string {
	var buf strings.Builder
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}
