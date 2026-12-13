// framescheck: nhận diện tự động ô ảnh của TOÀN BỘ khung photobooth từ alpha,
// đối chiếu với geo trong manifest và báo cáo khung nào lệch (chỉ đọc).
//
//	go run ./cmd/framescheck -dir ..\assets\photobooth\frames
package main

import (
	"flag"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"

	"github.com/nhb-1201/public_b1s_locket/handler"
)

func main() {
	dir := flag.String("dir", `..\assets\photobooth\frames`, "thư mục ảnh khung PNG")
	maxPrint := flag.Int("max", 10, "số khung lệch in ra")
	flag.Parse()

	cat, err := handler.PhotoboothManifest()
	if err != nil || cat == nil {
		fmt.Println("không đọc được manifest:", err)
		os.Exit(1)
	}
	index := map[string]string{}
	if err := filepath.WalkDir(*dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(d.Name()), ".png") {
			index[d.Name()] = path
		}
		return nil
	}); err != nil {
		fmt.Println("không quét được thư mục khung:", err)
		os.Exit(1)
	}

	total, loaded, detected, matched, mismatched := 0, 0, 0, 0, 0
	printed := 0
	for _, fr := range cat.Frames {
		total++
		path, ok := index[filepath.Base(fr.File)]
		if !ok {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		img, err := png.Decode(f)
		f.Close()
		if err != nil {
			continue
		}
		loaded++
		expected := len(fr.Geo)
		rects, ok := handler.DetectSlots(img, expected)
		if !ok {
			continue
		}
		detected++
		minIoU := 1.0
		for _, g := range fr.Geo {
			best := 0.0
			for _, r := range rects {
				if v := handler.IoU(g, r); v > best {
					best = v
				}
			}
			if best < minIoU {
				minIoU = best
			}
		}
		if minIoU >= 0.5 {
			matched++
		} else {
			mismatched++
			if printed < *maxPrint {
				fmt.Printf("LỆCH %-32s %-40s IoU thấp nhất %.2f (%d ô)\n", fr.ID, fr.Name, minIoU, expected)
				for _, g := range fr.Geo {
					fmt.Printf("   manifest: x=%d y=%d w=%d h=%d\n", g.X, g.Y, g.W, g.H)
				}
				for i, r := range rects {
					fmt.Printf("   detect[%d]: x=%d y=%d w=%d h=%d\n", i, r.X, r.Y, r.W, r.H)
				}
				printed++
			}
		}
	}
	fmt.Printf("Tổng %d khung · đọc được %d · dò khớp số ô %d\n", total, loaded, detected)
	fmt.Printf("Khớp manifest %d · LỆCH %d\n", matched, mismatched)
	if detected > 0 {
		fmt.Printf("Tỉ lệ khớp trên số dò được: %.1f%%\n", float64(matched)/float64(detected)*100)
	}
}
