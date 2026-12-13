package handler

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStripSessionKey(t *testing.T) {
	enc := "https://firebasestorage.googleapis.com/v0/b/locket-img/o/users%2FCmgxKFFIk0YEiHIDKTUOzOmcO5J3%2Fpublic%2Fimg1.jpg?alt=media&token=x"
	k := stripSessionKey(enc, "", "b1spotobot_hanquoc_001", "")
	if !strings.HasPrefix(k, "u:CmgxKFFIk0YEiHIDKTUOzOmcO5J3|") {
		t.Fatalf("encoded firebase uid key sai: %q", k)
	}
	plain := "https://firebasestorage.googleapis.com/v0/b/locket-img/o/users/abc12345XYZ/public/a.jpg"
	if k2 := stripSessionKey(plain, "", "F1", ""); k2 != "u:abc12345XYZ|f1" {
		t.Fatalf("plain uid key sai: %q", k2)
	}
	// UID hint tu body duoc uu tien cao nhat (on dinh ke ca khi URL khong chua UID).
	if k3 := stripSessionKey(plain, "Bearer tokX", "F1", "user-hint-9"); k3 != "u:user-hint-9|f1" {
		t.Fatalf("uid hint phai thang: %q", k3)
	}
	a1 := stripSessionKey("https://example.com/x.jpg", "Bearer tok1", "F1", "")
	a2 := stripSessionKey("https://example.com/x.jpg", "Bearer tok2", "F1", "")
	if a1 == "" || a1 == a2 || !strings.HasPrefix(a1, "a:") {
		t.Fatalf("auth fallback key sai: %q %q", a1, a2)
	}
	if stripSessionKey("https://example.com/x.jpg", "", "F1", "") != "" {
		t.Fatal("không UID không auth phải trả rỗng")
	}
	// ExtractUIDHint doc tu JSON body cac scope.
	body := []byte(`{"data":{"original_app_user_id":"uid-98765"}}`)
	if got := ExtractUIDHint(body); got != "uid-98765" {
		t.Fatalf("ExtractUIDHint sai: %q", got)
	}
}

func TestSanitizeRectsGoMatchesWebRules(t *testing.T) {
	// Trùng hệt (IoU >= 0.9) → cắt thành lát dọc, số ô giữ nguyên.
	dup := sanitizeRectsGo([]PhotoboothRect{
		{X: 100, Y: 100, W: 400, H: 300},
		{X: 102, Y: 101, W: 400, H: 300},
	}, 2)
	if len(dup) != 2 || dup[0].W != 200 || dup[1].X != 300 {
		t.Fatalf("phải cắt 2 ô trùng thành lát dọc: %+v", dup)
	}
	// Khung 1 ô, geo 2 vùng chồng lấp > 50% → gộp khung bao.
	merged := sanitizeRectsGo([]PhotoboothRect{
		{X: 100, Y: 100, W: 300, H: 300},
		{X: 200, Y: 150, W: 300, H: 300},
	}, 1)
	if len(merged) != 1 || merged[0].X != 100 || merged[0].Y != 100 || merged[0].W != 400 || merged[0].H != 350 {
		t.Fatalf("phải gộp khung bao: %+v", merged)
	}
	// PiP (ô nhỏ nằm trong ô lớn, IoU thấp) giữ nguyên.
	pip := sanitizeRectsGo([]PhotoboothRect{
		{X: 0, Y: 0, W: 1000, H: 1000},
		{X: 700, Y: 700, W: 200, H: 200},
	}, 2)
	if len(pip) != 2 {
		t.Fatalf("PiP phải giữ nguyên: %+v", pip)
	}
}

func TestAlignDetectedOrderKeepsGeoOrder(t *testing.T) {
	// geo xếp theo CỘT dọc (thứ tự người dùng chụp trong app), bộ dò trả theo
	// HÀNG ngang → phải sắp lại đúng thứ tự geo, nếu không ảnh 2,3,4 lệch ô.
	geo := []PhotoboothRect{
		{X: 100, Y: 100, W: 200, H: 200},
		{X: 100, Y: 400, W: 200, H: 200},
	}
	detected := []PhotoboothRect{
		{X: 102, Y: 402, W: 196, H: 198}, // ô thứ 2 phát hiện trước
		{X: 101, Y: 99, W: 198, H: 201},
	}
	got := alignDetectedOrder(geo, detected)
	if got[0].Y != 99 || got[1].Y != 402 {
		t.Fatalf("phải theo thứ tự geo: %+v", got)
	}
	// Ô thừa (dò nhiều hơn geo) được giữ ở cuối, không mất.
	extra := alignDetectedOrder(geo[:1], detected)
	if len(extra) != 2 {
		t.Fatalf("không được làm mất ô dò thừa: %+v", extra)
	}
}

