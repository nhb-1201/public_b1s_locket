# FLY-ROTATE — Thay account Fly.io / lấy IP mới cho LocketGold

B1sTeam | b1s.id.vn | @b1steam

Repo này chứa 3 thành phần phải khớp nhau mỗi khi đổi Fly account hoặc Fly cấp IP mới:

| Thành phần | Nơi chạy | Nhận IP Fly bằng cách nào |
| --- | --- | --- |
| MITM proxy (Go) | Fly.io app `b1steam-locketgold` (mặc định) | — (chính là app được cấp IP) |
| DoH worker | Cloudflare Worker `b1steam-dns` (`doh.b1s.id.vn/fly/dns-query`) | secret `FLY_PROXY_IP` |
| Backend B1sTeam | Cloudflare Worker (api-b1steam) | D1 `dns_config.proxy_ip` (hoặc env `DNS_PROXY_IP`) |

IP thật **không bao giờ commit vào repo công khai**. Mọi thao tác dưới đây đi qua script tự động.

## Cách chạy (khuyến nghị)

Từ thư mục gốc repo `public_b1s_locket`:

```powershell
# Xem kế hoạch, không ghi gì (kiểm tra auth, app, CA, IP hiện có)
.\scripts\fly-deploy-sync.ps1 --dry-run

# Chạy thật: tạo app nếu thiếu → đặt CA secrets → deploy → lấy IP → đồng bộ DoH + backend → verify
.\scripts\fly-deploy-sync.ps1
```

Hoặc bằng Node trực tiếp: `node scripts/fly-deploy-sync.mjs --dry-run`.

Tuỳ chọn hay dùng:

- `--app <tên>` — ép tên Fly app (mặc định: env `FLY_APP` → `fly-app.local.json` → `b1steam-locketgold`).
- `--skip-deploy` — bỏ bước deploy (chỉ đồng bộ lại IP hiện tại).
- `--skip-secret-sync` — chỉ deploy + lấy IP, không ghi secret/D1.
- `--shared-ip` — cấp IP dùng chung thay vì IP riêng (proxy raw TCP :443 thường **cần IP riêng**; IP riêng có phí nhỏ tại Fly.io).
- `--backend-dir <đường-dẫn>` — repo backend B1sTeam (mặc định tự tìm `../backend`).
- `--dns-dir <đường-dẫn>` — thư mục DoH worker (mặc định `./dns`).

Script lưu trạng thái cục bộ ở `fly-sync.local.json` + `fly-app.local.json` (đã gitignore).

## Root CA — phần bắt buộc phải đúng

Proxy **không khởi động** nếu thiếu đúng cặp `ROOT_CA_CRT`/`ROOT_CA_KEY` khớp chứng chỉ đã nhúng trong hồ sơ iOS (`ca/root-ca.crt` + backend `ROOT_CA_CRT_B64`). Script tìm CA theo thứ tự:

1. Env `ROOT_CA_CRT_B64` + `ROOT_CA_KEY_B64` (base64 của nội dung PEM).
2. File `ca/root-ca.crt` + `ca/root-ca.key` (key đã gitignore, không có trong repo clone mới).

Nếu mất private key:

- **Khôi phục (khuyến nghị):** lấy lại key từ nơi lưu trữ của B1sTeam hoặc từ account Fly cũ (secrets của Fly chỉ ghi được, không đọc lại qua CLI — nếu còn máy có key cũ thì dùng key đó). Đặt vào `ca/root-ca.key` rồi chạy lại script.
- **Xoay CA (`--rotate-ca`):** sinh Root CA mới bằng `ca/gen-ca.py`. Hệ quả bắt buộc xử lý hết:
  1. Cập nhật env secret `ROOT_CA_CRT_B64` của backend B1sTeam bằng chứng chỉ mới (base64 phần thân PEM) rồi deploy lại backend — nếu không, hồ sơ tải mới vẫn chứa CA cũ.
  2. Mọi user đã cài hồ sơ cũ phải **tải lại hồ sơ** (qua `/locketgold/nang-cap` hoặc `/locketvip`) vì iPhone chỉ tin CA đã unlock trong hồ sơ.
  3. Không commit file `*.key` mới.

## Khi đổi account Fly.io sang account mới

1. `flyctl auth login` bằng account mới (`flyctl auth whoami` phải đúng người).
2. Chạy `.\scripts\fly-deploy-sync.ps1 --dry-run` — script báo app chưa tồn tại trong account.
   Tên `b1steam-locketgold` là duy nhất toàn cục: nếu account cũ còn giữ tên, script tự thử `b1steam-locketgold-2`, `-<random>` và lưu tên trúng vào `fly-app.local.json`.
3. Chạy thật không `--dry-run`. Script tạo app → set CA secrets → deploy (remote builder) → cấp IPv4 → ghi secret `FLY_PROXY_IP` cho DoH worker → ghi `dns_config.proxy_ip` trong D1 backend → verify `doh.b1s.id.vn/health` + `/health/fly` (`answerMatches=true`).
4. Kiểm tra bù trong app Locket sau khi cài lại hồ sơ (username phải ở trạng thái đã duyệt ở `/locketgold/lich-su`).

## Verify thủ công sau khi chạy script

```bash
curl https://doh.b1s.id.vn/health
curl https://doh.b1s.id.vn/health/fly
flyctl status -a <app-tên-trong-fly-app.local.json>
flyctl ips list -a <app>
flyctl logs -a <app> --no-tail | tail -20
```

`/health/fly` phải trả `answerMatches: true` (DoH đang trả đúng IP của app hiện tại). Nếu vừa đổi IP, chờ 1–2 phút cho secret lan truyền rồi kiểm tra lại.

## Lỗi thường gặp

- `Chưa đăng nhập flyctl` → `flyctl auth login`.
- Thiếu Root CA key (exit 2) → xem mục Root CA ở trên. **Đừng** deploy thiếu CA: machine sẽ crash-loop.
- `wrangler secret put` lỗi quyền → `npx wrangler login` trong thư mục `dns/`.
- Verify `answerMatches=false` → secret chưa lan truyền, hoặc DoH worker vẫn giữ IP cũ: chạy lại script với `--skip-deploy --skip-secret-sync`? Không — chạy lại có đồng bộ (`--skip-deploy` vẫn đồng bộ IP hiện tại của app).
- App tạo xong nhưng IP chưa có → script tự `ips allocate-v4`; nếu Fly báo cần thanh toán/IP riêng, xử lý billing trong account Fly rồi chạy lại.
