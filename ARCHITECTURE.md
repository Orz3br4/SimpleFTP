# SimpleFTP 架構與技術細節

這份文件說明 SimpleFTP 的整體架構、各模組的職責、通訊協定與重要的實作決策。使用方式請看 [README.md](README.md)。

> [IMPLEMENTATION_PLAN.md](IMPLEMENTATION_PLAN.md) 是最初的規劃，原本以 Python + FastAPI 為前提。實際實作改用 **Go**（單一執行檔、免安裝執行環境），API 路徑也和規劃不同；以本文件和 README 為準。

---

## 1. 概觀

SimpleFTP 是一個在區域網路內傳檔案的小工具：主機（通常是電腦）執行一個 Go 程式，其他裝置用**瀏覽器**連進來，不需要安裝 App。

| 項目 | 選擇 |
|---|---|
| 後端 | Go 1.25+（使用 `os.Root`；`go.mod` 目前為 1.27.5） |
| 前端 | 原生 HTML / CSS / JavaScript，無框架、無建置流程，用 `go:embed` 編進執行檔 |
| 即時通訊 | WebSocket（`github.com/coder/websocket`，零相依） |
| QR Code | `github.com/skip2/go-qrcode` |
| 磁碟空間查詢 | `golang.org/x/sys`（Windows `GetDiskFreeSpaceEx`，Unix `statfs`） |
| 自動尋找 | 自行實作的 mDNS 子集，封包格式與群播用 `golang.org/x/net`（`dnsmessage`、`ipv4`） |
| 發佈 | `build.ps1` 交叉編譯 Windows / Linux / macOS × amd64 / arm64，`CGO_ENABLED=0`；推送版本標籤後由 GitHub Actions 發佈到 Releases |

### 已完成的階段

| 階段 | 內容 |
|---|---|
| 1 | 共享資料夾：列表、上傳、下載、QR Code、區網 IP 偵測 |
| 2 | 安全性：PIN 配對、登入鎖定、CSRF 防護、檔名清理、大小與磁碟空間限制、選用 HTTPS |
| 3 | 大檔與續傳：8 MB 分塊、平行上傳、CRC-32 校驗、斷線自動重試、重新啟動後續傳、下載 `Range` |
| 4 | 即時互動：WebSocket、線上裝置清單、裝置間點對點傳送（經主機中轉）、檔案變更廣播 |
| 5 | 電腦互連：mDNS 自動尋找主機、命令列客戶端、Windows 防火牆檢查與提示 |

---

## 2. 系統架構圖

```mermaid
flowchart TB
    subgraph Clients["區網內的裝置（瀏覽器）"]
        Phone["📱 手機 Safari / Chrome"]
        Tablet["📲 平板"]
        PC["💻 其他電腦"]
    end

    subgraph Host["主機：simpleftp 執行檔"]
        direction TB
        Main["main.go<br/>參數 · 網址偵測 · QR Code · TLS · 啟動"]
        subgraph HTTP["net/http 伺服器"]
            MW["中介層<br/>安全標頭 · CSP · CrossOriginProtection"]
            Server["internal/server<br/>REST API · WebSocket · 傳送 API"]
            Static["web/static（go:embed）<br/>index.html · app.js · style.css"]
        end
        Auth["internal/auth<br/>PIN · 工作階段 · 鎖定"]
        Hub["internal/hub<br/>線上裝置 · 事件推送 · 傳送狀態機"]
        Storage["internal/storage<br/>os.Root 安全存取 · 分塊上傳 · 傳送暫存"]
        Net["internal/netutil<br/>區網 IP 排序"]
        TLS["internal/tlsutil<br/>自簽憑證"]
    end

    subgraph Disk["磁碟"]
        Shared["shared/<br/>共享資料夾"]
        Tmp["shared/.simpleftp-tmp/<br/>*.upload · *.json · *.part<br/>transfers/&lt;id&gt;/&lt;i&gt;/檔案"]
        Cert["%AppData%/SimpleFTP/tls/<br/>cert.pem · key.pem"]
    end

    Phone & Tablet & PC -- "HTTP(S) REST" --> MW
    Phone & Tablet & PC <-- "WebSocket /api/ws" --> MW
    MW --> Server
    MW --> Static
    Server --> Auth
    Server --> Hub
    Server --> Storage
    Main --> Net
    Main --> TLS
    Main --> Server
    Storage --> Shared
    Storage --> Tmp
    TLS --> Cert
```

### 模組相依關係

```mermaid
flowchart LR
    main --> server
    main --> auth
    main --> hub
    main --> storage
    main --> netutil
    main --> tlsutil
    main --> mdns
    main --> client
    main --> firewall
    server --> auth
    server --> hub
    server --> storage
    server --> web
```

`hub` 不知道 WebSocket，也不碰檔案；`storage` 不知道 HTTP。`server` 是唯一把它們接起來的地方，所以 `hub` 和 `storage` 都可以不開網路直接做單元測試。

---

## 3. 專案結構

