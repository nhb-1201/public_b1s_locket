package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"log"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"
)

// ── Ảnh guide B1sTeam cho ô photobooth còn trống trong app Locket ──────────
// (cùng bộ ảnh với web studio: 2/4 hồng, 3/4 xanh ôm gấu, 4/4 xanh nằm mây)

//go:embed assets/guides/guide-2-4.webp
var guide24WebP []byte

//go:embed assets/guides/guide-3-4.webp
var guide34WebP []byte

//go:embed assets/guides/guide-4-4.webp
var guide44WebP []byte

var guideOnce sync.Once
var guideByFrac map[string]image.Image

func guideImages() map[string]image.Image {
	guideOnce.Do(func() {
		guideByFrac = map[string]image.Image{}
		for frac, raw := range map[string][]byte{
			"2/4": guide24WebP,
			"3/4": guide34WebP,
			"4/4": guide44WebP,
		} {
			if img, _, err := image.Decode(bytes.NewReader(raw)); err == nil {
				guideByFrac[frac] = img
			}
		}
	})
	return guideByFrac
}

// guideFracLabel nhãn ảnh guide cho ô index (0-based) theo tổng số ô:
//
//	2 ô: [3/4] · 3 ô: [3/4, 4/4] · 4 ô: [2/4, 3/4, 4/4] · 5 ô: [2/4, 2/4, 3/4, 4/4]
//
// Ô đầu tiên và khung ngoài bảng không có guide (trả "").
func guideFracLabel(index, total int) string {
	switch total {
	case 2:
		if index == 1 {
			return "3/4"
		}
	case 3:
		if index == 1 {
			return "3/4"
		}
		if index == 2 {
			return "4/4"
		}
	case 4:
		if index >= 1 && index <= 3 {
			return fmt.Sprintf("%d/4", index+1)
		}
	case 5:
		switch index {
		case 1, 2:
			return "2/4"
		case 3:
			return "3/4"
		case 4:
			return "4/4"
		}
	}
	return ""
}

// ── Tra cứu khung photobooth theo id trong manifest embed ─────────────────

var photoboothByIDOnce sync.Once
var photoboothByID map[string]PhotoboothFrame

// PhotoboothFrameByID trả về khung photobooth theo id (khớp cả id gốc dvk qua Raw).
func PhotoboothFrameByID(id string) (PhotoboothFrame, bool) {
	photoboothByIDOnce.Do(func() {
		photoboothByID = map[string]PhotoboothFrame{}
		cat, err := PhotoboothManifest()
		if err != nil || cat == nil {
			return
		}
		for _, f := range cat.Frames {
			photoboothByID[strings.ToLower(f.ID)] = f
			if f.Raw != "" {
				k := strings.ToLower(f.Raw)
				if _, exists := photoboothByID[k]; !exists {
					photoboothByID[k] = f
				}
			}
		}
	})
	f, ok := photoboothByID[strings.ToLower(strings.TrimSpace(id))]
	return f, ok
}

func rectOverlapRatio(a, b PhotoboothRect) float64 {
	ix := max(0, min(a.X+a.W, b.X+b.W)-max(a.X, b.X))
	iy := max(0, min(a.Y+a.H, b.Y+b.H)-max(a.Y, b.Y))
	minArea := min(a.W*a.H, b.W*b.H)
	if minArea <= 0 {
		return 0
	}
	return float64(ix*iy) / float64(minArea)
}

