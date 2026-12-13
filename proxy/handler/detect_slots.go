package handler

// Tự động nhận diện cửa sổ ảnh (ô) của khung photobooth từ kênh alpha:
// quét thành phần trong suốt liên thông, gộp các mảnh bị chia bởi họa tiết mỏng,
// bỏ vùng nền ngoài chạm viền ảnh, sắp thứ tự đọc và quy về hệ tọa độ 1200.

import (
	"image"
	"sort"

	"golang.org/x/image/draw"
)

const (
	detectMaxSide = 720
	// Diện tích tối thiểu của một ô (tỉ lệ ảnh thu nhỏ).
	detectMinAreaRatio = 0.008
	// Khoảng hở tối đa giữa hai mảnh còn được coi là cùng một ô.
	detectMergeGapRatio = 0.015
)

// DetectSlots trả các ô (hệ 1200) nếu đúng số ô kỳ vọng, ngược lại (nil,false)
// để caller dùng geo đã lưu trong manifest.
func DetectSlots(img image.Image, expected int) ([]PhotoboothRect, bool) {
	if img == nil || expected <= 0 {
		return nil, false
	}
	b := img.Bounds()
	iw, ih := b.Dx(), b.Dy()
	if iw <= 0 || ih <= 0 {
		return nil, false
	}
	W, H := iw, ih
	if iw > detectMaxSide || ih > detectMaxSide {
		if iw >= ih {
			W, H = detectMaxSide, maxInt(1, ih*detectMaxSide/iw)
		} else {
			H, W = detectMaxSide, maxInt(1, iw*detectMaxSide/ih)
		}
	}
	small := image.NewRGBA(image.Rect(0, 0, W, H))
	// Bản vendor chỉ có Kernel.Scale; CatmullRom giữ cạnh alpha đủ sắc để dò.
	draw.CatmullRom.Scale(small, small.Bounds(), img, b, draw.Src, nil)

	transparent := func(x, y int) bool {
		return small.Pix[y*small.Stride+x*4+3] < 16
	}
	visited := make([]bool, W*H)
	minArea := int(float64(W*H) * detectMinAreaRatio)
	type box struct{ x0, y0, x1, y1, area int }
	var boxes []box
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			start := y*W + x
			if visited[start] || !transparent(x, y) {
				continue
			}
			x0, x1, y0, y1, area := x, x, y, y, 0
			stack := []int{start}
			visited[start] = true
			for len(stack) > 0 {
				cur := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				cx, cy := cur%W, cur/W
				area++
				if cx < x0 {
					x0 = cx
				}
				if cx > x1 {
					x1 = cx
				}
				if cy < y0 {
					y0 = cy
				}
				if cy > y1 {
					y1 = cy
				}
				if cx > 0 {
					if n := cur - 1; !visited[n] && transparent(cx-1, cy) {
						visited[n] = true
						stack = append(stack, n)
					}
				}
				if cx < W-1 {
					if n := cur + 1; !visited[n] && transparent(cx+1, cy) {
						visited[n] = true
						stack = append(stack, n)
					}
				}
				if cy > 0 {
					if n := cur - W; !visited[n] && transparent(cx, cy-1) {
						visited[n] = true
						stack = append(stack, n)
					}
				}
				if cy < H-1 {
					if n := cur + W; !visited[n] && transparent(cx, cy+1) {
						visited[n] = true
						stack = append(stack, n)
					}
				}
			}
			if area >= minArea {
				boxes = append(boxes, box{x0, y0, x1, y1, area})
			}
		}
	}

	// Bỏ NỀN NGOÀI: chỉ loại vùng chạm >=3 cạnh mà là VIỀN MỎNG (diện tích nhỏ
	// hơn nửa bounding box = vòng rỗng bao quanh). Cửa sổ ảnh lớn đặc chạm cạnh
	// (vd khung lốp xe 1200×912) phải được GIỮ.
	kept := boxes[:0]
	droppedMaxBBox := 0
	droppedW, droppedH := 0, 0
	for _, bx := range boxes {
		edges := 0
		if bx.x0 <= 1 {
			edges++
		}
		if bx.y0 <= 1 {
			edges++
		}
		if bx.x1 >= W-2 {
			edges++
		}
		if bx.y1 >= H-2 {
			edges++
		}
		bboxArea := (bx.x1 - bx.x0 + 1) * (bx.y1 - bx.y0 + 1)
		if edges >= 3 && float64(bx.area) < 0.5*float64(bboxArea) {
			if bboxArea > droppedMaxBBox {
				droppedMaxBBox = bboxArea
				droppedW = bx.x1 - bx.x0 + 1
				droppedH = bx.y1 - bx.y0 + 1
			}
			continue
		}
		kept = append(kept, bx)
	}
	boxes = kept
	// Nhập nhằng: vùng chạm cạnh bị loại LỚN HƠN mọi vùng giữ lại → có thể nó
	// chính là cửa sổ thật dính liền nền ngoài (L-hình). Không đoán: trả false để
	// caller dùng geo manifest.
	keptMaxBBox := 0
	for _, bx := range boxes {
		if a := (bx.x1 - bx.x0 + 1) * (bx.y1 - bx.y0 + 1); a > keptMaxBBox {
			keptMaxBBox = a
		}
	}
	// Khung nền bao quanh điển hình (viền mỏng gần 100% cả hai chiều) là vô hại;
	// chỉ từ chối khi vùng bị loại lớn bất thường mà không phải dạng đó.
	coversAll := droppedW >= W*9/10 && droppedH >= H*9/10
	if droppedMaxBBox > keptMaxBBox && !coversAll {
		return nil, false
	}

	// Gộp mảnh bị chia bởi họa tiết mỏng (khoảng hở nhỏ, tổng diện tích không phình).
	gap := int(float64(W) * detectMergeGapRatio)
	if gap < 2 {
		gap = 2
	}
	for merged := true; merged; {
		merged = false
		for i := 0; i < len(boxes) && !merged; i++ {
			for j := i + 1; j < len(boxes); j++ {
				a, c := boxes[i], boxes[j]
				ux0, uy0 := minInt(a.x0, c.x0), minInt(a.y0, c.y0)
				ux1, uy1 := maxInt(a.x1, c.x1), maxInt(a.y1, c.y1)
				unionArea := (ux1 - ux0 + 1) * (uy1 - uy0 + 1)
				sumArea := (a.x1-a.x0+1)*(a.y1-a.y0+1) + (c.x1-c.x0+1)*(c.y1-c.y0+1)
				near := a.x0 <= c.x1+gap && c.x0 <= a.x1+gap && a.y0 <= c.y1+gap && c.y0 <= a.y1+gap
				if near && float64(unionArea) <= float64(sumArea)*1.8 {
					boxes[i] = box{ux0, uy0, ux1, uy1, a.area + c.area}
					boxes = append(boxes[:j], boxes[j+1:]...)
					merged = true
					break
				}
			}
		}
	}

	if len(boxes) != expected {
		return nil, false
	}
	// Thứ tự đọc: nhóm theo dải ngang rồi trái → phải.
	sort.Slice(boxes, func(i, j int) bool {
		bandI := boxes[i].y0 * 20 / H
		bandJ := boxes[j].y0 * 20 / H
		if bandI != bandJ {
			return bandI < bandJ
		}
		return boxes[i].x0 < boxes[j].x0
	})
	scaleX := float64(1200) / float64(W)
	scaleY := float64(1200) / float64(H)
	out := make([]PhotoboothRect, 0, len(boxes))
	for _, bx := range boxes {
		out = append(out, PhotoboothRect{
			X: int(float64(bx.x0)*scaleX + 0.5),
			Y: int(float64(bx.y0)*scaleY + 0.5),
			W: int(float64(bx.x1-bx.x0+1)*scaleX + 0.5),
			H: int(float64(bx.y1-bx.y0+1)*scaleY + 0.5),
		})
	}
	return out, true
}

// IoU giao/hợp diện tích hai rect (0..1) để so bản dò với manifest.
func IoU(a, b PhotoboothRect) float64 {
	ax1, ay1 := a.X+a.W, a.Y+a.H
	bx1, by1 := b.X+b.W, b.Y+b.H
	ix := maxInt(0, minInt(ax1, bx1)-maxInt(a.X, b.X))
	iy := maxInt(0, minInt(ay1, by1)-maxInt(a.Y, b.Y))
	inter := float64(ix * iy)
	union := float64(a.W*a.H+b.W*b.H) - inter
	if union <= 0 {
		return 0
	}
	return inter / union
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