```
main.go                        進入點：旗標、網址偵測、PIN、TLS、啟動畫面、優雅關閉
cli.go                         命令列客戶端：discover、list、send、get
build.ps1                      交叉編譯腳本
.github/workflows/
  ci.yml                       測試、格式檢查、建置所有平台
  release.yml                  版本標籤觸發的發佈流程
internal/
  auth/auth.go                 PIN 驗證、工作階段 token、失敗鎖定
  client/
    client.go                  主機 API 的客戶端：登入、列表、下載、憑證確認
    upload.go                  分塊上傳、重試、續傳
  firewall/                    檢查 Windows 防火牆規則（只讀取，不修改）
  mdns/
    mdns.go                    DNS 記錄與封包
    advertise.go               主機端：回應查詢、換網路時重新加入群播
    browse.go                  客戶端：尋找主機
  hub/
    hub.go                     裝置與連線管理、事件廣播
    transfer.go                裝置間傳送的狀態機
    ua.go                      由 User-Agent 猜裝置名稱、清理名稱
  netutil/netutil.go           列出並排序本機 IPv4 位址
  netutil/kind_*.go            依作業系統判斷 Wi-Fi／有線
  server/
    server.go                  路由、安全標頭、列表/上傳/下載/QR Code
    auth.go                    登入、登出、protect 中介層
    chunked.go                 分塊上傳 API
    ws.go                      WebSocket 端點
    transfer.go                裝置間傳送 API、下載完成偵測
  storage/
    storage.go                 os.Root、路徑驗證、檔名清理、同名改名、一次上傳
    chunked.go                 分塊上傳的狀態與持久化
    transfer.go                傳送暫存區
    diskfree_*.go              各平台的剩餘空間與「磁碟已滿」判斷
  tlsutil/tlsutil.go           自簽憑證的產生、沿用與指紋
web/
  embed.go                     go:embed static
  static/                      網頁介面
```

---

## 4. 啟動流程（main.go）

```mermaid
sequenceDiagram
    participant U as 使用者
    participant M as main
    participant S as storage
    participant N as netutil
    participant T as tlsutil
    participant H as http.Server

    U->>M: 執行 simpleftp [-port -dir -pin -tls ...]
    M->>M: 產生 6 位數 PIN（或驗證 -pin）
    M->>S: storage.Open(dir)：建立 .simpleftp-tmp、清除過期暫存、載入未完成上傳
    M->>M: net.Listen(bind:port)
    M->>N: LANAddrs()：列出並排序 IPv4
    opt -tls 或 -cert
        M->>T: LoadOrCreate / Load，計算 SHA-256 指紋
    end
    M->>M: hub.New()；server.New(store, Options)
    opt 沒有 -no-mdns，也不是只在本機監聽
        M->>M: mdns.Advertise()
    end
    M->>M: firewall.Check()
    M->>U: 印出網址、PIN、指紋、QR Code（內含 #pin=）
    M->>H: srv.Serve(ln)
    U->>M: Ctrl+C
    M->>M: hub.Close()（關閉所有 WebSocket）
    M->>H: Shutdown（最多等 5 秒）
```

### 區網 IP 排序（netutil）

每個位址會先分類：Windows 用 `GetAdaptersInfo` 取得網卡類型，Linux 看 `/sys/class/net/<介面>/wireless`，其他情況（例如 macOS）依介面名稱判斷，判斷不出來就只靠預設路由排序。

一台電腦常有多張網卡（Wi-Fi、乙太網路、VPN、WSL、Hyper-V、Docker），只有其中一兩個是手機連得到的。每個位址的分數如下，由高到低排序，第一個就是 QR Code 用的網址：

| 條件 | 分數 |
|---|---|
| Wi-Fi | +200 |
| 預設路由所用的位址（對 `192.0.2.1` 做 UDP Dial 取得，不會真的送封包） | +100 |
| `192.168.x.x` | +30 |
| `10.x.x.x` | +20 |
| 其他私有位址 | +10 |
| 虛擬網卡（介面名稱含 vethernet、wsl、docker、tun 等關鍵字） | −200 |

Wi-Fi 的分數高於預設路由，因為手機只能連 Wi-Fi；電腦同時插網路線時，預設路由會走有線，而有線和 Wi-Fi 可能是不相通的兩個網路。

網頁上的「其他裝置連線」可以切換到其他位址的 QR Code。

位址不是只在啟動時抓一次：`server.Options.Links` 是函式，`/api/info` 和 `/api/qr.png` 每次請求都重新查詢，網頁每次開啟連線視窗也會重新載入。終端機由 `watchBest`（main.go）每 3 秒檢查一次，最佳位址連續兩次都是同一個新位址時，才重印網址和 QR Code。使用 `-bind` 指定 IP 時不檢查。使用 `-tls` 時，執行中換網路不會重新產生自簽憑證，新 IP 不在憑證內，瀏覽器會多警告一次；重新啟動就會更新。

---

## 5. HTTP 層

### 5.1 中介層（由外到內）

