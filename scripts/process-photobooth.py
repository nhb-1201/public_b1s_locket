#!/usr/bin/env python3
"""
process-photobooth.py — Xử lý toàn bộ ảnh photobooth đã tải:
  - Đổi tên theo chuẩn B1sPotoBot_<cat>_<seq3>_<id-gốc>.png, chia thư mục theo danh mục
  - Tối ưu dung lượng (resize tối đa 1200px cạnh dài, PNG optimize), sinh thumb .webp 480px
  - Xuất manifest.json (assets), photobooth_manifest.json (proxy Go embed),
    append vào frames_manifest.json, cập nhật catalog.json với link GitHub,
    và sinh lại photobooth-data.ts cho frontend.

Chạy: python scripts/process-photobooth.py
B1sTeam | b1s.id.vn
"""
import json
import os
from datetime import date
from pathlib import Path

from PIL import Image

ROOT = Path(__file__).resolve().parent.parent
PB = ROOT / "assets" / "photobooth"
SRC = PB / "src-cache"
FRAMES_DIR = PB / "frames"
THUMBS_DIR = PB / "thumbs"
RAW_BASE = "https://raw.githubusercontent.com/nhb-1201/public_b1s_locket/main/assets/photobooth"

CAT_MAP = {
    "frame_trend_hot": ("trend", "Trend"),
    "photo_effect_overlay": ("mauanh", "MauAnh"),
    "pb_4shot_collection": ("4o", "4O"),
    "pb_3shot_collection": ("3o", "3O"),
    "pb_2shot_collection": ("2o", "2O"),
    "pb_1shot_collection": ("1o", "1OAesthetic"),
    "photobooth_korean": ("hanquoc", "HanQuoc"),
    "frame_trend_cute": ("cute", "Cute"),
    "frame_pastel_art": ("pastel", "Pastel"),
    "photobooth_retro_luxuxy": ("codien", "CoDien"),
    "photobooth_retro_luxury": ("codien", "CoDien"),
    "holiday_winter": ("giangsinh", "GiangSinh"),
    "duet_match_random": ("ghepdoi", "GhepDoi"),
}


def cat_info(cat_id: str):
    if cat_id in CAT_MAP:
        return CAT_MAP[cat_id]
    return ("khac", "Khac")