// rectIoU giống bản web: chỉ coi là "ô trùng hệt" khi IoU >= 0.9 (ô nhỏ nằm
// trong ô lớn kiểu ảnh-chèn PiP là thiết kế cố ý, không thuộc nhóm này).
func rectIoU(a, b PhotoboothRect) float64 {
	ix := max(0, min(a.X+a.W, b.X+b.W)-max(a.X, b.X))
	iy := max(0, min(a.Y+a.H, b.Y+b.H)-max(a.Y, b.Y))
	inter := ix * iy
	union := a.W*a.H + b.W*b.H - inter
	if union <= 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// clampRect kẹp một ô vào hệ tọa độ [0,1200]: đảm bảo ảnh/khung không bao giờ
// vượt ra ngoài vùng khung dù geo nguồn lệch hay vùng alpha phát hiện sát mép.
func clampRect(r PhotoboothRect) PhotoboothRect {
	r.X = max(0, min(1200-1, r.X))
	r.Y = max(0, min(1200-1, r.Y))
	r.W = max(1, min(1200-r.X, r.W))
	r.H = max(1, min(1200-r.Y, r.H))
	return r
}

func clampRects(rects []PhotoboothRect) []PhotoboothRect {
	out := make([]PhotoboothRect, len(rects))
	for i, r := range rects {
		out[i] = clampRect(r)
	}
	return out
}

// sanitizeRectsGo: bản Go của sanitizeRects bên web (hai bên PHẢI cùng kết quả
// thì preview và ảnh ghép trong app mới giống nhau):
//   - 2 ô trùng hệt (IoU >= 0.9) → cắt thành lát dọc riêng, mỗi ô một ảnh.
//   - khung 1 ô mà geo gồm nhiều vùng chồng lấp > 50% (geo lệch) → gộp khung bao.
//   - ô nhỏ nằm trong ô lớn (PiP) giữ nguyên.
//   - cuối cùng kẹp mọi ô vào [0,1200] (không tràn).
func sanitizeRectsGo(rects []PhotoboothRect, slots int) []PhotoboothRect {
	if len(rects) <= 1 {
		return clampRects(rects)
	}
	hasIdentical := false
	for i := range rects {
		for j := i + 1; j < len(rects); j++ {
			if rectIoU(rects[i], rects[j]) >= 0.9 {
				hasIdentical = true
			}
		}
	}
	out := rects
	if hasIdentical {
		used := make([]bool, len(rects))
		res := make([]PhotoboothRect, 0, len(rects))
		for i, r := range rects {
			if used[i] {
				continue
			}
			group := []int{i}
			for j := i + 1; j < len(rects); j++ {
				if !used[j] && rectIoU(r, rects[j]) >= 0.9 {
					group = append(group, j)
				}
			}
			for _, g := range group {
				used[g] = true
			}
			if len(group) == 1 {
				res = append(res, r)
			} else {
				w := r.W / len(group)
				for k := range group {
					res = append(res, PhotoboothRect{X: r.X + k*w, Y: r.Y, W: w, H: r.H})
				}
			}
		}
		out = res
	}
	if slots == 1 && len(out) > 1 {
		anyOverlap := false
		for i := range out {
			for j := i + 1; j < len(out); j++ {
				if rectOverlapRatio(out[i], out[j]) > 0.5 {
					anyOverlap = true
				}
			}
		}
		if anyOverlap {
			x0, y0 := out[0].X, out[0].Y
			x1, y1 := out[0].X+out[0].W, out[0].Y+out[0].H
			for _, r := range out {
				x0 = min(x0, r.X)
				y0 = min(y0, r.Y)
				x1 = max(x1, r.X+r.W)
				y1 = max(y1, r.Y+r.H)
			}
			return clampRects([]PhotoboothRect{{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}})
		}
	}
	return clampRects(out)
}

// stripRects là geo hiệu lực cho luồng ghép strip phía app.
func stripRects(f PhotoboothFrame) []PhotoboothRect {
	return sanitizeRectsGo(f.Geo, f.Slots)
}

// alignDetectedOrder sắp lại các ô DO BỘ DÒ ALPHA tìm được theo đúng thứ tự
// của geo gốc. Bộ dò sắp theo hàng/cột nên với khung bố trí khác (cột dọc,
// so le…) thứ tự có thể khác geo mà người dùng thấy trong app khi chụp →
// ảnh 2,3,4 bị ghép lệch ô dù ô 1 đúng. Ghép mỗi ô geo với ô dò chồng lấn
// nhiều nhất (không chồng thì gần tâm nhất), mỗi ô dò dùng đúng một lần.
func alignDetectedOrder(geo, detected []PhotoboothRect) []PhotoboothRect {
	if len(geo) == 0 || len(detected) == 0 {
		return detected
	}
	used := make([]bool, len(detected))
	out := make([]PhotoboothRect, 0, len(detected))
	for _, g := range geo {
		best, bestScore := -1, 0.0
		for i, d := range detected {
			if used[i] {
				continue
			}
			score := rectOverlapRatio(g, d)
			if score == 0 {
				cx := float64((g.X + g.W/2) - (d.X + d.W/2))
				cy := float64((g.Y + g.H/2) - (d.Y + d.H/2))
				dist := math.Sqrt(cx*cx + cy*cy)
				score = -dist // gần hơn = điểm cao hơn
			}
			if best < 0 || score > bestScore {
				best, bestScore = i, score
			}
		}
		if best >= 0 {
			used[best] = true
			out = append(out, detected[best])
		}
	}
	for i, d := range detected {
		if !used[i] {
			out = append(out, d)
		}
	}
	return out
}

// ── Phiên tích lũy ảnh photobooth theo người dùng ──────────────────────────
// App Locket chỉ gửi từng ảnh một; proxy tích lũy theo phiên (UID trích từ
// URL ảnh Firebase) rồi ghép dần vào ô trống đầu tiên — đúng luồng web:
// ảnh 1 → ô 1 (lưu tạm), ảnh 2 → ô 2, … đủ ô thì chốt strip và xóa phiên.

const (
	// Phiên sống 60 phút: chụp strip có nghỉ chỉnh sửa vẫn không bị quên ô.
	stripTTL         = 60 * time.Minute
	stripMaxSessions = 160
	stripMaxSide     = 1400
)

type stripSession struct {
	photos  [][]byte // JPEG đã hạ size, theo thứ tự đến = thứ tự ô
	urls    []string // dedupe theo URL gốc (chống request retry)
	updated time.Time
}

var (
	stripMu       sync.Mutex
	stripSessions = map[string]*stripSession{}
)

var stripUIDRe = regexp.MustCompile(`(?i)(?:^|/|%2f)users(?:/|%2f)([A-Za-z0-9_-]{8,})`)

var stripUIDCleanRe = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)