1. **`securityHeaders`**：`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`X-Frame-Options: DENY`，以及 CSP：
   ```
   default-src 'self'; connect-src 'self' ws://HOST wss://HOST; img-src 'self' data:;
   style-src 'self'; script-src 'self'; frame-ancestors 'none'
   ```
   `connect-src` 明確寫出 `ws://` 和 `wss://`，因為舊版 Safari 不把同主機的 WebSocket 算進 `'self'`。
2. **`http.CrossOriginProtection`**（Go 1.25 標準函式庫）：依 `Sec-Fetch-Site` / `Origin` 拒絕跨站的非安全方法請求（CSRF）。
3. **`ServeMux`**：使用 Go 1.22 的方法與萬用字元路由，例如 `GET /api/download/{path...}`。
4. **`protect`**：需要登入的端點，從 cookie 或 `Authorization: Bearer` 取得 token 並驗證。

### 5.2 伺服器設定

- `ReadHeaderTimeout` 10 秒、`IdleTimeout` 120 秒。
- **不設** Read/Write timeout：大檔傳輸本來就可能很久。
- 靜態檔加 `Cache-Control: no-cache`，API 回應加 `no-store`。
- TLS 握手錯誤的日誌會被過濾掉（瀏覽器每次拒絕自簽憑證都會產生一筆）。

### 5.3 完整 API

除了 `/api/session`、`/api/auth`、`/api/logout` 與靜態檔，其他都需要登入。

| 方法 | 路徑 | 說明 |
|---|---|---|
| `GET` | `/api/session` | 是否需要登入、是否已登入 |
| `POST` | `/api/auth` | `{"pin"}` → 設定 cookie，也回傳 token |
| `POST` | `/api/logout` | 登出 |
| `GET` | `/api/info` | 版本、網址、大小上限、剩餘空間 |
| `GET` | `/api/files?path=` | 資料夾內容（資料夾在前，依名稱排序） |
| `POST` | `/api/upload?path=` | multipart 一次上傳（給 curl 等簡單用途） |
| `POST` | `/api/uploads` | 開始或接續分塊上傳 |
| `GET` | `/api/uploads/{id}` | 查詢缺少的分塊 |
| `PUT` | `/api/uploads/{id}/chunks/{index}` | 上傳一個分塊，可附 `X-Chunk-CRC32` |
| `POST` | `/api/uploads/{id}/complete` | 完成；缺分塊時回 409 與 `missing` |
| `DELETE` | `/api/uploads/{id}` | 取消 |
| `GET` | `/api/download/{path}` | 下載，支援 `Range` |
| `GET` | `/api/qr.png?url=` | 指定網址的 QR Code（含 PIN；只接受主機自己的網址，否則 404） |
| `WS` | `/api/ws` | 即時連線 |
| `POST` | `/api/transfers` | 發起裝置間傳送 |
| `POST` | `/api/transfers/{id}/accept`、`/decline`、`/cancel` | 接受、拒絕、取消 |
| `POST` | `/api/transfers/{id}/files/{i}/upload` | 傳送端開始上傳第 i 個檔案 |
| `GET` | `/api/transfers/{id}/files/{i}?t=` | 接收端下載第 i 個檔案 |

### 5.4 錯誤回應

一律是 JSON `{"error": "中文訊息"}`，並使用對應的狀態碼：

| 狀態碼 | 情況 |
|---|---|
| 400 | 路徑無效、格式錯誤、分塊大小錯誤 |
| 401 | 未登入或工作階段過期 |
| 403 | 傳送權杖錯誤、不是自己的傳送 |
| 404 | 檔案、上傳或傳送不存在 |
| 409 | 分塊未到齊、傳送狀態已改變、對方離線 |
| 413 | 超過單檔大小上限 |
| 422 | 分塊 CRC-32 不符 |
| 429 | 登入嘗試過多（附 `Retry-After`）、進行中的傳送太多 |
| 503 | 進行中的上傳太多 |
| 507 | 主機磁碟空間不足 |

### 5.5 中文檔名下載

`Content-Disposition` 同時給 ASCII 後備名稱和 RFC 5987 編碼：

```
attachment; filename="____.mp4"; filename*=UTF-8''%E6%B8%AC%E8%A9%A6.mp4
```

下載使用 `http.ServeContent`，自動處理 `Range`、`If-Modified-Since` 與 Content-Type。

---

## 6. 驗證與安全（internal/auth、server/auth.go）

```mermaid
sequenceDiagram
    participant B as 瀏覽器
    participant S as 伺服器
    participant A as auth.Manager

    alt 掃 QR Code
        B->>B: 開啟 http://IP:port/#pin=123456
        B->>B: 立刻用 history.replaceState 清除網址中的 PIN
    else 手動輸入
        B->>B: 輸入 PIN
    end
    B->>S: POST /api/auth {"pin"}
    S->>A: Login(ip, pin)
    alt PIN 正確
        A-->>S: 64 字元 hex token（24 小時）
        S-->>B: Set-Cookie: simpleftp_session（HttpOnly, SameSite=Strict, TLS 時 Secure）
    else 錯誤
        A-->>S: ErrWrongPIN（剩餘次數）或 ErrLocked（等待時間）
        S-->>B: 401 / 429 + Retry-After
    end
```

