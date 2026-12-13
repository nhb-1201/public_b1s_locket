package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMergeCustomFilters(t *testing.T) {
	base := `{"pickerFilters":["a"],"picker_filters":["a"],"filterGroups":[{"id":"g1","title":{"en":"x","vi":"x"},"filterIds":["a"]}],"remoteFilters":[{"uid":"a","id":"a","name":"A"}]}`
	items := []CustomCatalogItem{
		{ID: "lc1", Kind: "photobooth", Name: "Khung Của Tôi 1", ImageURL: "https://i.ibb.co/x1.png", Category: "@bach_custom_"},
		{ID: "lc2", Kind: "photobooth", Name: "Khung Của Tôi 2", ImageURL: "https://i.ibb.co/x2.png", Category: "@bach_custom_"},
		{ID: "lc3", Kind: "photobooth", Name: "Khung Tràn", ImageURL: "https://i.ibb.co/x3.png", Category: "@bach_custom_2"},
	}
	out := MergeCustomFilters(base, items)
	if out == base {
		t.Fatal("phải thay đổi khi có mục cá nhân")
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(out), &root); err != nil {
		t.Fatalf("JSON hỏng: %v", err)
	}
	remote := root["remoteFilters"].([]any)
	if len(remote) != 4 {
		t.Fatalf("remoteFilters phải 1+3=4, được %d", len(remote))
	}
	picker := root["pickerFilters"].([]any)
	if len(picker) != 4 {
		t.Fatalf("pickerFilters phải 1+3=4, được %d", len(picker))
	}
	groups := root["filterGroups"].([]any)
	if len(groups) != 3 { // g1 + 2 danh mục cá nhân
		t.Fatalf("filterGroups phải 3, được %d", len(groups))
	}
	var titles []string
	for _, g := range groups {
		m := g.(map[string]any)
		if title, ok := m["title"].(map[string]any); ok {
			titles = append(titles, title["vi"].(string))
		}
	}
	joined := strings.Join(titles, "|")
	if !strings.Contains(joined, "@bach_custom_") || !strings.Contains(joined, "@bach_custom_2") {
		t.Fatalf("thiếu danh mục cá nhân: %q", joined)
	}
	// Idempotent: chèn lại cùng mục không nhân đôi.
	if out2 := MergeCustomFilters(out, items); out2 != out {
		t.Fatal("chèn lại không được nhân đôi")
	}
	// JSON hỏng → trả nguyên bản.
	if got := MergeCustomFilters("{hong", items); got != "{hong" {
		t.Fatalf("JSON hỏng phải trả nguyên bản: %q", got)
	}
}

func TestCustomCatalogFor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-B1s-Proxy-Secret") != "sec" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		if r.URL.Query().Get("username") != "bach" {
			http.Error(w, "no user", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"data": map[string]any{
				"username": "bach",
				"categories": []any{
					map[string]any{"name": "@bach_custom_", "items": []any{
						map[string]any{"id": "lc1", "kind": "photobooth", "name": "K1", "imageUrl": "https://i.ibb.co/1.png", "config": map[string]any{}},
						map[string]any{"id": "lc2", "kind": "photobooth", "name": "K2", "imageUrl": "", "config": map[string]any{}},
					}},
				},
			},
		})
	}))
	defer srv.Close()
	c := NewCustomCatalog(srv.URL, "sec")
	items := c.For(context.Background(), "bach")
	if len(items) != 1 || items[0].ID != "lc1" || items[0].Category != "@bach_custom_" {
		t.Fatalf("items sai: %+v", items)
	}
	// Lỗi mạng → fail-open rỗng.
	c2 := NewCustomCatalog("http://127.0.0.1:1/x", "sec")
	if got := c2.For(context.Background(), "bach"); got != nil {
		t.Fatalf("lỗi mạng phải trả nil: %+v", got)
	}
}