// stripSessionKey xác định phiên theo UID ổn định nhất có thể:
// uidHint từ body request > UID trong URL ảnh > băm header Authorization.
// Thiếu cả ba thì trả "" (không tích lũy được).
func stripSessionKey(photoURL, authHeader, filterID, uidHint string) string {
	id := strings.ToLower(strings.TrimSpace(filterID))
	uidHint = strings.TrimSpace(uidHint)
	if uidHint != "" && stripUIDCleanRe.MatchString(uidHint) {
		return "u:" + uidHint + "|" + id
	}
	if m := stripUIDRe.FindStringSubmatch(photoURL); m != nil {
		return "u:" + m[1] + "|" + id
	}
	auth := strings.TrimSpace(authHeader)
	if auth != "" {
		sum := sha256.Sum256([]byte(auth))
		return "a:" + hex.EncodeToString(sum[:8]) + "|" + id
	}
	return ""
}

func pruneStripSessionsLocked(now time.Time) {
	for k, s := range stripSessions {
		if now.Sub(s.updated) > stripTTL {
			delete(stripSessions, k)
		}
	}
	for len(stripSessions) > stripMaxSessions {
		oldestKey, oldest := "", time.Time{}
		for k, s := range stripSessions {
			if oldestKey == "" || s.updated.Before(oldest) {
				oldestKey, oldest = k, s.updated
			}
		}
		if oldestKey == "" {
			break
		}
		delete(stripSessions, oldestKey)
	}
}

