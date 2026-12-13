package handler

import (
	"image"
	"testing"
)

func TestCoverCropRect(t *testing.T) {
	cases := []struct {
		name   string
		src    image.Rectangle
		dw, dh int
		focusY float64
		want   image.Rectangle
	}{
		{
			name: "anh vuong vao khung vuong - khong cat",
			src:  image.Rect(0, 0, 400, 400), dw: 400, dh: 400, focusY: 0.35,
			want: image.Rect(0, 0, 400, 400),
		},
		{
			name: "anh ngang vao khung vuong - cat hai ben, giu chieu cao",
			src:  image.Rect(0, 0, 800, 400), dw: 400, dh: 400, focusY: 0.35,
			want: image.Rect(200, 0, 600, 400),
		},
		{
			name: "anh doc vao khung vuong - uu tien dau (khong cat mat dau)",
			src:  image.Rect(0, 0, 400, 800), dw: 400, dh: 400, focusY: 0.35,
			// sh=400, y0=(800-400)*0.35=140
			want: image.Rect(0, 140, 400, 540),
		},
		{
			name: "focusY=0.5 - canh giua nhu cu khi can",
			src:  image.Rect(0, 0, 400, 800), dw: 400, dh: 400, focusY: 0.5,
			want: image.Rect(0, 200, 400, 600),
		},
		{
			name: "anh doc vao khung ngang rong",
			src:  image.Rect(0, 0, 400, 800), dw: 800, dh: 400, focusY: 0.35,
			// tr=2, ir=0.5 -> sh=200, y0=(800-200)*0.35=210
			want: image.Rect(0, 210, 400, 410),
		},
		{
			name: "anh ngang vao khung doc",
			src:  image.Rect(0, 0, 800, 400), dw: 400, dh: 800, focusY: 0.35,
			// tr=0.5, ir=2 -> sw=200, x0=(800-200)/2=300
			want: image.Rect(300, 0, 500, 400),
		},
	}
	for _, c := range cases {
		got := coverCropRect(c.src, c.dw, c.dh, c.focusY)
		if got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCoverCropRectAlwaysInsideSource(t *testing.T) {
	src := image.Rect(0, 0, 333, 777)
	for _, dim := range [][2]int{{400, 400}, {1000, 200}, {200, 1000}, {1, 1}, {9999, 1}} {
		got := coverCropRect(src, dim[0], dim[1], 0.35)
		if !got.In(src) || got.Empty() {
			t.Fatalf("dim %v: vùng cắt %v phải nằm trong %v và không rỗng", dim, got, src)
		}
	}
}
