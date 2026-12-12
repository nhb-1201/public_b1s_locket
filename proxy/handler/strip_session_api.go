package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// ── Phiên strip photobooth qua backend D1 (scale ngang an toàn) ───────────
// App gửi từng ảnh một; phiên tích lũy nằm ở backend (D1) để mọi máy Fly
// đều ghép được tiếp strip dở dang — Fly không còn trạng thái cục bộ bắt
// buộc. Backend lỗi/không cấu hình → fallback phiên trong RAM của máy này.

var (
	stripAPIOnce     sync.Once
	stripAPIEndpoint string
	stripAPISecret   string
)

func stripAPIConfig() (string, string) {
	stripAPIOnce.Do(func() {
		u := strings.TrimSpace(os.Getenv("WARD_BACKEND_URL"))
		if u == "" {
			u = "https://api-b1steam.b1s.id.vn/api/v2/locket/approved"
		}
		base := strings.TrimSuffix(u, "/approved")
		stripAPIEndpoint = strings.TrimSuffix(base, "/") + "/strip/session"
		stripAPISecret = strings.TrimSpace(os.Getenv("WARD_SECRET"))
		if stripAPISecret == "" {
			stripAPISecret = strings.TrimSpace(os.Getenv("PROXY_CHECK_SECRET"))
		}
	})
	return stripAPIEndpoint, stripAPISecret
}

type stripSessionRequest struct {
	Key      string `json:"key"`
	FilterID string `json:"filterId"`
	PhotoURL string `json:"photoUrl"`
	PhotoB64 string `json:"photoB64"`
	Slots    int    `json:"slots"`
}

type stripSessionResponse struct {
	OK   bool `json:"ok"`
	Data *struct {
		PhotosB64 []string `json:"photosB64"`
		Complete  bool     `json:"complete"`
	} `json:"data"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// addToStripSessionRemote ghi ảnh vào phiên ở backend và trả snapshot theo
// thứ tự ô. handled=false khi backend không cấu hình/lỗi — caller fallback
// sang phiên RAM cục bộ (addToStripSession).
func addToStripSessionRemote(ctx context.Context, key, filterID, photoURL string, thumb []byte, slots int) ([][]byte, bool, bool) {
	endpoint, secret := stripAPIConfig()
	if endpoint == "" || secret == "" || key == "" {
		return nil, false, false
	}
	body, err := json.Marshal(stripSessionRequest{
		Key:      key,
		FilterID: filterID,
		PhotoURL: photoURL,
		PhotoB64: base64.StdEncoding.EncodeToString(thumb),
		Slots:    slots,
	})
	if err != nil {
		return nil, false, false
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, false, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-B1s-Proxy-Secret", secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("photobooth strip: backend session loi (%v) — fallback local", err)
		return nil, false, false
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Printf("photobooth strip: backend session HTTP %d — fallback local", resp.StatusCode)
		return nil, false, false
	}
	var parsed stripSessionResponse
	if err := json.Unmarshal(raw, &parsed); err != nil || !parsed.OK || parsed.Data == nil {
		log.Printf("photobooth strip: backend session response hong — fallback local")
		return nil, false, false
	}
	photos := make([][]byte, 0, len(parsed.Data.PhotosB64))
	for _, b64 := range parsed.Data.PhotosB64 {
		b, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(b) == 0 {
			return nil, false, false
		}
		photos = append(photos, b)
	}
	if len(photos) == 0 {
		return nil, false, false
	}
	return photos, parsed.Data.Complete, true
}
