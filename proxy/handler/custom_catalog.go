package handler

// Catalog cá nhân: lấy từ backend B1sTeam các mục tùy chỉnh của username đang
// dùng app, rồi chèn vào camera_filter_config như nhóm riêng
// "@username_custom_", "_2", … (mỗi nhóm tối đa do backend xếp).
// Mọi lỗi đều fail-open: giữ nguyên cấu hình gốc, không làm hỏng app.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// CustomCatalogItem một mục tùy chỉnh cá nhân.
type CustomCatalogItem struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"`
	Name     string         `json:"name"`
	ImageURL string         `json:"imageUrl"`
	Category string         `json:"category"`
	Config   map[string]any `json:"config"`
}

type catalogCache struct {
	at    time.Time
	items []CustomCatalogItem
}

// CustomCatalog client có cache theo username (5 phút).
type CustomCatalog struct {
	mu     sync.Mutex
	url    string
	secret string
	client *http.Client
	cache  map[string]catalogCache
}

func NewCustomCatalog(endpointURL, secret string) *CustomCatalog {
	return &CustomCatalog{
		url:    strings.TrimSpace(endpointURL),
		secret: strings.TrimSpace(secret),
		client: &http.Client{Timeout: 4 * time.Second},
		cache:  map[string]catalogCache{},
	}
}

// For trả các mục cá nhân của username (cache 5 phút). Lỗi → nil (fail-open).
func (c *CustomCatalog) For(ctx context.Context, username string) []CustomCatalogItem {
	if c == nil || c.url == "" || username == "" {
		return nil
	}
	c.mu.Lock()
	if e, ok := c.cache[username]; ok && time.Since(e.at) < 5*time.Minute {
		c.mu.Unlock()
		return e.items
	}
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"?username="+url.QueryEscape(username), nil)
	if err != nil {
		return nil
	}
	if c.secret != "" {
		req.Header.Set("X-B1s-Proxy-Secret", c.secret)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	var parsed struct {
		Data struct {
			Categories []struct {
				Name  string `json:"name"`
				Items []struct {
					ID       string         `json:"id"`
					Kind     string         `json:"kind"`
					Name     string         `json:"name"`
					ImageURL string         `json:"imageUrl"`
					Config   map[string]any `json:"config"`
				} `json:"items"`
			} `json:"categories"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}
	var out []CustomCatalogItem
	for _, cat := range parsed.Data.Categories {
		for _, it := range cat.Items {
			if it.ImageURL == "" {
				continue
			}
			out = append(out, CustomCatalogItem{
				ID: it.ID, Kind: it.Kind, Name: it.Name, ImageURL: it.ImageURL,
				Category: cat.Name, Config: it.Config,
			})
			if len(out) >= 300 {
				break
			}
		}
	}
	c.mu.Lock()
	c.cache[username] = catalogCache{at: time.Now(), items: out}
	c.mu.Unlock()
	return out
}

// customFilterObject dựng đối tượng filter đúng shape app Locket đọc (theo
// mục photobooth mẫu trong camera_filter_config.json).
func customFilterObject(it CustomCatalogItem) map[string]any {
	uid := "b1s_custom_" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, it.ID)
	icon := map[string]any{
		"url": it.ImageURL, "iconUrl": it.ImageURL, "remoteImage": it.ImageURL,
		"sfSymbol": "square.grid.2x2", "symbol": "square.grid.2x2", "emoji": "",
	}
	return map[string]any{
		"uid": uid, "id": uid, "name": it.Name, "category": "Photobooth",
		"prompt": strings.TrimPrefix(uid, "b1s_custom_"), "style": "cutout",
		"type": "normal", "filterType": "cutout", "overlay": true,
		"imageUrl": it.ImageURL, "iconUrl": it.ImageURL,
		"overlayImageUrl": it.ImageURL, "overlayImageURL": it.ImageURL,
		"tintColor": "#FFB6C1", "colors": []string{"#FFB6C1", "#FF69B4"},
		"captureButtonColors": []string{"#FFB6C1", "#FF69B4"},
		"icon":                icon, "outputUrl": nil, "productUrl": nil, "textColor": "#FFFFFF",
		"referenceImages": []any{}, "requires_gold": false, "requiresGold": false,
		"is_gold": false, "isGold": false, "unlocked": true, "is_unlocked": true,
		"isUnlocked": true, "free": true, "allowsTryFilter": true,
		"allows_try_filter": true, "tryButtonEnabled": true, "try_button_enabled": true,
		"microphoneEnabled": false, "microphone_enabled": false,
		"hideMicrophone": true, "hide_microphone": true,
		"allowsMicrophone": false, "allows_microphone": false,
	}
}

// MergeCustomFilters chèn các mục cá nhân vào JSON camera_filter_config:
// thêm filter vào remoteFilters, uid vào pickerFilters/picker_filters, và một
// filterGroups cho mỗi danh mục "@username_custom_N". Trả nguyên bản khi có
// lỗi hoặc không có mục nào.
func MergeCustomFilters(cameraConfigJSON string, items []CustomCatalogItem) string {
	if cameraConfigJSON == "" || len(items) == 0 {
		return cameraConfigJSON
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(cameraConfigJSON), &root); err != nil {
		return cameraConfigJSON
	}
	remoteKey := ""
	for _, k := range []string{"remoteFilters", "remote_filters"} {
		if _, ok := root[k].([]any); ok {
			remoteKey = k
			break
		}
	}
	if remoteKey == "" {
		return cameraConfigJSON
	}
	remote := root[remoteKey].([]any)
	existing := map[string]bool{}
	for _, r := range remote {
		if m, ok := r.(map[string]any); ok {
			if uid, ok := m["uid"].(string); ok {
				existing[uid] = true
			}
		}
	}

	groups := map[string][]string{}
	order := []string{}
	for _, it := range items {
		obj := customFilterObject(it)
		uid := obj["uid"].(string)
		if existing[uid] {
			continue
		}
		existing[uid] = true
		remote = append(remote, obj)
		cat := it.Category
		if cat == "" {
			cat = "@custom_"
		}
		if _, ok := groups[cat]; !ok {
			order = append(order, cat)
		}
		groups[cat] = append(groups[cat], uid)
	}
	if len(order) == 0 {
		return cameraConfigJSON
	}
	root[remoteKey] = remote
	for _, pk := range []string{"pickerFilters", "picker_filters"} {
		if arr, ok := root[pk].([]any); ok {
			for _, cat := range order {
				for _, uid := range groups[cat] {
					arr = append(arr, uid)
				}
			}
			root[pk] = arr
		}
	}
	if arr, ok := root["filterGroups"].([]any); ok {
		for _, cat := range order {
			ids := make([]any, len(groups[cat]))
			for i, u := range groups[cat] {
				ids[i] = u
			}
			arr = append(arr, map[string]any{
				"id":        "group_b1s_custom_" + strings.TrimPrefix(strings.ToLower(cat), "@"),
				"title":     map[string]any{"en": cat, "vi": cat},
				"filterIds": ids, "filter_ids": ids,
				"requires_gold": false, "requiresGold": false, "is_gold": false,
				"isGold": false, "unlocked": true, "is_unlocked": true,
				"isUnlocked": true, "free": true,
			})
		}
		root["filterGroups"] = arr
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(root); err != nil {
		return cameraConfigJSON
	}
	return strings.TrimSpace(buf.String())
}