- **PIN**：`crypto/rand` 產生 6 位數；`-pin` 可指定 4–12 位數字。以 `subtle.ConstantTimeCompare` 比對。
- **鎖定**：同一 IP 連錯 5 次鎖 1 分鐘，之後每次鎖定時間加倍，最長 15 分鐘。
- **工作階段**：只存在記憶體，重新啟動主機後全部失效。過期項目與一小時沒動靜的失敗紀錄會被清掉，map 不會無限成長。
- **QR Code 內含 PIN**：放在 URL 的 `#` 片段，瀏覽器不會送給伺服器，也不會出現在 Referer。
- **`-no-auth`**：`protect` 直接放行，啟動畫面會顯示警告。

### HTTPS（internal/tlsutil）

- 自簽 ECDSA 憑證，有效期一年，SAN 包含目前所有區網 IP。
- 存在 `os.UserConfigDir()/SimpleFTP/tls`，重新啟動會沿用，瀏覽器的「繼續前往」例外因此不會失效。
- 剩不到 30 天就到期，或沒有涵蓋目前的 IP 時，會自動重新產生。
- 啟動時印出 SHA-256 指紋，讓使用者和瀏覽器顯示的指紋比對。
- `-cert` / `-key` 可改用自備憑證。

---

## 7. 儲存層（internal/storage）

### 7.1 路徑安全

所有檔案存取都經過 **`os.Root`**（Go 1.24+）。即使遇到符號連結，也不可能存取到共享資料夾以外的地方，這是作業系統層級的保證。另外還有 `CleanRel` 做第一道檢查：

- `\` 轉成 `/`，去掉頭尾的 `/`
- 拒絕空段、`.` 開頭的段（同時擋掉 `..` 和隱藏檔）、`:`（Windows 磁碟代號、ADS）、NUL

列表只顯示一般檔案和資料夾；符號連結、裝置檔、`.` 開頭的項目都隱藏。

### 7.2 檔名清理（SanitizeName）

1. 只取最後一段（去掉任何目錄部分）
2. 刪除控制字元，`<>:"|?*` 換成 `_`
3. 去掉頭尾空白、結尾的 `.` 和空白（Windows 會默默刪掉）、開頭的 `.`
4. Windows 保留名稱（`CON`、`NUL`、`COM1`…）前面加 `_`
5. 超過 200 bytes 時在 UTF-8 字元邊界截斷，並保留副檔名
6. 清理後若為空字串，改用 `file`

**同名改名**：`reserve` 依序嘗試 `name`、`name (1).ext`、`name (2).ext`…，以小寫比對，以支援不分大小寫的檔案系統。正在改名中的名稱會先保留起來，兩個同時上傳的同名檔案不會互相覆蓋。

### 7.3 一次上傳（multipart）

先串流寫入 `.simpleftp-tmp/<random>.part`，完成後才 rename 到目的地。失敗的上傳不會留下殘缺檔。`limitReader` 讀超過上限時立即中止。

### 7.4 分塊上傳

```mermaid
sequenceDiagram
    participant B as 瀏覽器
    participant S as 伺服器
    participant D as 磁碟（.simpleftp-tmp）

    B->>S: POST /api/uploads {path,name,size,lastModified}
    alt 有相同檔案的未完成上傳（同資料夾、檔名、大小、修改時間）
        S-->>B: 200 {id, missing:[...], resumed:true}
    else 新上傳
        S->>D: 建立 <id>.upload 並 Truncate(size)（預先配置，空間不足立刻失敗）
        S->>D: 寫入 <id>.json（狀態）
        S-->>B: 201 {id, chunkSize:8MB, missing:[0..n-1]}
    end
    par 同時 3 塊
        B->>S: PUT /chunks/i（原始位元組 + X-Chunk-CRC32）
        S->>S: 讀滿整塊並檢查長度與 CRC-32
        S->>D: WriteAt(offset)，更新位元集，原子性重寫 <id>.json
        S-->>B: 204
    end
    B->>S: POST /complete
    S->>D: 關閉檔案，rename 到目的地（自動改名）
    S-->>B: 201 {name,size}
```

設計重點：

- **直接寫到最終位置**：每塊用 `WriteAt` 寫到自己的位移，完成時只需要 rename。沒有合併步驟，磁碟上也不會有兩份。
- **狀態持久化**：`<id>.json` 記錄已收到分塊的位元集，每收到一塊就以「暫存檔 + rename」原子性改寫，主機重新啟動後可以接續。
- **鎖的設計**：每個上傳有 `io`（RWMutex）和 `mu`（Mutex）兩把鎖。寫分塊時持有 `io` 的共享鎖，完成或取消時持有獨占鎖，所以檔案不會在寫到一半時被關閉。`mu` 保護中繼資料。
- **緩衝區**：8 MB 的 buffer 從 `sync.Pool` 取用。
- **限制**：最多 200 個未完成上傳；閒置超過 24 小時的會被清除。只有在資料檔也超過 24 小時沒被修改時才清除，以免誤刪另一個 SimpleFTP 程序正在用的上傳。
- **重新啟動時**：`loadUploads` 會驗證每個 `.json`（ID、大小、位元集長度、路徑、檔名、資料檔大小），不合格就連同資料檔一起刪掉。

