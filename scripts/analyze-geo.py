#!/usr/bin/env python3
"""
analyze-geo.py — Đọc từng ảnh khung photobooth, phát hiện cửa sổ ảnh thật
(vùng trong suốt liên thông, độ phân giải đầy đủ) và đối chiếu với geo gốc:
  aligned      geo khớp cửa sổ thật (meanIoU >= 0.92)
  geo_off      đếm khớp nhưng geo lệch -> sửa geo = cửa sổ thật (baked)
  count_mismatch / opaque -> giữ geo, chỉ báo cáo
Xuất: assets/photobooth/geo-analysis-report.json
Chạy: python scripts/analyze-geo.py [--apply]
"""
import json
import sys
from pathlib import Path

import numpy as np
from PIL import Image

ROOT = Path(__file__).resolve().parent.parent
PB = ROOT / "assets" / "photobooth"
BASE = 1200


def detect_boxes(alpha: np.ndarray):
    """Two-pass run-length labeling (4-connectivity) trên mask trong suốt."""
    h, w = alpha.shape
    parent = []
    runs_info = []  # (root_id placeholder index, y, x0, x1)

    def find(a):
        while parent[a] != a:
            parent[a] = parent[parent[a]]
            a = parent[a]
        return a

    def union(a, b):
        ra, rb = find(a), find(b)
        if ra != rb:
            parent[rb] = ra

    prev_runs = []  # (x0, x1, run_id)
    for y in range(h):
        row = alpha[y] < 12
        runs = []
        x = 0
        # tìm runs bằng numpy trên hàng
        idx = np.flatnonzero(np.diff(np.concatenate(([0], row.view(np.int8), [0]))))
        # idx cặp start/end xen kẽ
        for k in range(0, len(idx) - 1, 2):
            x0, x1 = int(idx[k]), int(idx[k + 1]) - 1
            rid = len(parent)
            parent.append(rid)
            runs_info.append([y, x0, x1])
            runs.append((x0, x1, rid))
        # union với runs hàng trước khi chồng lấn x
        for (x0, x1, rid) in runs:
            for (px0, px1, prid) in prev_runs:
                if px0 <= x1 and x0 <= px1:
                    union(rid, prid)
                if px0 > x1:
                    break
        prev_runs = runs

    boxes = {}
    min_area = h * w * 0.015
    for rid, (y, x0, x1) in enumerate(runs_info):
        r = find(rid)
        width = x1 - x0 + 1
        if r not in boxes:
            boxes[r] = {"minx": x0, "maxx": x1, "miny": y, "maxy": y, "area": width}
        else:
            b = boxes[r]
            b["minx"] = min(b["minx"], x0)
            b["maxx"] = max(b["maxx"], x1)
            b["miny"] = min(b["miny"], y)
            b["maxy"] = max(b["maxy"], y)
            b["area"] += width
    out = []
    for b in boxes.values():
        if b["area"] >= min_area:
            out.append({
                "x": round(b["minx"] / w * BASE),
                "y": round(b["miny"] / h * BASE),
                "w": max(1, round((b["maxx"] - b["minx"] + 1) / w * BASE)),
                "h": max(1, round((b["maxy"] - b["miny"] + 1) / h * BASE)),
                "area": b["area"],
            })
    out.sort(key=lambda b: (round(b["y"] / 10), b["x"]))
    return out


def iou(a, b):
    ix = max(0, min(a["x"] + a["w"], b["x"] + b["w"]) - max(a["x"], b["x"]))
    iy = max(0, min(a["y"] + a["h"], b["y"] + b["h"]) - max(a["y"], b["y"]))
    inter = ix * iy
    union = a["w"] * a["h"] + b["w"] * b["h"] - inter
    return inter / union if union else 0.0


def mean_best_iou(detected, geo):
    if not detected or not geo:
        return 0.0
    used = set()
    total = 0.0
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
        total += best
    return total / len(geo)


def main():
    apply_fix = "--apply" in sys.argv
    manifest = json.loads((PB / "manifest.json").read_text(encoding="utf-8"))
    frames = manifest.get("frames", [])
    results = []
    fixes = {}  # id -> detected geo (1200-space, bỏ area)
    for f in frames:
        path = PB / f["path"]
        entry = {"id": f["id"], "name": f.get("name", ""), "slots": f.get("slots", 1)}
        if not path.exists():
            entry["class"] = "missing_file"
            results.append(entry)
            continue
        with Image.open(path) as im:
            alpha = np.array(im.convert("RGBA").split()[3])
        detected = detect_boxes(alpha)
        geo = f.get("geo", [])
        entry["detectedCount"] = len(detected)
        entry["geoCount"] = len(geo)
        det_clean = [{k: d[k] for k in ("x", "y", "w", "h")} for d in detected]
        if not detected:
            entry["class"] = "opaque"
        elif len(detected) != len(geo):
            entry["class"] = "count_mismatch"
            entry["detected"] = det_clean
        else:
            miou = mean_best_iou(det_clean, geo)
            entry["meanIou"] = round(miou, 3)
            if miou >= 0.92:
                entry["class"] = "aligned"
            else:
                entry["class"] = "geo_off"
                entry["detected"] = det_clean
                fixes[f["id"]] = det_clean
        results.append(entry)

    from collections import Counter
    classes = Counter(r["class"] for r in results)
    report = {"total": len(results), "classes": dict(classes), "frames": results}
    (PB / "geo-analysis-report.json").write_text(
        json.dumps(report, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
    print("classes:", dict(classes))
    print("fixable geo_off:", len(fixes))

    if apply_fix and fixes:
        # 1) manifest.json (assets) + catalog.json + photobooth_manifest.json (Go embed)
        targets = [
            PB / "manifest.json",
            PB / "catalog.json",
            ROOT / "proxy" / "handler" / "photobooth_manifest.json",
        ]
        total_applied = 0
        for tp in targets:
            if not tp.exists():
                print("skip missing", tp)
                continue
            data = json.loads(tp.read_text(encoding="utf-8"))
            applied = 0
            for fr in data.get("frames", []):
                if fr.get("id") in fixes:
                    fr["geo"] = fixes[fr["id"]]
                    applied += 1
            tp.write_text(json.dumps(data, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
            print(tp.name, "applied", applied)
            total_applied += applied

        # 2) frontend photobooth-data.ts: thay khối geo theo từng id
        ts_path = ROOT.parent / "frontend" / "src" / "components" / "locketgold" / "photobooth-data.ts"
        if ts_path.exists():
            text = ts_path.read_text(encoding="utf-8")
            applied_ts = 0
            for fid, geo in fixes.items():
                anchor = text.find(f'"id": "{fid}"')
                if anchor < 0:
                    continue
                gpos = text.find('"geo":', anchor)
                if gpos < 0:
                    continue
                arr_start = text.find('[', gpos)
                depth = 0
                i = arr_start
                while i < len(text):
                    if text[i] == '[':
                        depth += 1
                    elif text[i] == ']':
                        depth -= 1
                        if depth == 0:
                            break
                    i += 1
                new_geo = json.dumps(geo, ensure_ascii=False)
                text = text[:arr_start] + new_geo + text[i + 1:]
                applied_ts += 1
            ts_path.write_text(text, encoding="utf-8")
            print("photobooth-data.ts applied", applied_ts)
        print("total applied across files:", total_applied)


if __name__ == "__main__":
    main()
