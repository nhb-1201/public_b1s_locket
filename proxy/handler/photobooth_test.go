package handler

import "testing"

func TestIsOverlayOrPhotoboothFilter(t *testing.T) {
	yes := []string{
		"b1s_locketvip_shinchan_neon",
		"b1s_locketvip_hello_kitty_hearts_pink",
		"b1s_locketvip_my_melody_plaid_hearts",
		"b1s_locketvip_detective_conan",
		"frame_berry_days",
		"khung_shinchan_x",
		"pb_holo_4cut",
		"cmt_locket",
		"sticker_trend_tic_toc",
		"photobooth_4cut",
		"photobooth_cute",
		"b1spotobot_4o_001",
		"b1spotobot_hanquoc_012",
	}
	no := []string{
		"",
		"looks_maxxing",
		"influencer",
		"stk_rose_flower",
		"disco_lights",
	}
	for _, id := range yes {
		if !IsOverlayOrPhotoboothFilter(id) {
			t.Errorf("expected overlay: %q", id)
		}
	}
	for _, id := range no {
		if IsOverlayOrPhotoboothFilter(id) {
			t.Errorf("expected NOT overlay: %q", id)
		}
	}
}

func TestIsUpgradeResponse(t *testing.T) {
	cases := []struct {
		status  int
		upgrade string
		want    bool
	}{
		{101, "", true},
		{200, "websocket", true},
		{200, "WebSocket", true},
		{200, "", false},
		{404, "", false},
	}
	for _, c := range cases {
		if got := IsUpgradeResponse(c.status, c.upgrade); got != c.want {
			t.Errorf("IsUpgradeResponse(%d,%q)=%v want %v", c.status, c.upgrade, got, c.want)
		}
	}
}