> 校驗用 CRC-32 而不是 SHA-256：瀏覽器只在 HTTPS 或 localhost 提供 `crypto.subtle`，在 `http://192.168.x.x` 上無法使用。CRC-32 用來偵測傳輸錯誤已經足夠，前端用查表法自行計算。

### 7.5 傳送暫存區

```
shared/.simpleftp-tmp/transfers/<transferID>/<fileIndex>/<檔名>
```

- 每個檔案有自己的子資料夾。同一次傳送裡有兩個同名、同大小的檔案時，分塊續傳的比對才不會混淆。
- 路徑以 `.` 開頭，`CleanRel` 會拒絕，一般的檔案 API 無法存取。
- 傳送只存在記憶體，所以啟動時會清掉超過一小時沒動靜的傳送資料夾。

### 7.6 磁碟空間

上傳前會檢查：`剩餘空間 ≥ 檔案大小 + -min-free（預設 256 MB）`。分塊上傳開始時也會用 `Truncate` 預先配置空間。寫入時若仍遇到磁碟已滿（Windows `ERROR_DISK_FULL`、Unix `ENOSPC`、`EDQUOT`），回傳 507。

---

## 8. 即時連線（internal/hub、server/ws.go）

### 8.1 裝置身分

```mermaid
flowchart LR
    LS["localStorage<br/>simpleftp.deviceKey<br/>（24 字元隨機，URL-safe）"] -- "hello.key / X-Device-Key" --> SRV["伺服器"]
    SRV -- "SHA-256('simpleftp-device:'+key) 前 8 bytes" --> ID["裝置 ID（16 hex）<br/>公開給其他裝置"]
```

- 金鑰只在瀏覽器和主機之間傳遞，其他裝置只看得到雜湊後的 ID，無法冒充別人。
- 同一個瀏覽器的所有分頁共用金鑰，所以算同一台裝置，事件會送到每個分頁。
- localStorage 不能用時（例如被封鎖），金鑰只保存在記憶體，只對目前頁面有效。

### 8.2 裝置名稱

`GuessName(userAgent, touch)`：

| 判斷 | 名稱 | 種類 |
|---|---|---|
| `iPhone` / `iPod` | iPhone | phone |
| `iPad`，或 `Macintosh` 加觸控螢幕（iPadOS 會偽裝成 Mac） | iPad | tablet |
| `Android` + `Mobile` | Android 手機 | phone |
| `Android` | Android 平板 | tablet |
| Windows / Mac / Chromebook / Linux | 例如「Windows 電腦（Edge）」，加上瀏覽器名稱以區分同一台電腦上的不同瀏覽器 | desktop |

- 自動取的名稱若和其他線上裝置重複，會加上「 2」「 3」。
- 使用者自訂的名稱存在 localStorage，連線時隨 `hello` 送出。
- `CleanName` 會去掉控制字元與零寬字元、合併連續空白，最多 32 個字。

### 8.3 WebSocket 協定

```mermaid
sequenceDiagram
    participant P as 網頁
    participant W as ws.go
    participant H as hub

    P->>W: GET /api/ws（Upgrade；cookie 驗證；Origin 必須是同主機）
    P->>W: {"type":"hello","key","name","touch"}（15 秒內）
    W->>H: Join(hello, User-Agent)
    H-->>P: {"type":"welcome","you","devices","transfers"}
    H-->>其他人: {"type":"devices",...}（新裝置上線時）
    loop 連線期間
        H-->>P: devices / files_changed / transfer / you
        P->>W: {"type":"rename","name"} / {"type":"ping"}
        W-->>P: {"type":"pong"}
        W->>P: 每 25 秒 WebSocket Ping；順便檢查 token 是否仍有效
    end
    alt 已登出或工作階段過期
        W-->>P: Close 4001 → 網頁顯示 PIN 畫面
    else 斷線
        W->>H: Leave → 8 秒寬限期後才算離線
    end
```

**伺服器 → 網頁事件**

| type | 內容 | 時機 |
|---|---|---|
| `welcome` | `you`、`devices[]`、`transfers[]` | 連線成功（含重新連線），網頁據此同步全部狀態 |
| `devices` | `devices[]`（依名稱排序） | 裝置上線、離線、改名 |
| `you` | 自己的裝置資訊 | 改名成功 |
| `files_changed` | `path`、`name`、`by`、`byName` | 共享資料夾有新檔案 |
| `transfer` | 傳送的完整狀態（見 9.2） | 傳送的任何變化；進度最多每 300 ms 一次 |
| `pong` | — | 回應網頁的 `ping` |