def main():
    catalog = json.loads((PB / "catalog.json").read_text(encoding="utf-8"))
    frames = catalog.get("frames", [])
    counters = {}
    out_frames = []
    total_full = 0
    total_thumb = 0
    failed = []

    for f in frames:
        code, _label = cat_info(f.get("cat", ""))
        counters[code] = counters.get(code, 0) + 1
        seq = counters[code]
        # Chạy lại sau lần đầu: catalog id/file đã là dạng b1spotobot_*/B1sPotoBot_* —
        # giữ nguyên định danh cũ, suy origId (tên file gốc trong src-cache) từ basename.
        existing_file = str(f.get("file") or "")
        if existing_file.startswith("B1sPotoBot_") and str(f.get("id", "")).startswith("b1spotobot_"):
            new_id = f["id"]
            basename = existing_file
            prefix = f"B1sPotoBot_{code}_{seq:03d}_"
            orig_id = basename[len(prefix):-4] if basename.startswith(prefix) else f["id"]
        else:
            new_id = f"b1spotobot_{code}_{seq:03d}"
            orig_id = f["id"]
            basename = f"B1sPotoBot_{code}_{seq:03d}_{orig_id}.png"
            if len(basename) > 180:
                basename = basename[:176] + ".png"

        cat_dir = FRAMES_DIR / code
        thumb_dir = THUMBS_DIR / code
        cat_dir.mkdir(parents=True, exist_ok=True)
        thumb_dir.mkdir(parents=True, exist_ok=True)
        full_path = cat_dir / basename
        thumb_path = thumb_dir / (basename[: -len(".png")] + ".webp")

        if full_path.exists() and thumb_path.exists():
            fw, fh = Image.open(full_path).size
            total_full += full_path.stat().st_size
            total_thumb += thumb_path.stat().st_size
            rel_full = f"frames/{code}/{basename}"
            rel_thumb = f"thumbs/{code}/{thumb_path.name}"
            out_frames.append({
                "id": new_id,
                "raw": f.get("raw", orig_id),
                "origId": orig_id,
                "name": f.get("name", orig_id),
                "img": f"{RAW_BASE}/{rel_full}",
                "thumb": f"{RAW_BASE}/{rel_thumb}",
                "file": basename,
                "path": rel_full,
                "thumbPath": rel_thumb,
                "slots": f.get("slots", len(f.get("geo", [])) or 1),
                "geo": f.get("geo", []),
                "cat": f.get("cat", ""),
                "catCode": code,
                "catLabel": f.get("catLabel", ""),
                "width": fw,
                "height": fh,
            })
            continue

        src_path = SRC / f"{orig_id}.png"
        if not src_path.exists():
            failed.append(orig_id)
            continue

        with Image.open(src_path) as im:
            im = im.convert("RGBA")
            w, h = im.size
            scale = min(1.0, 1200 / max(w, h)) if max(w, h) > 0 else 1.0
            if scale < 1.0:
                im = im.resize((round(w * scale), round(h * scale)), Image.LANCZOS)
            im.save(full_path, format="PNG", compress_level=6)
            # Quá nặng (>900KB) → thu thêm về tối đa 1000px cạnh dài.
            if full_path.stat().st_size > 900_000 and max(im.size) > 1000:
                s2 = 1000 / max(im.size)
                im.resize((round(im.width * s2), round(im.height * s2)), Image.LANCZOS).save(
                    full_path, format="PNG", compress_level=6
                )
            fw, fh = Image.open(full_path).size
            thumb = im.copy()
            thumb.thumbnail((480, 480), Image.LANCZOS)
            thumb.save(thumb_path, format="WEBP", quality=78, method=4)

        total_full += full_path.stat().st_size
        total_thumb += thumb_path.stat().st_size
        rel_full = f"frames/{code}/{basename}"
        rel_thumb = f"thumbs/{code}/{thumb_path.name}"
        out_frames.append({
            "id": new_id,
            "raw": f.get("raw", orig_id),
            "origId": orig_id,
            "name": f.get("name", orig_id),
            "img": f"{RAW_BASE}/{rel_full}",
            "thumb": f"{RAW_BASE}/{rel_thumb}",
            "file": basename,
            "path": rel_full,
            "thumbPath": rel_thumb,
            "slots": f.get("slots", len(f.get("geo", [])) or 1),
            "geo": f.get("geo", []),
            "cat": f.get("cat", ""),
            "catCode": code,
            "catLabel": f.get("catLabel", ""),
            "width": fw,
            "height": fh,
        })

    categories = []
    seen_cat = set()
    for c in catalog.get("categories", []):
        if c["id"] in ("__mine",):
            continue
        code, label = cat_info(c["id"]) if c["id"] else ("all", "TatCa")
        entry = {"id": c["id"], "code": code, "label": c["label"], "groupLabel": label, "count": c.get("count", 0)}
        if entry["id"] not in seen_cat:
            seen_cat.add(entry["id"])
            categories.append(entry)
    # Đếm lại count thật theo frames đã xử lý
    real_counts = {}
    for f in out_frames:
        real_counts[f["cat"]] = real_counts.get(f["cat"], 0) + 1
    for c in categories:
        if c["id"] == "":
            c["count"] = len(out_frames)
        elif c["id"] in real_counts:
            c["count"] = real_counts[c["id"]]

    today = date.today().isoformat()
    manifest = {
        "version": "1.0.0",
        "updated": today,
        "brand": "B1sTeam",
        "base": 1200,
        "source": catalog.get("source", ""),
        "categories": categories,
        "frames": out_frames,
    }
    (PB / "manifest.json").write_text(json.dumps(manifest, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")

    # catalog.json: cập nhật link GitHub + tên mới (nguồn cho frontend/live)
    # Chạy lại: catalog id đã là b1spotobot_* — map theo cả id mới lẫn origId.
    by_any = {}
    for nf in out_frames:
        by_any[nf["id"]] = nf
        by_any[nf["origId"]] = nf
    for f in catalog.get("frames", []):
        nf = by_any.get(f["id"]) or by_any.get(f.get("origId", ""))
        if nf:
            f["id"] = nf["id"]
            f["origId"] = nf["origId"]
            f["img"] = nf["img"]
            f["thumb"] = nf["thumb"]
            f["file"] = nf["file"]
            f["path"] = nf["path"]
            f["catCode"] = nf["catCode"]
    catalog["frames"] = [f for f in catalog.get("frames", []) if f["id"] in {x["id"] for x in out_frames}]
    (PB / "catalog.json").write_text(json.dumps(catalog, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")

    # proxy/handler/photobooth_manifest.json (Go embed, schema gần frames_manifest + geo/slots/raw)
    go_frames = []
    for f in out_frames:
        go_frames.append({
            "id": f["id"],
            "name": f["name"],
            "group": f"photoboot_{f['catCode']}",
            "file": f["file"],
            "premium": True,
            "tags": ["photobooth", f["catCode"]],
            "width": f["width"],
            "height": f["height"],
            "worker_path": "",
            "url": f["img"],
            "raw": f["raw"],
            "slots": f["slots"],
            "geo": f["geo"],
            "thumb": f["thumb"],
        })
    go_manifest = {"version": "1.0.0", "updated": today, "brand": "B1sTeam", "frames": go_frames}
    handler_dir = ROOT / "proxy" / "handler"
    (handler_dir / "photobooth_manifest.json").write_text(json.dumps(go_manifest, ensure_ascii=False, separators=(",", ":")) + "\n", encoding="utf-8")

    # Append vào frames_manifest.json (catalog khung chung của proxy)
    fm_path = handler_dir / "frames_manifest.json"
    fm = json.loads(fm_path.read_text(encoding="utf-8"))
    existing_ids = {x.get("id") for x in fm.get("frames", [])}
    added = 0
    for gf in go_frames:
        if gf["id"] not in existing_ids:
            fm["frames"].append({
                "id": gf["id"],
                "name": gf["name"],
                "group": gf["group"],
                "file": gf["file"],
                "premium": True,
                "tags": gf["tags"],
                "width": gf["width"],
                "height": gf["height"],
                "worker_path": "",
                "url": gf["url"],
            })
            added += 1
    fm["updated"] = today
    fm_path.write_text(json.dumps(fm, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")

    # Frontend photobooth-data.ts — ảnh đi qua proxy cùng-origin của backend
    # (/api/v2/locket/gh/..., edge cache 30 ngày) thay vì raw.githubusercontent
    # trực tiếp (hay chậm/đứt từ VN). Manifest cho app/Go vẫn giữ RAW_BASE.
    WEB_BASE = "/api/v2/locket/gh/assets/photobooth"
    ts_frames = []
    for f in out_frames:
        ts_frames.append({
            "id": f["id"],
            "raw": f["raw"],
            "name": f["name"],
            "img": f["img"].replace(RAW_BASE, WEB_BASE),
            "thumb": f["thumb"].replace(RAW_BASE, WEB_BASE),
            "file": f["path"],
            "slots": f["slots"],
            "geo": f["geo"],
            "cat": f["cat"],
            "catLabel": f["catLabel"],
        })
    ts_categories = [{"id": c["id"], "label": c["label"], "count": c["count"]} for c in categories]
    ts = (
        "// Photobooth catalog — sinh tự động bởi public_b1s_locket/scripts/process-photobooth.py.\n"
        "// Ảnh host trên GitHub (public_b1s_locket/assets/photobooth) — web tải qua proxy /api/v2/locket/gh (edge cache), fallback trực tiếp GitHub raw.\n"
        "export interface PhotoboothRect { x: number; y: number; w: number; h: number }\n\n"
        "export interface PhotoboothFrame {\n"
        "  id: string;\n"
        "  raw: string;\n"
        "  name: string;\n"
        "  img: string;\n"
        "  thumb: string;\n"
        "  file: string;\n"
        "  slots: number;\n"
        "  geo: PhotoboothRect[];\n"
        "  cat: string;\n"
        "  catLabel: string;\n"
        "}\n\n"
        "export interface PhotoboothCategory { id: string; label: string; count: number }\n\n"
        "export const PHOTOBOOTH_BASE = 1200;\n\n"
        f"export const PHOTOBOOTH_CATEGORIES: PhotoboothCategory[] = {json.dumps(ts_categories, ensure_ascii=False, indent=1)};\n\n"
        f"export const PHOTOBOOTH_FRAMES: PhotoboothFrame[] = {json.dumps(ts_frames, ensure_ascii=False, indent=1)};\n\n"
        "/** URL dự phòng trực tiếp GitHub raw khi proxy cùng-origin lỗi (file gồm thư mục frames|thumbs/<cat>/<file>). */\n"
        "export function pbFrameProxyUrl(file: string): string {\n"
        "  const rel = file.split('/').map((s) => encodeURIComponent(s)).join('/');\n"
        "  return 'https://raw.githubusercontent.com/nhb-1201/public_b1s_locket/main/assets/photobooth/' + rel;\n"
        "}\n"
    )
    frontend_ts = ROOT.parent / "frontend" / "src" / "components" / "locketgold" / "photobooth-data.ts"
    if frontend_ts.parent.exists():
        frontend_ts.write_text(ts, encoding="utf-8")
        print("frontend ts:", frontend_ts)

    print(f"frames processed: {len(out_frames)} (failed: {len(failed)} {failed[:5]})")
    print(f"full total MB: {total_full / 1e6:.1f}; thumbs total MB: {total_thumb / 1e6:.1f}")
    print("counts:", json.dumps(real_counts))


if __name__ == "__main__":
    main()
