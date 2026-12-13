package handler

import (
	"image"
	"image/color"
	"testing"
)

// makeFrame: nền trắng đục, các vùng cho trước trong suốt hoàn toàn.
func makeFrame(w, h int, holes []image.Rectangle) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	for _, r := range holes {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				img.SetRGBA(x, y, color.RGBA{0, 0, 0, 0})
			}
		}
	}
	return img
}

func TestDetectSlotsTwoWindows(t *testing.T) {
	// 400×400 → hệ 1200 nhân 3.
	img := makeFrame(400, 400, []image.Rectangle{
		image.Rect(40, 40, 140, 240),
		image.Rect(220, 40, 320, 240),
	})
	rects, ok := DetectSlots(img, 2)
	if !ok || len(rects) != 2 {
		t.Fatalf("phải nhận diện 2 ô, được ok=%v rects=%+v", ok, rects)
	}
	want := []PhotoboothRect{{X: 120, Y: 120, W: 300, H: 600}, {X: 660, Y: 120, W: 300, H: 600}}
	for i := range want {
		if IoU(rects[i], want[i]) < 0.9 {
			t.Fatalf("ô %d = %+v, mong đợi ~%+v", i, rects[i], want[i])
		}
	}
}

func TestDetectSlotsMergesDecorativeGap(t *testing.T) {
	// Một ô bị họa tiết 2px chia làm hai mảnh → phải gộp thành 1.
	img := makeFrame(400, 400, []image.Rectangle{
		image.Rect(60, 60, 160, 340),
		image.Rect(162, 60, 340, 340),
	})
	rects, ok := DetectSlots(img, 1)
	if !ok || len(rects) != 1 {
		t.Fatalf("phải gộp thành 1 ô, được ok=%v rects=%+v", ok, rects)
	}
	if rects[0].W < 700 {
		t.Fatalf("ô gộp phải rộng gần bằng hai mảnh, được %+v", rects[0])
	}
}

func TestDetectSlotsIgnoresOuterBackground(t *testing.T) {
	// Nền ngoài trong suốt bao quanh + một ô giữa ảnh → chỉ đếm ô.
	img := makeFrame(400, 400, nil)
	for y := 0; y < 400; y++ {
		for x := 0; x < 400; x++ {
			if x < 20 || y < 20 || x >= 380 || y >= 380 {
				img.SetRGBA(x, y, color.RGBA{0, 0, 0, 0})
			}
		}
	}
	for y := 100; y < 300; y++ {
		for x := 100; x < 300; x++ {
			img.SetRGBA(x, y, color.RGBA{0, 0, 0, 0})
		}
	}
	rects, ok := DetectSlots(img, 1)
	if !ok || len(rects) != 1 {
		t.Fatalf("phải bỏ nền ngoài, chỉ còn 1 ô, được ok=%v rects=%+v", ok, rects)
	}
}

func TestDetectSlotsKeepsLargeWindowTouchingEdges(t *testing.T) {
	// Cửa sổ lớn ĐẶC chạm 3 cạnh (như khung lốp xe 1200×912) không phải nền ngoài.
	img := makeFrame(400, 400, []image.Rectangle{image.Rect(0, 0, 400, 304)})
	rects, ok := DetectSlots(img, 1)
	if !ok || len(rects) != 1 {
		t.Fatalf("phải giữ cửa sổ lớn chạm cạnh, được ok=%v rects=%+v", ok, rects)
	}
	if IoU(rects[0], PhotoboothRect{X: 0, Y: 0, W: 1200, H: 912}) < 0.9 {
		t.Fatalf("cửa sổ lớn bị lệch: %+v", rects[0])
	}
}

func TestDetectSlotsWrongExpected(t *testing.T) {
	img := makeFrame(300, 300, []image.Rectangle{image.Rect(50, 50, 250, 250)})
	if _, ok := DetectSlots(img, 3); ok {
		t.Fatal("số ô không khớp kỳ vọng phải trả false (dùng geo manifest)")
	}
}

func TestDetectSlotsNonSquareFrame(t *testing.T) {
	// Khung dọc 300×600, một ô 100×500 → map theo trục riêng.
	img := makeFrame(300, 600, []image.Rectangle{image.Rect(50, 50, 250, 550)})
	rects, ok := DetectSlots(img, 1)
	if !ok {
		t.Fatal("phải nhận diện được trên khung không vuông")
	}
	if rects[0].W != 800 || rects[0].H != 1000 {
		t.Fatalf("map không vuông sai: %+v (mong 800×1000)", rects[0])
	}
}