**hub 的設計**

- 每個連線是一個 `Client`，內含容量 256 的訊息 channel。hub 送訊息**永不阻塞**：channel 滿了就直接斷開那個慢客戶端，讓它重新連線並取得新的 `welcome`。一台卡住的手機因此不會拖慢其他人。
- 讀寫分開：`ws.go` 的主 goroutine 讀訊息，`wsWriter` goroutine 負責寫入、Ping 與 token 檢查，每次寫入有 10 秒逾時。
- **離線寬限期 8 秒**：重新整理頁面或 Wi-Fi 短暫中斷時，其他人的清單不會閃一下消失再出現。
- 讀取上限 4 KB。

### 8.4 網頁端的連線維護

- 斷線後以 1、2、4… 秒退避重連，最長 15 秒；斷線時順便查一次檔案列表，若回 401 就回到登入畫面。
- **手機休眠問題**：iOS 背景執行時連線可能已經死掉，但 `readyState` 仍是 OPEN。所以頁面回到前景（`visibilitychange`）或網路恢復（`online`）時，網頁會送 `ping`，4 秒內沒收到 `pong` 就主動重連。
- 檔案列表：有即時連線時每 30 秒輪詢一次（只為了抓到直接在主機硬碟上做的變更），沒有時每 5 秒一次。

---

## 9. 裝置間傳送

### 9.1 流程

```mermaid
sequenceDiagram
    participant A as 傳送端 A
    participant S as 主機
    participant B as 接收端 B

    A->>S: POST /api/transfers {to:B, files:[{name,size}]}（X-Device-Key）
    S->>S: 檢查：A 在線、B 在線、不是自己、大小上限、總大小 ≤ 剩餘空間
    S-->>A: 201 transfer（pending）
    S-->>B: transfer（pending，含下載 token）
    B->>B: 跳出「收到檔案」對話框
    B->>S: POST /accept
    S-->>A: transfer（accepted）
    loop 每個檔案
        A->>S: POST /files/i/upload → 取得上傳 id
        A->>S: PUT /api/uploads/{id}/chunks/...（同第 3 階段）
        S-->>A: transfer 進度
        S-->>B: transfer 進度（received）
        A->>S: POST /api/uploads/{id}/complete
        S-->>B: transfer（files[i].ready = true）
    end
    B->>S: GET /files/i?t=token
    S->>S: 完整送達 → Delivered；60 秒後刪除暫存檔
    S-->>A: transfer（delivered）
    Note over S: 全部送達 → done → 2 分鐘後從記憶體移除並刪除資料夾
```

### 9.2 狀態機

```mermaid
stateDiagram-v2
    [*] --> pending: CreateTransfer
    pending --> accepted: 接收端接受
    pending --> declined: 接收端拒絕
    pending --> cancelled: 任一端取消
    pending --> expired: 30 分鐘沒回應
    accepted --> done: 所有檔案都已完整下載
    accepted --> cancelled: 任一端取消
    accepted --> expired: 上傳停滯 1 小時<br/>或檔案就緒後 24 小時沒人下載
    done --> [*]: 2 分鐘後移除
    declined --> [*]: 2 分鐘後移除
    cancelled --> [*]: 2 分鐘後移除
    expired --> [*]: 2 分鐘後移除
```

結束狀態（done、declined、cancelled、expired）會再保留 2 分鐘，讓兩邊的頁面顯示結果。hub 每 15 秒執行一次 `Sweep` 處理逾時與移除。

**事件內容（TransferView）**

```json
{
  "id": "32 hex", "state": "accepted",
  "from": {"id","name","kind"}, "to": {"id","name","kind"},
  "files": [{"name","size","received","ready","delivered"}],
  "totalSize": 0, "received": 0, "created": "RFC3339",
  "token": "只給接收端"
}
```

### 9.3 權限

| 動作 | 誰可以 |
|---|---|
| 接受、拒絕 | 只有接收端，且必須在 pending 狀態 |
| 取消 | 任一端，且尚未結束 |
| 上傳檔案 | 只有傳送端，且在 accepted 狀態、該檔尚未就緒 |
| 下載檔案 | 持有接收端 token 的人，檔案已就緒，狀態為 accepted 或 done |

裝置身分由 `X-Device-Key` 判斷。下載是用 `<a download>` 發起的，無法加標頭，所以改用 URL 中只發給接收端的 token。token 以 `ConstantTimeCompare` 比對。

### 9.4 與分塊上傳的銜接

傳送檔案的上傳完全沿用第 3 階段的 `/api/uploads/{id}/...`。伺服器另外記錄「上傳 ID → (傳送 ID, 檔案序號)」的對應（`tlinks`）：

- 每收到一個分塊 → `hub.Progress`
- 上傳完成 → `hub.FileReady`，不會廣播 `files_changed`
- 傳送結束 → 取消該傳送所有未完成的上傳；如果不是 done，立即刪除資料夾

### 9.5 「下載完成」的判斷