func TestClampRectNeverOverflows(t *testing.T) {
	bad := PhotoboothRect{X: -50, Y: 1100, W: 500, H: 500}
	c := clampRect(bad)
	if c.X < 0 || c.Y+c.H > 1200 || c.X+c.W > 1200 {
		t.Fatalf("kẹp thất bại: %+v", c)
	}
	if c.W < 1 || c.H < 1 {
		t.Fatalf("kích thước tối thiểu: %+v", c)
	}
	ok := clampRect(PhotoboothRect{X: 100, Y: 200, W: 300, H: 400})
	if ok != (PhotoboothRect{X: 100, Y: 200, W: 300, H: 400}) {
		t.Fatalf("ô hợp lệ không được đổi: %+v", ok)
	}
}

func TestGuideFracLabelMapping(t *testing.T) {
	cases := []struct {
		index, total int
		want         string
	}{
		{0, 4, ""}, {1, 4, "2/4"}, {2, 4, "3/4"}, {3, 4, "4/4"},
		{0, 3, ""}, {1, 3, "3/4"}, {2, 3, "4/4"},
		{0, 2, ""}, {1, 2, "3/4"},
		{0, 5, ""}, {1, 5, "2/4"}, {2, 5, "2/4"}, {3, 5, "3/4"}, {4, 5, "4/4"},
		{0, 1, ""}, {2, 6, ""},
	}
	for _, c := range cases {
		if got := guideFracLabel(c.index, c.total); got != c.want {
			t.Fatalf("guideFracLabel(%d,%d)=%q want %q", c.index, c.total, got, c.want)
		}
	}
}

func TestStripRectsCollapseSingle(t *testing.T) {
	// Geo lệch của khung 1 ô (2 vùng chồng 56%) → gộp 1 ô theo khung bao.
	f := PhotoboothFrame{
		Slots: 1,
		Geo: []PhotoboothRect{
			{X: 140, Y: 208, W: 284, H: 292},
			{X: 208, Y: 132, W: 284, H: 292},
		},
	}
	r := stripRects(f)
	if len(r) != 1 || r[0] != (PhotoboothRect{X: 140, Y: 132, W: 352, H: 368}) {
		t.Fatalf("collapse sai: %+v", r)
	}
	// Khung 4 ô chuẩn giữ nguyên.
	g := PhotoboothFrame{
		Slots: 4,
		Geo: []PhotoboothRect{
			{X: 144, Y: 232, W: 455, H: 367},
			{X: 655, Y: 232, W: 455, H: 367},
			{X: 144, Y: 655, W: 455, H: 367},
			{X: 655, Y: 655, W: 455, H: 367},
		},
	}
	if r2 := stripRects(g); len(r2) != 4 {
		t.Fatalf("grid 4 ô bị đổi: %+v", r2)
	}
}

func TestAddToStripSessionSequential(t *testing.T) {
	key := fmt.Sprintf("u:testsequential%d|b1spotobot_test", time.Now().UnixNano())
	snap, done := addToStripSession(key, "https://x/1.jpg", []byte("p1"), 2)
	if len(snap) != 1 || done {
		t.Fatalf("ảnh 1: len=%d done=%v", len(snap), done)
	}
	// Retry cùng URL — không được chiếm ô 2.
	snap, done = addToStripSession(key, "https://x/1.jpg", []byte("p1"), 2)
	if len(snap) != 1 || done {
		t.Fatalf("retry URL: len=%d done=%v", len(snap), done)
	}
	snap, done = addToStripSession(key, "https://x/2.jpg", []byte("p2"), 2)
	if len(snap) != 2 || !done || string(snap[0]) != "p1" || string(snap[1]) != "p2" {
		t.Fatalf("ảnh 2: snap=%q done=%v", snap, done)
	}
	// Phiên đã chốt và xóa — ảnh tiếp theo mở strip mới từ ô 1.
	snap, done = addToStripSession(key, "https://x/3.jpg", []byte("p3"), 2)
	if len(snap) != 1 || done || string(snap[0]) != "p3" {
		t.Fatalf("strip mới: snap=%q done=%v", snap, done)
	}
}

