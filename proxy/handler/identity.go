package handler

// Xác định người dùng của từng request app Locket mà không cần DB:
//   - Token Authorization là JWT (Firebase ID token): đọc payload (không kiểm
//     chữ ký — chỉ dùng để ĐỊNH TUYẾN catalog cá nhân, dữ liệu trả về vẫn do
//     backend xác thực bằng shared secret + username đã duyệt).
//   - Username học được từ phản hồi hồ sơ (nơi app trả cả username) và nhớ
//     theo uid trong RAM vài giờ.

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// FirebaseUIDFromAuth trích uid từ header Authorization dạng "Bearer <jwt>".
// Trả "" nếu không phải JWT hoặc không có claim uid.
func FirebaseUIDFromAuth(authHeader string) string {
	h := strings.TrimSpace(authHeader)
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		h = strings.TrimSpace(h[7:])
	}
	parts := strings.Split(h, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	for _, key := range []string{"user_id", "localId", "sub"} {
		if v, ok := claims[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

type dirEntry struct {
	username string
	at       time.Time
}

// UsernameDirectory: uid Firebase → username Locket, học từ phản hồi hồ sơ.
// Có giới hạn kích thước và TTL để không phình RAM.
type UsernameDirectory struct {
	mu  sync.Mutex
	m   map[string]dirEntry
	ttl time.Duration
	max int
}

func NewUsernameDirectory() *UsernameDirectory {
	return &UsernameDirectory{m: map[string]dirEntry{}, ttl: 12 * time.Hour, max: 5000}
}

// Learn ghi nhớ uid ↔ username (username rỗng hoặc uid rỗng thì bỏ qua).
func (d *UsernameDirectory) Learn(uid, username string) {
	uid = strings.TrimSpace(uid)
	username = NormalizeWardUsername(username)
	if d == nil || uid == "" || username == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.m) >= d.max {
		// Dọn mục cũ nhất trước khi thêm.
		oldestKey := ""
		var oldest time.Time
		for k, e := range d.m {
			if oldestKey == "" || e.at.Before(oldest) {
				oldestKey, oldest = k, e.at
			}
		}
		delete(d.m, oldestKey)
	}
	d.m[uid] = dirEntry{username: username, at: time.Now()}
}

// Lookup trả username đã học cho uid (hết TTL thì "").
func (d *UsernameDirectory) Lookup(uid string) string {
	if d == nil || uid == "" {
		return ""
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.m[uid]
	if !ok || time.Since(e.at) > d.ttl {
		delete(d.m, uid)
		return ""
	}
	return e.username
}
