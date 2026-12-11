// Ward — đối chiếu username Locket với danh sách ĐÃ DUYỆT từ backend B1sTeam.
// Khi Ward bật (WARD_MODE=on) và trích được username của chính user từ response
// profile mà username đó KHÔNG có trong danh sách duyệt:
//   - WardLockdown: gỡ toàn bộ Gold/unlock paywall, gắn popup cấu hình yêu cầu
//     đăng ký LocketGold tại B1sTeam (feature_discovery_popup_config).
//   - WardBlockNetwork (WARD_BLOCK_NETWORK=on): trả 403 cho request đó ("chặn mạng").
//
// An toàn vận hành (bắt buộc):
//   - Fail-open: Ward tắt, hoặc chưa lấy được danh sách duyệt (cache rỗng/lỗi
//     backend), hoặc không trích được username → luồng Gold cũ chạy bình thường.
//     Tuyệt đối không chặn nhầm user thật chỉ vì lỗi hạ tầng.
//   - Feed/bạn bè (nhiều username người khác) bị loại khỏi ward ở tầng modify.
//
// B1sTeam — b1s.id.vn · Nguyen Hoang Bach
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// WardRegisterURL la trang dang ky LocketGold ma popup tro toi.
const WardRegisterURL = "https://b1s.id.vn/locketvip"

// WardChecker cache danh sach username da duyet lay tu backend
// GET /api/v2/locket/approved (header X-B1s-Proxy-Secret).
type WardChecker struct {
	mu        sync.RWMutex
	approved  map[string]bool
	fetched   bool
	lastFetch time.Time
	enabled   bool
	url       string
	secret    string
	client    *http.Client
}

// NewWardChecker tao checker (enabled=false → IsApproved luon true).
func NewWardChecker(enabled bool, url, secret string) *WardChecker {
	return &WardChecker{
		approved: map[string]bool{},
		enabled:  enabled,
		url:      strings.TrimSpace(url),
		secret:   strings.TrimSpace(secret),
		client:   &http.Client{Timeout: 15 * time.Second},
	}
}

// Start chay refresh dinh ky trong goroutine (chi khi enabled).
func (w *WardChecker) Start(interval time.Duration) {
	if !w.enabled {
		return
	}
	go func() {
		ctx := context.Background()
		if err := w.Refresh(ctx); err != nil {
			slog.Warn("ward: refresh lan dau loi — fail-open cho den khi lay duoc danh sach", "error", err)
		}
		if interval <= 0 {
			interval = 5 * time.Minute
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			if err := w.Refresh(ctx); err != nil {
				slog.Warn("ward: refresh loi — giu cache cu", "error", err)
			}
		}
	}()
}

type wardListResponse struct {
	OK   bool `json:"ok"`
	Data struct {
		Usernames []string `json:"usernames"`
	} `json:"data"`
}