func solidJPEGBytes(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCompositeStripOrderAndGuides(t *testing.T) {
	rects := []PhotoboothRect{
		{X: 0, Y: 0, W: 600, H: 600},
		{X: 624, Y: 0, W: 600, H: 600},
		{X: 0, Y: 624, W: 600, H: 600},
		{X: 624, Y: 624, W: 600, H: 600},
	}
	// Khung trong suốt hoàn toàn (chỉ để kiểm tra lớp ảnh/guide bên dưới).
	frameImg := image.NewRGBA(image.Rect(0, 0, 1024, 1024))
	red := solidJPEGBytes(t, color.RGBA{R: 220, G: 30, B: 30, A: 255})
	blue := solidJPEGBytes(t, color.RGBA{R: 30, G: 80, B: 230, A: 255})

	out, outW, outH, err := compositeStrip([][]byte{red, blue}, frameImg, rects)
	if err != nil {
		t.Fatal(err)
	}
	if outW != 1024 || outH != 1024 {
		t.Fatalf("canvas phải theo kích thước tự nhiên của khung (1024), được %dx%d", outW, outH)
	}
	img, _, err := image.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	px := func(x, y int) (int, int, int) {
		r, g, b, _ := img.At(x, y).RGBA()
		return int(r >> 8), int(g >> 8), int(b >> 8)
	}
	// Ô 1 = ảnh đỏ đầu tiên (ô trống đầu tiên), ô 2 = ảnh xanh thứ hai.
	if r, g, b := px(256, 256); !(r > 150 && g < 110 && b < 110) {
		t.Fatalf("ô1 phải là ảnh đỏ, được rgb(%d,%d,%d)", r, g, b)
	}
	if r, g, b := px(768, 256); !(b > 140 && r < 120 && g < 160) {
		t.Fatalf("ô2 phải là ảnh xanh, được rgb(%d,%d,%d)", r, g, b)
	}
	// Ô 3,4 chưa chụp → ảnh guide (không phải trắng trơn, không phải đỏ/xanh).
	r3, g3, b3 := px(256, 768)
	if r3 == 255 && g3 == 255 && b3 == 255 {
		t.Fatal("ô3 trống phải hiện ảnh guide, đang trắng trơn")
	}
	if r3 == 220 && g3 == 30 {
		t.Fatal("ô3 không được trùng ảnh ô1")
	}
	r4, g4, b4 := px(768, 768)
	if r4 == 255 && g4 == 255 && b4 == 255 {
		t.Fatal("ô4 trống phải hiện ảnh guide, đang trắng trơn")
	}
}

func TestDetectSlotsAppPath(t *testing.T) {
	// Khung 1000×1000 đặc, khoét 2 cửa sổ trong suốt — DetectSlots (đường app
	// dùng chung với framescheck) phải khớp cửa sổ thật ở hệ 1200.
	img := image.NewRGBA(image.Rect(0, 0, 1000, 1000))
	for y := 0; y < 1000; y++ {
		for x := 0; x < 1000; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	clearWin := func(x0, y0, x1, y1 int) {
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				img.SetRGBA(x, y, color.RGBA{A: 0})
			}
		}
	}
	clearWin(100, 100, 400, 400) // → 1200-space (120,120,360,360)
	clearWin(600, 500, 900, 800) // → 1200-space (720,600,360,360)

	got, ok := DetectSlots(img, 2)
	if !ok || len(got) != 2 {
		t.Fatalf("phải tìm được 2 cửa sổ, được %d (ok=%v): %+v", len(got), ok, got)
	}
	approx := func(name string, a, b, tol int) {
		d := a - b
		if d < 0 {
			d = -d
		}
		if d > tol {
			t.Fatalf("%s lệch: got %d want ~%d (tol %d)", name, a, b, tol)
		}
	}
	approx("win1.X", got[0].X, 120, 3)
	approx("win1.Y", got[0].Y, 120, 3)
	approx("win1.W", got[0].W, 360, 3)
	approx("win1.H", got[0].H, 360, 3)
	approx("win2.X", got[1].X, 720, 3)
	approx("win2.Y", got[1].Y, 600, 3)
	// Số ô kỳ vọng không khớp → false (giữ geo gốc).
	if _, ok := DetectSlots(img, 4); ok {
		t.Fatal("số vùng lệch kỳ vọng phải trả false")
	}
}

func TestFetchBytesRetry(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("frame-bytes"))
	}))
	defer srv.Close()

	data, err := fetchBytes(context.Background(), srv.URL+"/frame.png")
	if err != nil {
		t.Fatalf("retry phải thành công ở lần 3: %v", err)
	}
	if string(data) != "frame-bytes" {
		t.Fatalf("dữ liệu sai: %q", data)
	}
	if got := hits.Load(); got != 3 {
		t.Fatalf("phải gọi 3 lần (2 lỗi + 1 thành công), được %d", got)
	}

	// 404 là lỗi cứng — không retry vô ích.
	var hits404 atomic.Int32
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits404.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv404.Close()
	if _, err := fetchBytes(context.Background(), srv404.URL+"/missing.png"); err == nil {
		t.Fatal("404 phải báo lỗi")
	}
	if got := hits404.Load(); got != 1 {
		t.Fatalf("404 không được retry, được %d lần", got)
	}
}

func TestJsDelivrMirror(t *testing.T) {
	raw := "https://raw.githubusercontent.com/nhb-1201/public_b1s_locket/main/assets/photobooth/frames/4o/x.png"
	want := "https://cdn.jsdelivr.net/gh/nhb-1201/public_b1s_locket@main/assets/photobooth/frames/4o/x.png"
	if got := jsDelivrMirror(raw); got != want {
		t.Fatalf("mirror sai: %q", got)
	}
	if got := jsDelivrMirror("https://example.com/x.png"); got != "" {
		t.Fatalf("URL lạ phải trả rỗng, được %q", got)
	}
}