// addToStripSession ghi ảnh vào phiên, trả snapshot ảnh theo thứ tự ô và
// cờ đã đủ ô (đủ thì phiên bị xóa — lần chụp kế tiếp mở strip mới).
func addToStripSession(key, photoURL string, jpegBytes []byte, slots int) ([][]byte, bool) {
	stripMu.Lock()
	defer stripMu.Unlock()
	now := time.Now()
	pruneStripSessionsLocked(now)
	sess := stripSessions[key]
	if sess == nil {
		sess = &stripSession{}
		stripSessions[key] = sess
	}
	duplicate := false
	for _, u := range sess.urls {
		if u == photoURL {
			duplicate = true
			break
		}
	}
	if !duplicate {
		sess.photos = append(sess.photos, jpegBytes)
		sess.urls = append(sess.urls, photoURL)
		sess.updated = now
	}
	if slots > 0 && len(sess.photos) > slots {
		// Vượt số ô (phiên cũ chưa kịp xóa): mở strip mới từ ảnh hiện tại.
		sess.photos = [][]byte{jpegBytes}
		sess.urls = []string{photoURL}
		sess.updated = now
	}
	snapshot := make([][]byte, len(sess.photos))
	copy(snapshot, sess.photos)
	complete := slots > 0 && len(snapshot) >= slots
	if complete {
		delete(stripSessions, key)
	}
	return snapshot, complete
}

// ── Ghép strip ─────────────────────────────────────────────────────────────

func decodeJPEGOrImage(raw []byte) (image.Image, error) {
	img, _, err := image.Decode(bytes.NewReader(raw))
	return img, err
}

// coverFocusY: điểm neo dọc khi phải cắt ảnh DỌC vào khung. 0.35 giữ vùng
// đầu/khuôn mặt (chân dung chụp từ trên xuống) thay vì cắt đôi mất đầu.
const coverFocusY = 0.35

// coverCropRect tính vùng nguồn để phủ kín đích mà không méo tỷ lệ.
//   - Ảnh rộng hơn khung: cắt hai bên, giữ nguyên chiều cao, canh giữa.
//   - Ảnh dọc hơn khung: cắt trên/dưới theo focusY (mặc định ưu tiên phần đầu).
//
// Luôn nằm trong biên ảnh nguồn; ảnh đúng tỷ lệ trả nguyên vùng.
func coverCropRect(src image.Rectangle, dstW, dstH int, focusY float64) image.Rectangle {
	iw, ih := src.Dx(), src.Dy()
	if dstW <= 0 || dstH <= 0 || iw <= 0 || ih <= 0 {
		return src
	}
	if focusY < 0 {
		focusY = 0
	} else if focusY > 1 {
		focusY = 1
	}
	tr := float64(dstW) / float64(dstH)
	ir := float64(iw) / float64(ih)
	if ir > tr {
		sw := int(float64(ih)*tr + 0.5)
		if sw < 1 {
			sw = 1
		}
		if sw > iw {
			sw = iw
		}
		x0 := (iw - sw) / 2
		return image.Rect(src.Min.X+x0, src.Min.Y, src.Min.X+x0+sw, src.Max.Y)
	}
	sh := int(float64(iw)/tr + 0.5)
	if sh < 1 {
		sh = 1
	}
	if sh > ih {
		sh = ih
	}
	y0 := int(float64(ih-sh)*focusY + 0.5)
	return image.Rect(src.Min.X, src.Min.Y+y0, src.Max.X, src.Min.Y+y0+sh)
}

// coverFitDraw vẽ img phủ kín rect đích (giữ tỷ lệ, ưu tiên đầu cho ảnh dọc).
func coverFitDraw(dst *image.RGBA, rect image.Rectangle, img image.Image) {
	dw, dh := rect.Dx(), rect.Dy()
	if dw <= 0 || dh <= 0 || img == nil {
		return
	}
	src := coverCropRect(img.Bounds(), dw, dh, coverFocusY)
	tmp := image.NewRGBA(image.Rect(0, 0, dw, dh))
	// CatmullRom sắc nét hơn Bilinear khi thu nhỏ ảnh chụp vào ô.
	draw.CatmullRom.Scale(tmp, tmp.Bounds(), img, src, draw.Over, nil)
	// Làm sắc nét nhẹ tự động — ảnh chụp lên màu căng, không mờ sương.
	sharpenRGBA(tmp, 0.35)
	draw.Draw(dst, rect, tmp, image.Point{}, draw.Over)
}