`countingWriter` 包住 `ResponseWriter`，記錄狀態碼和實際送出的位元組數。以下情況才算送達：

- **200**：送出的位元組數 = Content-Length = 檔案大小
- **206**：送出的位元組數 = Content-Length，而且 `Content-Range` 一直到最後一個位元組（也就是續傳的下載跑完了）

下載中斷不算送達，可以重新下載。HEAD 請求也不算。送達後會保留 60 秒才刪除，因為有些下載管理器會抓兩次。

### 9.6 限制

| 項目 | 值 |
|---|---|
| 每次傳送的檔案數 | 1–1000 |
| 每台裝置同時進行中的傳送 | 20 |
| 請求本身的大小 | 256 KB |

---

## 10. 前端（web/static）

單一頁面，沒有框架。主要區塊：

| 區塊 | 說明 |
|---|---|
| 登入 | PIN 輸入；鎖定時倒數 |
| 附近的裝置 | 自己的名稱（可改名）、其他線上裝置、即時連線指示燈 |
| 裝置間傳送 | 每次傳送一張卡片：狀態、進度條、檔案列表、按鈕 |
| 上傳區 | 拖放或選擇檔案（觸控裝置會隱藏拖放提示） |
| 上傳佇列 | 每個檔案的進度、速度、剩餘時間、暫停/繼續/取消 |
| 檔案列表 | 麵包屑導覽，路徑存在 URL hash（`#/資料夾/子資料夾`） |
| 對話框 | 「收到檔案」、「其他裝置連線」（QR Code） |

### 上傳引擎

- 同時處理 2 個檔案（`MAX_PARALLEL`），每個檔案同時傳 3 塊（`CHUNK_PARALLEL`）。
- 分塊失敗時以 1、2、4… 秒退避重試，最多 6 次。400、401、404、507 不重試。
- 一直失敗時暫停，15 秒後或瀏覽器恢復上線時自動繼續。
- 重新選擇同一個檔案（同資料夾、檔名、大小、修改時間）時，會接手舊的那一筆，伺服器只要求缺少的分塊。
- 裝置間傳送的檔案也走同一個引擎：佇列中的項目會帶 `transfer: {id, index}`，只有開始上傳時呼叫的 API 不同。

### 傳送卡片

- 進度更新很頻繁（最多每 300 ms），所以只有檔案的就緒/送達狀態改變時才重建檔案列和按鈕，避免使用者正要按「下載」時，按鈕剛好被替換掉。
- 有待處理的請求時，分頁標題會顯示 `(n) SimpleFTP`；Android 會短暫震動。
- 傳送端重新整理頁面後就拿不到原本選的 `File` 物件，卡片會提示無法繼續，並提供取消按鈕。

---

## 11. 電腦互連：自動尋找、命令列、防火牆

執行檔的第一個參數不是 `-` 開頭時，會當成客戶端指令（`cli.go`）；否則啟動主機。

```mermaid
sequenceDiagram
    participant C as simpleftp send
    participant G as 224.0.0.251:5353（群播）
    participant H as 主機
    C->>G: 從每張網卡送出 PTR _simpleftp._tcp.local.（共 3 次）
    G->>H: 查詢
    H-->>C: 直接回覆 PTR + SRV + TXT + A
    C->>H: GET /api/session（是否需要 PIN）
    C->>H: POST /api/auth → token
    C->>H: POST /api/uploads → 缺少的分塊
    par 同時 3 塊
        C->>H: PUT /chunks/{i} + X-Chunk-CRC32
    end
    C->>H: POST /complete
    C->>H: POST /api/logout
```

### 11.1 mDNS（internal/mdns）

| 記錄 | 內容 |
|---|---|
| PTR `_simpleftp._tcp.local.` | `<主機名稱>._simpleftp._tcp.local.` |
| SRV | 連接埠與 `simpleftp-<主機名稱>.local.` |
| TXT | `txtvers=1`、`version`、`tls=0/1`、`auth=0/1`（不含 PIN 或憑證指紋） |
| A | 查詢來源所在網路上的那個 IP |

- **客戶端用一般的連接埠發問**，主機就會直接回覆給它。客戶端不必占用 5353，Windows 防火牆預設也會放行這種回覆，所以不需要另外設定規則。
- 主機和系統的 mDNS 服務共用 5353。它只回應來自本機所在子網路的查詢。
- 每 5 秒檢查一次網路，有變動就重新開啟 socket、加入群播並公告。結束時送出 TTL 0，讓其他電腦立刻移除。
- `simpleftp-` 前綴避免和作業系統自己的 `<電腦名稱>.local` 衝突。
- 沒有實作同名衝突檢查（RFC 6762 第 8 節）；同一台電腦的多個主機以連接埠區分。

### 11.2 命令列客戶端（cli.go、internal/client）

