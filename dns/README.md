# B1sTeam — DNS Worker (`dns/`)

Cloudflare Worker làm **DoH (DNS over HTTPS)** cho LocketGold (Free). Đường token
phân bổ cố định một họ upstream theo tài khoản — Google DNS hoặc Cloudflare chặn
mã độc (1.1.1.2), gồm cả IPv6, tự fallback khi lỗi. Viết bằng **JavaScript thuần +
JSDoc** nên không cần toolchain TypeScript.

## Routes

| Method     | Path                     | Mô tả                                                                 |
| ---------- | ------------------------ | --------------------------------------------------------------------- |
| GET/POST   | `/health`                | `{"ok":true,"service":"b1steam-dns"}`                                 |
| GET/POST   | `/<segment>/dns-query`   | Đường token: allow-list → IP Fly MITM; còn lại forward upstream đã phân bổ (hash của segment quyết định họ) |
| GET/POST   | `/fly/dns-query`         | Đường công khai: host trong allow-list → IP proxy Fly.io, còn lại → REFUSED |

### Định dạng truy vấn

Cả hai định dạng đều được hỗ trợ:

* **RFC 8484 wire format** — `Content-Type: application/dns-message` (POST body là
  bytes DNS). Worker đọc QNAME/QTYPE, dựng lại câu trả lời A record nếu host
  nằm trong allow-list, nếu không (đường token) thì chuyển tiếp nguyên bytes
  lên upstream đã phân bổ.
* **JSON API** — `Accept: application/dns-json` (GET `?name=…&type=…`). Kết quả
  trả về đúng `{Status, TC, RD, RA, AD, CD, Question, Answer, Comment}`.

### Phân bổ upstream (đường token)

Họ upstream cố định theo khóa phân bổ bằng hash FNV-1a (`stableHash32` trong
`src/resolve.js`, cùng thuật toán với backend `lib/dnsalloc` và Go proxy):

| Họ | IPv4 | IPv6 |
| --- | --- | --- |
| Cloudflare (chặn mã độc) | 1.1.1.2, 1.0.0.2 | 2606:4700:4700::1112, 2606:4700:4700::1002 |
| Google DNS | 8.8.8.8, 8.8.4.4 | 2001:4860:4860::8888, 2001:4860:4860::8844 |

Thử theo thứ tự: IP trong họ được phân bổ (chính → dự phòng), rồi họ còn lại.
JSON API: Cloudflare `/dns-query`, Google `/resolve`.

### Header chung

```
Cache-Control: public, max-age=60, s-maxage=60
Access-Control-Allow-Origin: *
Access-Control-Allow-Methods: GET, POST, OPTIONS
Vary: Accept
```

### Giới hạn tần suất

60 truy vấn / 10 phút / IP (token bucket trong `Map` ở module scope của isolate,
tự dọn rác theo kiểu lazy). Vượt giới hạn → **HTTP 429** kèm body JSON và
header `Retry-After: 600`.

## Allow-list

`src/whitelist.js` — host nào bị ép về proxy MITM của Fly.io:

| Loại      | Host                                                                                                                       |
| --------- | -------------------------------------------------------------------------------------------------------------------------- |
| Chính xác | `api.revenuecat.com`, `api.rc-backup.com`, `rev.cat`, `api.locketcamera.com`, `cdn.locketcamera.com`, `public.locketcamera.com`, `locket.camera`, `us-central1-locket-4252a.cloudfunctions.net`, `firebasestorage.googleapis.com` |
| Hậu tố   | `*.firebaseremoteconfig.googleapis.com`, `*.firebaseremoteconfig.google.com`, `*.remoteconfig.googleapis.com`                  |

> Đường public `/fly` **không bao giờ** trở thành open-resolver: tên ngoài
> allow-list nhận REFUSED. Chỉ đường token mới được phân bổ upstream.

## Cấu hình (`wrangler.toml`)

| Biến             | Mặc định                     | Ý nghĩa                                     |
| ---------------- | ---------------------------- | -------------------------------------------- |
| `FLY_PROXY_IP`   | *(secret, không commit)*     | IP Fly.io MITM — đặt bằng `npx wrangler secret put FLY_PROXY_IP` |

## Chạy thử

```bash
cd dns
node --test "test/**/*.test.js"     # 16 test, không cần cài gói
npx wrangler dev                   # chạy local (cần wrangler)
```

```bash
curl https://doh.b1s.id.vn/health
curl -H 'accept: application/dns-json' \
  'https://doh.b1s.id.vn/fly/dns-query?name=api.revenuecat.com&type=A'
```

## Cấu trúc mã nguồn

| Tệp               | Vai trò                                              |
| ----------------- | ---------------------------------------------------- |
| `src/index.js`    | Entrypoint của worker, định tuyến và header         |
| `src/resolve.js`  | Pool upstream + phân bổ theo hash, parse/build DNS wire, cache |
| `src/whitelist.js`| Danh sách host Locket/Firebase/RevenueCat             |
| `src/ratelimit.js`| Token bucket mỗi IP                                 |