// sharpenRGBA áp mặt nạ không sắc nét 3×3 nhẹ (amount ~0.35) tại chỗ.
func sharpenRGBA(img *image.RGBA, amount float64) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if w < 3 || h < 3 {
		return
	}
	src := make([]byte, len(img.Pix))
	copy(src, img.Pix)
	stride := img.Stride
	centerMul := 1 + 4*amount
	for y := 1; y < h-1; y++ {
		for x := 1; x < w-1; x++ {
			i := y*stride + x*4
			for c := 0; c < 3; c++ {
				// Cộng trong float64 (cộng uint8 trực tiếp sẽ tràn modulo 256).
				v := float64(src[i+c])*centerMul -
					amount*(float64(src[i-stride+c])+float64(src[i+stride+c])+float64(src[i-4+c])+float64(src[i+4+c]))
				if v < 0 {
					v = 0
				} else if v > 255 {
					v = 255
				}
				img.Pix[i+c] = uint8(v + 0.5)
			}
		}
	}
}

func resizeTo1024(img image.Image) *image.RGBA {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	out := image.NewRGBA(image.Rect(0, 0, 1024, 1024))
	if w == 1024 && h == 1024 && img.Bounds().Min.X == 0 && img.Bounds().Min.Y == 0 {
		if rgba, ok := img.(*image.RGBA); ok {
			return rgba
		}
	}
	draw.ApproxBiLinear.Scale(out, out.Bounds(), img, img.Bounds(), draw.Over, nil)
	return out
}

func downscaleJPEG(img image.Image, maxSide int) ([]byte, error) {
	return downscaleJPEGQ(img, maxSide, 92)
}

func downscaleJPEGQ(img image.Image, maxSide, quality int) ([]byte, error) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	src := img
	if side := max(w, h); side > maxSide && side > 0 {
		nw, nh := w, h
		if w >= h {
			nw = maxSide
			nh = max(1, h*maxSide/w)
		} else {
			nh = maxSide
			nw = max(1, w*maxSide/h)
		}
		tmp := image.NewRGBA(image.Rect(0, 0, nw, nh))
		draw.CatmullRom.Scale(tmp, tmp.Bounds(), img, img.Bounds(), draw.Over, nil)
		src = tmp
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// downscaleJPEGForStrip nén ảnh lưu phiên vừa giới hạn dòng D1
// (mỗi ảnh một dòng, mục tiêu <= ~680KB raw) mà vẫn sắc nét nhất có thể.
func downscaleJPEGForStrip(img image.Image) ([]byte, error) {
	profiles := []struct {
		side    int
		quality int
	}{{1800, 93}, {1400, 92}, {1150, 90}, {950, 88}, {800, 85}}
	var lastErr error
	var out []byte
	for _, p := range profiles {
		b, err := downscaleJPEGQ(img, p.side, p.quality)
		if err != nil {
			lastErr = err
			continue
		}
		out = b
		if len(b) <= 680_000 {
			return b, nil
		}
	}
	if out != nil {
		return out, nil
	}
	return nil, lastErr
}

// resizeTo scale ảnh về đúng w×h (dùng cho khung ở kích thước tự nhiên).
func resizeTo(img image.Image, w, h int) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(out, out.Bounds(), img, img.Bounds(), draw.Over, nil)
	return out
}

