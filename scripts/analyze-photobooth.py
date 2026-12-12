#!/usr/bin/env python3
"""
analyze-photobooth.py — Phân tích toàn bộ khung photobooth đã tải:
  - Tìm vùng trong suốt (cửa sổ ảnh thật) bằng flood-fill trên kênh alpha thu nhỏ
  - Đối chiếu với geo gốc của dvk: aligned / misaligned / opaque / count_mismatch / missing_geo
  - Phân loại layout (single/pair/2x2/vertical/horizontal/custom)
  - Với khung misaligned & missing_geo: đề xuất geo đã sửa (theo vùng trong suốt thật)
Xuất: assets/photobooth/analysis-report.json (+ corrections.json nếu chạy --fix-geo)
Chạy: python scripts/analyze-photobooth.py [--fix-geo]
B1sTeam | b1s.id.vn
"""
import json
import sys
from collections import deque
from pathlib import Path

from PIL import Image

ROOT = Path(__file__).resolve().parent.parent
PB = ROOT / "assets" / "photobooth"
BASE = 1200
SMALL_W = 200


def detect_boxes(alpha_small):
    w, h = alpha_small.size
    px = alpha_small.load()
    visited = bytearray(w * h)
    boxes = []
    min_area = w * h * 0.015
    for sy in range(h):
        for sx in range(w):
            start = sy * w + sx
            if visited[start] or px[sx, sy] >= 12:
                continue
            minx = maxx = sx
            miny = maxy = sy
            area = 0
            q = deque([start])
            visited[start] = 1
            while q:
                cur = q.popleft()
                cx = cur % w
                cy = cur // w
                area += 1
                minx = min(minx, cx); maxx = max(maxx, cx)
                miny = min(miny, cy); maxy = max(maxy, cy)
                for n in (cur - 1, cur + 1, cur - w, cur + w):
                    if n < 0 or n >= w * h or visited[n]:
                        continue
                    nx = n % w
                    if abs(nx - cx) > 1 and n != cur - w and n != cur + w:
                        continue
                    if px[nx, n // w] >= 12:
                        continue
                    visited[n] = 1
                    q.append(n)
            if area >= min_area:
                boxes.append({"x": minx, "y": miny, "w": maxx - minx + 1, "h": maxy - miny + 1, "area": area})
    boxes.sort(key=lambda b: (round(b["y"] / 10), b["x"]))
    return boxes


def iou(a, b):
    ax0, ay0, ax1, ay1 = a["x"] / BASE, a["y"] / BASE, (a["x"] + a["w"]) / BASE, (a["y"] + a["h"]) / BASE
    bx0, by0, bx1, by1 = b["x"] / BASE, b["y"] / BASE, (b["x"] + b["w"]) / BASE, (b["y"] + b["h"]) / BASE
    ix0, iy0 = max(ax0, bx0), max(ay0, by0)
    ix1, iy1 = min(ax1, bx1), min(ay1, by1)
    if ix1 <= ix0 or iy1 <= iy0:
        return 0.0
    inter = (ix1 - ix0) * (iy1 - iy0)
    union = (ax1 - ax0) * (ay1 - ay0) + (bx1 - bx0) * (by1 - by0) - inter
    return inter / union if union > 0 else 0.0


def best_match_mean_iou(detected, geo):
    if not detected or not geo:
        return 0.0
    scores = []
    used = set()
    for g in geo:
        best, best_j = 0.0, -1
        for j, d in enumerate(detected):
            if j in used:
                continue
            v = iou(g, d)
            if v > best:
                best, best_j = v, j
        if best_j >= 0:
            used.add(best_j)
        scores.append(best)
    return sum(scores) / len(scores)


def classify_layout(rects):
    if not rects:
        return "unknown"
    if len(rects) == 1:
        return "single"
    xs = sorted({round(r["x"] / 60) for r in rects})
    ys = sorted({round(r["y"] / 60) for r in rects})
    same_x = max(r["x"] for r in rects) - min(r["x"] for r in rects) < 120
    same_y = max(r["y"] for r in rects) - min(r["y"] for r in rects) < 120
    if len(rects) == 4 and len(xs) >= 2 and len(ys) >= 2:
        return "2x2"
    if same_x and len(ys) >= 2:
        return "vertical"
    if same_y and len(xs) >= 2:
        return "horizontal"
    if len(rects) == 2:
        return "pair"
    return "custom"


def main():
    fix_geo = "--fix-geo" in sys.argv
    catalog = json.loads((PB / "catalog.json").read_text(encoding="utf-8"))
    frames = catalog.get("frames", [])
    results = []
    corrections = {}

    for f in frames:
        rel = f.get("path") or ""
        full = PB / rel
        entry = {"id": f["id"], "name": f.get("name", ""), "cat": f.get("cat", "")}
        if not full.exists():
            entry["class"] = "missing_file"
            results.append(entry)
            continue
        with Image.open(full) as im:
            entry["width"], entry["height"] = im.size
            alpha = im.convert("RGBA").split()[3]
            small = alpha.copy()
            small.thumbnail((SMALL_W, SMALL_W))
            sw, sh = small.size
            boxes_px = detect_boxes(small)
            # Đổi về hệ 1200 (%-space * 1200)
            detected = [
                {
                    "x": round(b["x"] / sw * BASE),
                    "y": round(b["y"] / sh * BASE),
                    "w": round(b["w"] / sw * BASE),
                    "h": round(b["h"] / sh * BASE),
                }
                for b in boxes_px
            ]
        geo = f.get("geo", [])
        entry["detectedCount"] = len(detected)
        entry["geoCount"] = len(geo)
        if not geo:
            entry["class"] = "missing_geo"
            if detected:
                corrections[f["id"]] = detected
                entry["proposedGeo"] = detected
        elif not detected:
            entry["class"] = "opaque"
        elif len(detected) != len(geo):
            entry["class"] = "count_mismatch"
        else:
            mean_iou = best_match_mean_iou(detected, geo)
            entry["meanIou"] = round(mean_iou, 3)
            if mean_iou >= 0.55:
                entry["class"] = "aligned"
            else:
                entry["class"] = "misaligned"
                corrections[f["id"]] = detected
                entry["proposedGeo"] = detected
        final_geo = corrections.get(f["id"], geo)
        entry["layout"] = classify_layout(final_geo)
        results.append(entry)

    from collections import Counter
    classes = Counter(r["class"] for r in results)
    layouts = Counter(r.get("layout", "unknown") for r in results)
    report = {
        "total": len(results),
        "classes": dict(classes),
        "layouts": dict(layouts),
        "corrections": len(corrections),
        "frames": results,
    }
    (PB / "analysis-report.json").write_text(json.dumps(report, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
    print("classes:", dict(classes))
    print("layouts:", dict(layouts))
    print("corrections available:", len(corrections))

    if fix_geo and corrections:
        by_id = {f["id"]: f for f in catalog.get("frames", [])}
        applied = 0
        for fid, geo in corrections.items():
            if fid in by_id:
                by_id[fid]["geo"] = geo
                applied += 1
        (PB / "catalog.json").write_text(json.dumps(catalog, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
        print("geo corrections applied:", applied)


if __name__ == "__main__":
    main()