- 只找到一台主機時直接使用；超過一台時列出並要求 `-host`，避免把 PIN 送給錯的主機。
- 上傳與網頁用同一套分塊 API：每塊失敗時以 1、2、4…（最多 15）秒退避重試，最多 6 次。中斷後再執行一次相同指令就會續傳。
- 上傳途中檔案被修改時會取消，避免主機收到新舊混合的內容。
- 下載先寫到暫存檔，完成後才改名；不會覆蓋已存在的檔案。
- **不使用** `HTTP_PROXY`：主機在區網內，公司的 proxy 連不到，也不該經手 PIN。
- HTTPS：先用系統的信任清單驗證，不信任時顯示指紋，要使用者比對後以 `-fingerprint` 指定才會連線。
- 來自網路的名稱與訊息顯示前會濾掉控制字元，避免操控終端機。

### 11.3 防火牆檢查（internal/firewall）

啟動時以 COM `INetFwPolicy2` 取得目前網路的類型（網域／私人／公用），再從登錄檔讀出和這個執行檔或連接埠有關的 TCP 輸入規則。封鎖規則優先於允許規則；沒有規則或被封鎖時印出設定位置。帶有其他條件（特定來源、介面、使用者等）的規則不列入判斷。程式**只讀取、不修改**防火牆；讀不到或不是 Windows 時不顯示任何訊息。

---

## 12. 測試

```powershell
go test ./...
```

| 套件 | 涵蓋 |
|---|---|
| `auth` | PIN 產生與格式、登入與工作階段、鎖定時間加倍、過期資料清理 |
| `storage` | 路徑穿越、符號連結逃逸、檔名清理、同名改名、失敗不留殘檔、分塊亂序與平行寫入、校驗、重新啟動後續傳、取消 |
| `client` | 對真正的伺服器程式測上傳、列表、下載，斷線重試與續傳、取消、憑證指紋、不使用 proxy |
| `mdns` | 查詢與回覆的封包內容、哪些查詢要回應、名稱清理（不開網路） |
| `firewall` | 規則解析與判斷 |
| `main` | 指令參數、網址解析、萬用字元、換網路偵測 |
| `hub` | 裝置名稱判斷、名稱清理、加入/改名/多分頁、慢客戶端被斷開、傳送完整流程與權限、逾時清除、數量上限 |
| `server` | 上傳下載、Range、中文檔名、未授權存取、CSRF、磁碟空間、分塊 API；用真正的 WebSocket 測裝置間傳送端到端、取消後刪檔、各種拒絕條件、`files_changed`、WebSocket 驗證與跨站拒絕 |

### 自動化（GitHub Actions）

| Workflow | 觸發 | 內容 |
|---|---|---|
| `ci.yml` | 推送到 `master`、Pull Request、被 `release.yml` 呼叫 | 在 Windows 與 Linux 跑測試（Linux 加上 `-race`）；`gofmt`、`go mod tidy -diff`、三種作業系統的 `go vet`；用 `build.ps1` 建置 6 個執行檔 |
| `release.yml` | 推送 `v*` 標籤 | 檢查標籤格式、commit 是否在 `master` 上 → 執行整套 `ci.yml` → 把同一次建置的執行檔與 `SHA256SUMS.txt` 發佈到 Releases |

- 版本號來自標籤（`v0.5.0` → `0.5.0`），建置時寫入執行檔。
- `CI passed` 這個工作彙總所有結果，分支保護只需要指定它一個。
- 權限預設唯讀，只有發佈的工作可以寫入 repo。
- 沒有在 macOS 上執行測試，只檢查 `go vet` 與能否編譯。

### 實機測試清單

- Windows Chrome / Edge、Android Chrome、iPhone Safari、iPad Safari
- 1 KB、100 MB、4 GB 檔案
- 傳到一半關掉 Wi-Fi 再打開，確認能續傳
- 中文、emoji、空白檔名
- 3 台裝置同時上傳
- 手機鎖螢幕一段時間後回到頁面，確認裝置清單和請求恢復正常
- 兩台電腦之間：`simpleftp discover` 找得到主機、`send` 傳到一半中斷後能續傳
- iPhone 收裝置間傳送的檔案，下載後確認顯示「✓ 已下載」

---

## 13. 已知限制與後續方向

- **傳送必須經過主機**：檔案會落在主機的磁碟上，所以受主機的剩餘空間限制；還不是真正的點對點（WebRTC）。
- **傳送狀態只在記憶體**：主機重新啟動後，進行中的裝置間傳送會失效（共享資料夾的分塊上傳不受影響）。
- **傳送端的頁面要一直開著**：瀏覽器無法在重新整理後取回使用者選過的檔案。
- **不支援上傳資料夾**：拖放資料夾時會略過並提示。
- **公共 Wi-Fi 的 AP 隔離**：裝置彼此連不到，這是網路本身的限制。
- **自動尋找只能在同一個子網路**：擋掉群播的網路要用 `-host` 指定網址。只支援 IPv4。
- **自動尋找不驗證主機身分**：同一網路上的人可以假冒主機名稱。在不信任的網路請用 `-tls` 並比對指紋。
- **命令列只能存取共享資料夾**：還不能直接傳給「附近的裝置」，也不能傳整個資料夾。