// detectTransparentRectsGo phát hiện cửa sổ ảnh thật từ kênh alpha của khung
// ở ĐỘ PHÂN GIẢI ĐẦY ĐỦ (chính xác tới từng pixel) — geo gốc của dvk có thể
// lệch vài chục pixel so với cửa sổ thật nên ảnh bị lệch khỏi ô. Khung quá
// lớn (>4MP) mới thu nhỏ về 800px trước khi quét. Trả nil khi số vùng tìm
// được không khớp số ô kỳ vọng (giữ geo gốc). Kết quả được cache theo URL.
func detectTransparentRectsGo(frameImg image.Image, expected int) []PhotoboothRect {
	if frameImg == nil || expected <= 0 {
		return nil
	}
	fw, fh := frameImg.Bounds().Dx(), frameImg.Bounds().Dy()
	if fw <= 0 || fh <= 0 {
		return nil
	}
	work := frameImg
	if fw*fh > 4_000_000 {
		scale := 800.0 / float64(max(fw, fh))
		work = resizeTo(frameImg, max(1, int(float64(fw)*scale+0.5)), max(1, int(float64(fh)*scale+0.5)))
	}
	rgba, ok := work.(*image.RGBA)
	if !ok || rgba.Bounds().Min != (image.Point{}) {
		cp := image.NewRGBA(image.Rect(0, 0, work.Bounds().Dx(), work.Bounds().Dy()))
		draw.Draw(cp, cp.Bounds(), work, work.Bounds().Min, draw.Src)
		rgba = cp
	}
	W, H := rgba.Bounds().Dx(), rgba.Bounds().Dy()
	transparent := func(x, y int) bool { return rgba.Pix[y*rgba.Stride+x*4+3] < 12 }
	visited := make([]bool, W*H)
	type box struct{ minX, maxX, minY, maxY, area int }
	var boxes []box
	minArea := int(float64(W*H) * 0.015)
	for sy := 0; sy < H; sy++ {
		for sx := 0; sx < W; sx++ {
			start := sy*W + sx
			if visited[start] || !transparent(sx, sy) {
				continue
			}
			b := box{minX: sx, maxX: sx, minY: sy, maxY: sy}
			stack := []int{start}
			visited[start] = true
			for len(stack) > 0 {
				cur := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				cx, cy := cur%W, cur/W
				b.area++
				if cx < b.minX {
					b.minX = cx
				}
				if cx > b.maxX {
					b.maxX = cx
				}
				if cy < b.minY {
					b.minY = cy
				}
				if cy > b.maxY {
					b.maxY = cy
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
			if b.area >= minArea {
				boxes = append(boxes, b)
			}
		}
	}
	if len(boxes) != expected {
		return nil
	}
	sort.Slice(boxes, func(i, j int) bool {
		bi, bj := (boxes[i].minY+5)/10, (boxes[j].minY+5)/10
		if bi != bj {
			return bi < bj
		}
		return boxes[i].minX < boxes[j].minX
	})
	out := make([]PhotoboothRect, len(boxes))
	for i, b := range boxes {
		out[i] = clampRect(PhotoboothRect{
			X: int(float64(b.minX)*1200/float64(W) + 0.5),
			Y: int(float64(b.minY)*1200/float64(H) + 0.5),
			W: max(1, int(float64(b.maxX-b.minX+1)*1200/float64(W)+0.5)),
			H: max(1, int(float64(b.maxY-b.minY+1)*1200/float64(H)+0.5)),
		})
	}
	return out
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// Cache bytes khung (LRU nhỏ) — tránh tải lại PNG khung từ GitHub mỗi lần chụp.
const (
	frameCacheMaxEntries = 48
	frameCacheMaxBytes   = 64 << 20
)

type frameCacheEntry struct {
	data []byte
	seq  uint64
}

var (
	frameCacheMu    sync.Mutex
	frameCache      = map[string]*frameCacheEntry{}
	frameCacheSeq   uint64
	frameCacheBytes int
)

// jsDelivrMirror đổi URL raw.githubusercontent của repo này sang jsDelivr.
func jsDelivrMirror(url string) string {
	const rawPrefix = "https://raw.githubusercontent.com/nhb-1201/public_b1s_locket/main/"
	if !strings.HasPrefix(url, rawPrefix) {
		return ""
	}
	return "https://cdn.jsdelivr.net/gh/nhb-1201/public_b1s_locket@main/" + strings.TrimPrefix(url, rawPrefix)
}

func fetchFrameBytesCached(ctx context.Context, url string) ([]byte, error) {
	frameCacheMu.Lock()
	if e, ok := frameCache[url]; ok {
		frameCacheSeq++
		e.seq = frameCacheSeq
		data := e.data
		frameCacheMu.Unlock()
		return data, nil
	}
	frameCacheMu.Unlock()

	data, err := fetchBytes(ctx, url)
	if err != nil {
		// Dự phòng qua jsDelivr (cùng repo GitHub, CDN khác) khi raw lỗi hẳn.
		if mirror := jsDelivrMirror(url); mirror != "" {
			log.Printf("photobooth frame: raw loi (%v) — thu jsDelivr mirror", err)
			if data2, err2 := fetchBytes(ctx, mirror); err2 == nil {
				data, err = data2, nil
			}
		}
		if err != nil {
			return nil, err
		}
	}
	frameCacheMu.Lock()
	frameCacheSeq++
	if old, exists := frameCache[url]; exists {
		frameCacheBytes -= len(old.data)
	}
	frameCache[url] = &frameCacheEntry{data: data, seq: frameCacheSeq}
	frameCacheBytes += len(data)
	for len(frameCache) > frameCacheMaxEntries || frameCacheBytes > frameCacheMaxBytes {
		oldestKey, oldestSeq := "", uint64(0)
		for k, e := range frameCache {
			if oldestKey == "" || e.seq < oldestSeq {
				oldestKey, oldestSeq = k, e.seq
			}
		}
		if oldestKey == "" {
			break
		}
		frameCacheBytes -= len(frameCache[oldestKey].data)
		delete(frameCache, oldestKey)
	}
	frameCacheMu.Unlock()
	return data, nil
}

// Cache kết quả phát hiện cửa sổ theo URL khung (rects đã map về hệ 1200).
var detectedCache sync.Map // string -> []PhotoboothRect

func cachedDetectedRects(frameURL string, frameImg image.Image, expected int) []PhotoboothRect {
	if v, ok := detectedCache.Load(frameURL); ok {
		if rects, ok2 := v.([]PhotoboothRect); ok2 && len(rects) == expected {
			return rects
		}
		return nil
	}
	rects := detectTransparentRectsGo(frameImg, expected)
	if rects != nil {
		detectedCache.Store(frameURL, rects)
	}
	return rects
}

// compositeStrip ghép các ảnh đã tích lũy vào ô theo thứ tự (ô trống đầu
// tiên trước), ô còn trống chèn ảnh guide, cuối cùng vẽ khung lên trên.
// Canvas theo kích thước tự nhiên của khung (giới hạn cạnh dài 1200) —
// cùng hệ quy đổi với bản xuất phía web nên ảnh khớp đúng cửa sổ, không lệch.
func compositeStrip(photos [][]byte, frameImg image.Image, rects []PhotoboothRect) ([]byte, int, int, error) {
	fw, fh := 1024, 1024
	if frameImg != nil {
		fw, fh = frameImg.Bounds().Dx(), frameImg.Bounds().Dy()
	}
	if fw <= 0 || fh <= 0 {
		fw, fh = 1024, 1024
	}
	scale := 1.0
	if long := max(fw, fh); long > 2048 {
		scale = 2048 / float64(long)
	}
	cw := max(1, int(float64(fw)*scale+0.5))
	ch := max(1, int(float64(fh)*scale+0.5))
	canvas := image.NewRGBA(image.Rect(0, 0, cw, ch))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	guides := guideImages()
	total := len(rects)
	for i, r := range rects {
		dst := image.Rect(
			max(0, r.X*cw/1200),
			max(0, r.Y*ch/1200),
			min(cw, (r.X+r.W)*cw/1200),
			min(ch, (r.Y+r.H)*ch/1200),
		)
		if dst.Dx() <= 0 || dst.Dy() <= 0 {
			continue
		}
		if i < len(photos) {
			if img, err := decodeJPEGOrImage(photos[i]); err == nil {
				// Tràn viền nhẹ 3%: ảnh to hơn cửa sổ một chút, khung che mép
				// — hết khe hở trắng khi cửa sổ thật lệch geo vài pixel.
				padX := max(1, dst.Dx()*3/100)
				padY := max(1, dst.Dy()*3/100)
				bleed := image.Rect(
					max(0, dst.Min.X-padX),
					max(0, dst.Min.Y-padY),
					min(cw, dst.Max.X+padX),
					min(ch, dst.Max.Y+padY),
				)
				coverFitDraw(canvas, bleed, img)
				continue
			}
		}
		if g, ok := guides[guideFracLabel(i, total)]; ok {
			coverFitDraw(canvas, dst, g)
		}
	}
	if frameImg != nil {
		draw.Draw(canvas, canvas.Bounds(), resizeTo(frameImg, cw, ch), image.Point{}, draw.Over)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 95}); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), cw, ch, nil
}

// BurnPhotoboothStrip xử lý một lần chụp photobooth từ app Locket theo luồng
// tuần tự như web: tích lũy ảnh vào phiên, ghép vào ô trống đầu tiên, các ô
// còn trống hiện ảnh guide. handled=false khi filter không phải photobooth
// nhiều ô hoặc không xác định được phiên — caller fallback luồng cũ.
func BurnPhotoboothStrip(ctx context.Context, photoURL, filterID, authHeader, uidHint string) ([]byte, bool, error) {
	frame, ok := PhotoboothFrameByID(filterID)
	if !ok {
		return nil, false, nil
	}
	rects := stripRects(frame)
	if len(rects) <= 1 {
		return nil, false, nil
	}
	photoURL = strings.TrimSpace(photoURL)
	if !strings.HasPrefix(strings.ToLower(photoURL), "http") {
		return nil, false, nil
	}
	key := stripSessionKey(photoURL, authHeader, frame.ID, uidHint)
	if key == "" {
		return nil, false, nil
	}
	frameURL := strings.TrimSpace(frame.URL)
	if frameURL == "" {
		frameURL = ResolveOverlayFrameURL(frame.ID)
	}
	if frameURL == "" {
		return nil, false, nil
	}

	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	photoImg, err := fetchAndDecode(c, photoURL)
	if err != nil {
		return nil, true, err
	}
	thumb, err := downscaleJPEGForStrip(photoImg)
	if err != nil {
		return nil, true, err
	}
	// Ưu tiên phiên strip ở backend D1 (mọi máy Fly dùng chung, scale ngang
	// không sót ô); backend lỗi thì fallback phiên RAM của máy này.
	snapshot, stripComplete, remoteHandled := addToStripSessionRemote(c, key, frame.ID, photoURL, thumb, len(rects))
	if !remoteHandled {
		snapshot, stripComplete = addToStripSession(key, photoURL, thumb, len(rects))
	} else {
		log.Printf("photobooth strip: remote session filter=%s photos=%d complete=%v", frame.ID, len(snapshot), stripComplete)
	}

	frameBytes, err := fetchFrameBytesCached(c, frameURL)
	if err != nil {
		return nil, true, err
	}
	frameImg, _, err := image.Decode(bytes.NewReader(frameBytes))
	if err != nil {
		if img2, pngErr := png.Decode(bytes.NewReader(frameBytes)); pngErr == nil {
			frameImg = img2
		} else {
			return nil, true, err
		}
	}
	// Ưu tiên cửa sổ thật phát hiện từ alpha (như web) — geo lệch vài chục
	// pixel là nguyên nhân ảnh lệch khỏi ô trong app.
	effRects := rects
	if det := cachedDetectedRects(frameURL, frameImg, len(rects)); det != nil {
		// Giữ thứ tự geo (thứ tự người dùng chụp trong app) sau khi dò alpha.
		effRects = alignDetectedOrder(rects, sanitizeRectsGo(det, frame.Slots))
	} else if frame.Slots != len(rects) {
		// Số ô khai báo khác số ô geo đã dọn: thử dò theo slots khai báo.
		if det := cachedDetectedRects(frameURL, frameImg, frame.Slots); det != nil {
			effRects = alignDetectedOrder(rects, sanitizeRectsGo(det, frame.Slots))
		}
	}
	jpegBytes, outW, outH, err := compositeStrip(snapshot, frameImg, effRects)
	if err != nil {
		return nil, true, err
	}
	out, err := locketLikeJSON("data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(jpegBytes), outW, outH)
	return out, true, err
}
