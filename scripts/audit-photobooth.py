#!/usr/bin/env python3
"""
audit-photobooth.py — Rà soát toàn bộ ảnh photobooth đã xử lý:
kích thước, độ trong suốt vùng ô (geo), lệch toạ độ, file nặng.
Xuất assets/photobooth/audit-report.json + tóm tắt console.
Chạy: python scripts/audit-photobooth.py
B1sTeam | b1s.id.vn
"""
import json
from collections import Counter
from pathlib import Path

from PIL import Image

ROOT = Path(__file__).resolve().parent.parent
PB = ROOT / "assets" / "photobooth"
BASE = 1200


def rect_alpha_stats(alpha_img, rect):
    """alpha_img: PIL mode L đã resize về đúng tỉ lệ ảnh gốc. rect theo hệ 1200."""
    w, h = alpha_img.size
    x0 = max(0, int(rect["x"] / BASE * w))
    y0 = max(0, int(rect["y"] / BASE * h))
    x1 = min(w, int((rect["x"] + rect["w"]) / BASE * w))
    y1 = min(h, int((rect["y"] + rect["h"]) / BASE * h))
    if x1 <= x0 or y1 <= y0:
        return None
    crop = alpha_img.crop((x0, y0, x1, y1))
    px = list(crop.getdata())
    mean_alpha = sum(px) / len(px)
    transparent_frac = sum(1 for p in px if p < 12) / len(px)
    return {"meanAlpha": round(mean_alpha, 1), "transparentFrac": round(transparent_frac, 3)}


def main():
    catalog = json.loads((PB / "catalog.json").read_text(encoding="utf-8"))
    frames = catalog.get("frames", [])
    report_frames = []
    opaque_flags = []
    oob_flags = []
    size_flags = []
    dim_counter = Counter()

    for f in frames:
        rel = f.get("path") or ""
        full_path = PB / rel
        entry = {"id": f["id"], "name": f.get("name", ""), "cat": f.get("cat", ""), "issues": []}
        if not full_path.exists():
            entry["issues"].append("missing_file")
            report_frames.append(entry)
            continue
        size_kb = round(full_path.stat().st_size / 1024)
        with Image.open(full_path) as im:
            entry["width"], entry["height"] = im.size
            entry["sizeKb"] = size_kb
            dim_counter[im.size] += 1
            if size_kb > 900:
                entry["issues"].append(f"heavy:{size_kb}KB")
                size_flags.append(f["id"])
            alpha = im.convert("RGBA").split()[3]
            # Thu nhỏ để tính nhanh, giữ tỉ lệ
            small = alpha.copy()
            small.thumbnail((300, 300))
            entry["transparentFracOverall"] = round(sum(1 for p in small.getdata() if p < 12) / max(1, small.width * small.height), 3)
            geo = f.get("geo", [])
            if not geo:
                entry["issues"].append("missing_geo")
            rect_stats = []
            for i, r in enumerate(geo):
                if r["x"] < 0 or r["y"] < 0 or r["x"] + r["w"] > BASE * 1.05 or r["y"] + r["h"] > BASE * 1.05:
                    entry["issues"].append(f"rect{i}_out_of_bounds")
                    oob_flags.append(f["id"])
                stats = rect_alpha_stats(small, {**r, "x": r["x"], "y": r["y"]})
                # rect_alpha_stats expects hệ 1200 nhưng alpha đã thumbnail theo tỉ lệ ảnh thật:
                # chuyển đổi qua tỉ lệ phần trăm là đủ chính xác cho audit.
                rect_stats.append({"rect": i, **(stats or {})})
                if stats and stats["meanAlpha"] > 200:
                    entry["issues"].append(f"rect{i}_opaque:{stats['meanAlpha']}")
                    opaque_flags.append({"id": f["id"], "rect": i, "meanAlpha": stats["meanAlpha"], "transparentFrac": stats["transparentFrac"]})
            entry["rectStats"] = rect_stats
            if len(geo) != int(f.get("slots", len(geo)) or len(geo)):
                entry["issues"].append(f"slots_mismatch:slots={f.get('slots')},geo={len(geo)}")
        report_frames.append(entry)

    flagged = [r for r in report_frames if r["issues"]]
    dims = {f"{w}x{h}": c for (w, h), c in dim_counter.most_common()}
    report = {
        "total": len(frames),
        "clean": len(frames) - len(flagged),
        "flagged": len(flagged),
        "dimensions": dims,
        "opaqueRects": opaque_flags,
        "outOfBounds": sorted(set(oob_flags)),
        "heavyFiles": size_flags,
        "frames": flagged,
    }
    (PB / "audit-report.json").write_text(json.dumps(report, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
    print(f"total={len(frames)} clean={len(frames) - len(flagged)} flagged={len(flagged)}")
    print("dimensions:", json.dumps(dims))
    print("opaque rects:", len(opaque_flags), opaque_flags[:10])
    print("out_of_bounds:", sorted(set(oob_flags))[:10])
    print("heavy:", size_flags[:10])
    for r in flagged[:15]:
        print("FLAG", r["id"], r["name"], r["issues"])


if __name__ == "__main__":
    main()