// Refresh tai danh sach da duyet tu backend ve cache.
func (w *WardChecker) Refresh(ctx context.Context) error {
	if !w.enabled {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url, nil)
	if err != nil {
		return err
	}
	if w.secret != "" {
		req.Header.Set("X-B1s-Proxy-Secret", w.secret)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("backend approved-list HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	var parsed wardListResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return err
	}
	next := make(map[string]bool, len(parsed.Data.Usernames))
	for _, name := range parsed.Data.Usernames {
		if n := NormalizeWardUsername(name); n != "" {
			next[n] = true
		}
	}
	w.mu.Lock()
	w.approved = next
	w.fetched = true
	w.lastFetch = time.Now()
	w.mu.Unlock()
	slog.Info("ward: da tai danh sach duyet", "count", len(next))
	return nil
}

// NormalizeWardUsername chuan hoa: bo '@', lowercase, trim.
func NormalizeWardUsername(raw string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@")))
}

// IsApproved tra ve true neu username co trong cache da duyet.
// Fail-open CHỈ khi ward tat hoac CHUA lay duoc danh sach thanh cong lan nao
// (fetched=false). Da fetch thanh cong (ke ca danh sach rong hop le) thi danh
// sach duoc thi hanh nghiem: username ngoai danh sach → false.
func (w *WardChecker) IsApproved(username string) bool {
	if w == nil || !w.enabled {
		return true
	}
	name := NormalizeWardUsername(username)
	if name == "" {
		return true
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	if !w.fetched {
		return true
	}
	return w.approved[name]
}

// IsAnyApproved: true neu BAT KY username nao trong danh sach da duyet
// (hoac fail-open). false chi khi trich duoc username va khong co cai nao duoc duyet.
func (w *WardChecker) IsAnyApproved(usernames []string) bool {
	if w == nil || !w.enabled || len(usernames) == 0 {
		return true
	}
	for _, name := range usernames {
		if w.IsApproved(name) {
			// IsApproved da gom ca fail-open (ward tat / chua fetch lan nao):
			// co it nhat mot username pass thi ca request pass.
			return true
		}
	}
	return false
}

// IsOwnProfilePath nhan biet endpoint ho so cua chinh user (ward chi ap dung o day).
func IsOwnProfilePath(path string) bool {
	p := strings.ToLower(path)
	for _, marker := range []string{"profile", "currentuser", "current_user", "userinfo", "user/info", "/me", "account", "changeprofileinfo"} {
		if strings.Contains(p, marker) {
			return true
		}
	}
	return false
}

var wardUsernameKeys = map[string]bool{
	"username": true, "user_name": true, "username_locket": true, "handle": false,
}

// ExtractUsernamesJSON quet JSON lay moi gia tri username gan voi key
// username/user_name (phan biet hoa thuong), toi da 16 ket qua da khac nhau.
func ExtractUsernamesJSON(body []byte) []string {
	if len(body) == 0 {
		return nil
	}
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	var walk func(node any)
	walk = func(node any) {
		if len(out) >= 16 {
			return
		}
		switch v := node.(type) {
		case map[string]any:
			for key, val := range v {
				if s, ok := val.(string); ok && wardUsernameKeys[strings.ToLower(key)] {
					if n := NormalizeWardUsername(s); n != "" && !seen[n] {
						seen[n] = true
						out = append(out, n)
					}
					continue
				}
				walk(val)
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(root)
	return out
}

// WardPopupConfigJSON la cau hinh popup (feature_discovery_popup_config) yeu cau dang ky.
func WardPopupConfigJSON() string {
	cfg := map[string]any{
		"uid":                  "b1s_ward_register",
		"onboarding":           false,
		"after_sent_moment":    false,
		"on_foreground":        false,
		"interval":             3600,
		"profile_banner":       false,
		"paywall_presentation": false,
		"tag":                  "LOCKET GOLD — B1STEAM",
		"tag_gradient":         true,
		"tag_style":            "gold_gradient",
		"title":                "Đăng ký LocketGold tại B1sTeam",
		"feature_set": []map[string]any{{
			"title": "Đăng ký LocketGold tại B1sTeam",
			"body":  "Username Locket của bạn chưa có trong danh sách đã duyệt. Đăng nhập B1sTeam, gửi username để duyệt và nhận Gold vĩnh viễn miễn phí tại b1s.id.vn/locketvip — chỉ mất vài phút.",
		}},
		"primary_button_title": "Đăng ký FREE ngay",
		"campaign":             "b1s_ward_register",
		"start_at":             "2020-01-01T00:00:00",
		"end_at":               "2099-12-31T23:59:59",
		"use_local_time_zone":  true,
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	return string(raw)
}

var wardBadgeKeys = []string{"badge", "badge_tier", "badge_label", "badge_owner", "show_badge"}

var wardGoldIdentityKeys = []string{
	"is_gold", "has_gold", "gold", "is_premium", "has_premium",
	"is_subscribed", "is_subscriber", "has_gold_subscription", "gold_subscription",
	"premium", "subscribed", "subscriber", "locket_gold", "gold_member",
}

// WardLockdown khoa response: go badge Gold, dat lai trang thai khoa/paywall,
// gan popup dang ky. JSON loi → tra nguyen ban.
func WardLockdown(body []byte) []byte {
	if len(body) == 0 {
		return body
	}
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return body
	}
	popup := WardPopupConfigJSON()
	var walk func(node any)
	walk = func(node any) {
		m, ok := node.(map[string]any)
		if !ok {
			if arr, ok := node.([]any); ok {
				for _, item := range arr {
					walk(item)
				}
			}
			return
		}
		for _, key := range wardBadgeKeys {
			delete(m, key)
		}
		for _, flag := range LocketFalseFlags {
			m[flag] = true
		}
		for _, flag := range LocketTrueFlags {
			m[flag] = false
		}
		for _, key := range wardGoldIdentityKeys {
			if _, exists := m[key]; exists {
				m[key] = false
			}
		}
		if _, exists := m["is_gold"]; !exists {
			if _, hasUID := m["uid"]; hasUID {
				m["is_gold"] = false
				m["has_gold"] = false
			}
		}
		for _, item := range m {
			walk(item)
		}
	}
	walk(root)
	if rootMap, ok := root.(map[string]any); ok {
		rootMap["b1s_ward_register_required"] = true
		rootMap["b1s_register_url"] = WardRegisterURL
		if popup != "" {
			rootMap["feature_discovery_popup_config"] = popup
		}
		for _, wrapKey := range []string{"data", "result"} {
			if inner, ok := rootMap[wrapKey].(map[string]any); ok {
				inner["b1s_ward_register_required"] = true
				inner["b1s_register_url"] = WardRegisterURL
				if popup != "" {
					inner["feature_discovery_popup_config"] = popup
				}
			}
		}
	}
	cleaned, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return cleaned
}

// WardBlockedResponse la body khi WARD_BLOCK_NETWORK bat (chan mang cho request bi ward).
func WardBlockedResponse() []byte {
	return []byte(`{"ok":false,"error":"ward_register_required","message":"Username Locket chua dang ky LocketGold tai B1sTeam. Dang nhap va gui username de duyet tai https://b1s.id.vn/locketvip","register_url":"https://b1s.id.vn/locketvip","service":"b1steam-locketgold"}`)
}

// WardChangeProfileLockdownResponse la mock changeProfileInfo khi bi ward (200, khong badge Gold, co popup dang ky).
func WardChangeProfileLockdownResponse() []byte {
	popup := WardPopupConfigJSON()
	payload := map[string]any{
		"ok":      false,
		"message": "Username Locket chua dang ky LocketGold tai B1sTeam.",
	}
	inner := map[string]any{
		"badge":                          nil,
		"show_badge":                     false,
		"is_gold":                        false,
		"has_gold":                       false,
		"gold":                           false,
		"gold_subscription":              false,
		"has_gold_subscription":          false,
		"tier":                           "free",
		"subscription_status":            "none",
		"success":                        false,
		"b1s_ward_register_required":     true,
		"b1s_register_url":               WardRegisterURL,
		"feature_discovery_popup_config": popup,
	}
	payload["data"] = inner
	payload["result"] = inner
	raw, err := json.Marshal(payload)
	if err != nil {
		return WardBlockedResponse()
	}
	return raw
}
