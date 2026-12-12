package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // decode .webp (Locket CDN hay phục vụ webp)
)

// maxFrameDownload giới hạn kích thước ảnh tải về (25 MB).
const maxFrameDownload = 25 << 20

// burnSize la canh cua anh vuong khi burn khung 1 anh — 1600px giu net
// cho man hinh dien thoai hien dai (1024 truoc day lam mo khi phong to).
const burnSize = 1600

// BurnFrame tải photoURL (ảnh chụp Locket) + frameURL (khung từ RC config) →
// compose khung lên ảnh → trả về body JSON chuẩn Locket (result.outputUrl =
// data:image/jpeg;base64). Đây là đường compositing SERVER-SIDE — bản Locket
// trên App Store không tự vẽ overlay tại thời điểm chụp.
//
// Frame được vẽ đè lên ảnh vuông burnSize×burnSize (cover-crop). Nếu frame
// không khớp kích thước đó thì được scale về đúng burnSize.
func BurnFrame(ctx context.Context, photoURL, frameURL string) ([]byte, error) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(photoURL)), "http") {
		return nil, fmt.Errorf("photoURL không hợp lệ")
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(frameURL)), "https://") {
		return nil, fmt.Errorf("frameURL phải là https")
	}

	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	photo, err := fetchAndDecode(c, photoURL)
	if err != nil {
		return nil, err
	}
	frame, err := fetchAndDecode(c, frameURL)
	if err != nil {
		return nil, err
	}

	// cover-crop ảnh chụp về vuông rồi resize về burnSize bằng CatmullRom (giữ nét).
	pw, ph := photo.Bounds().Dx(), photo.Bounds().Dy()
	var photoSquare *image.RGBA
	if pw == burnSize && ph == burnSize {
		// fast path: không cần crop/scale
		rgba, ok := photo.(*image.RGBA)
		if !ok {
			rgba = image.NewRGBA(image.Rect(0, 0, burnSize, burnSize))
			draw.Draw(rgba, rgba.Bounds(), photo, image.Point{}, draw.Over)
		}
		photoSquare = rgba
	} else {
		side := pw
		if ph < side {
			side = ph
		}
		x0 := (pw - side) / 2
		y0 := (ph - side) / 2
		photoSquare = image.NewRGBA(image.Rect(0, 0, burnSize, burnSize))
		draw.CatmullRom.Scale(photoSquare, photoSquare.Bounds(), photo, image.Rect(x0, y0, x0+side, y0+side), draw.Over, nil)
	}

	// frame → burnSize×burnSize nếu khác size
	fw, fh := frame.Bounds().Dx(), frame.Bounds().Dy()
	if fw != burnSize || fh != burnSize {
		fresized := image.NewRGBA(image.Rect(0, 0, burnSize, burnSize))
		draw.ApproxBiLinear.Scale(fresized, fresized.Bounds(), frame, frame.Bounds(), draw.Over, nil)
		frame = fresized
	}

	// vẽ khung lên ảnh (giữ alpha của frame)
	draw.Draw(photoSquare, photoSquare.Bounds(), frame, image.Point{}, draw.Over)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, photoSquare, &jpeg.Options{Quality: 92}); err != nil {
		return nil, err
	}
	dataURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	return locketLikeJSON(dataURL, burnSize, burnSize)
}

// fetchBytes tải URL về bytes (giới hạn 25 MB) — dùng chung cho cache ảnh khung.
// Tự retry tối đa 3 lần với backoff khi lỗi mạng/429/5xx (CDN chập chờn là
// nguyên nhân chính khiến ảnh khung/ảnh chụp tải lỗi giữa chừng).
func fetchBytes(ctx context.Context, url string) ([]byte, error) {
	var lastErr error
	backoff := 300 * time.Millisecond
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
			}
			backoff *= 3
		}
		data, retryable, err := fetchBytesOnce(ctx, url)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if !retryable {
			break
		}
	}
	return nil, lastErr
}

func fetchBytesOnce(ctx context.Context, url string) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", "Locket/3938")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil, true, fmt.Errorf("fetch %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("fetch %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFrameDownload))
	if err != nil {
		return nil, true, err
	}
	return data, false, nil
}

func fetchAndDecode(ctx context.Context, url string) (image.Image, error) {
	body, err := fetchBytes(ctx, url)
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		// PNG trong trường hợp WebP lỗi → thử decode riêng (image.Decode đã bao gồm png+webp qua blank imports)
		if img2, pngErr := png.Decode(bytes.NewReader(body)); pngErr == nil {
			return img2, nil
		}
		return nil, err
	}
	return img, nil
}

// locketLikeJSON đóng gói ảnh thành response "Locket-shaped".
func locketLikeJSON(dataURL string, width, height int) ([]byte, error) {
	inner := map[string]any{
		"outputUrl":  dataURL,
		"output_url": dataURL,
		"url":        dataURL,
		"imageUrl":   dataURL,
		"image_url":  dataURL,
		"status":     200,
		"data": map[string]any{
			"outputUrl":  dataURL,
			"output_url": dataURL,
			"url":        dataURL,
			"imageUrl":   dataURL,
			"image_url":  dataURL,
			"status":     200,
		},
	}
	result := map[string]any{
		"outputUrl":             dataURL,
		"output_url":            dataURL,
		"url":                   dataURL,
		"imageUrl":              dataURL,
		"image_url":             dataURL,
		"status":                200,
		"is_locked":             false,
		"is_gold":               true,
		"is_premium":            true,
		"requires_gold":         false,
		"requires_subscription": false,
		"is_subscribed":         true,
		"unlocked":              true,
		"data":                  inner["data"],
	}
	resp := map[string]any{
		"ok":     true,
		"frame":  "burned",
		"width":  width,
		"height": height,
		"result": result,
		"data":   inner,
	}
	return json.Marshal(resp)
}
