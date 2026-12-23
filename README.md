# SimpleFTP

在同一個區域網路（Wi-Fi）內傳檔案的小工具。電腦執行 SimpleFTP 後，手機、平板或其他電腦用瀏覽器開啟顯示的網址（或掃 QR Code），就能上傳和下載檔案，不需要安裝任何 App。

## 使用方式

1. 從 [Releases 頁面](https://github.com/Orz3br4/SimpleFTP/releases/latest) 下載對應平台的執行檔：

   | 平台 | x64 | arm64 |
   |---|---|---|
   | Windows | `simpleftp-windows-amd64.exe` | `simpleftp-windows-arm64.exe` |
   | Linux | `simpleftp-linux-amd64` | `simpleftp-linux-arm64` |
   | macOS | `simpleftp-darwin-amd64`（Intel） | `simpleftp-darwin-arm64`（Apple Silicon） |

   - Linux / macOS 下載後要先加上執行權限：`chmod +x simpleftp-*`。
   - 執行檔沒有數位簽章，Windows 或 macOS 第一次執行時可能會跳出警告。可以用同一頁的 `SHA256SUMS.txt` 確認檔案完整。

2. 執行後終端機會顯示網址、**PIN 碼**與 QR Code，例如 `http://192.168.1.10:8000`。
3. 其他裝置連上**同一個 Wi-Fi**：
   - 手機用相機掃 QR Code，會直接登入，不用輸入 PIN；
   - 或用瀏覽器開啟網址，再輸入電腦畫面上的 PIN 碼。

檔案存放在目前目錄下的 `shared/` 資料夾。

### 大檔案與斷點續傳

網頁會把檔案切成 8 MB 的分塊，一次平行傳 3 塊，每塊都附 CRC-32 由伺服器檢查。

- **暫停／繼續**：上傳佇列裡每個檔案都有「暫停」按鈕。
- **網路中斷**：失敗的分塊會自動重試；一直失敗時會先暫停，網路恢復或 15 秒後自動繼續。
- **重新整理頁面或換分頁後**：再選一次同一個檔案（同名、同大小、同修改時間），只會傳還沒收到的部分。
- **主機重新啟動後**：上傳進度會保存在暫存區，重新登入後再選一次檔案即可續傳。
- 超過 24 小時沒有動靜的未完成上傳會被自動清除。

### 裝置間直接傳送

網頁上方的「附近的裝置」會即時列出其他開著這個網頁的裝置（手機、平板、電腦都算）。

1. 在要傳的裝置上按對方的「傳送檔案」選檔案（電腦也可以把檔案直接拖到對方的名稱上）。
2. 對方的畫面會跳出「收到檔案」，按**接受**後才開始傳。
3. 檔案經由主機中轉：傳送端上傳到主機的暫存區（一樣是分塊、可續傳），對方就能按「下載」。
4. 對方下載完成後，主機會刪除暫存檔。檔案**不會**出現在共享資料夾裡。

- 裝置名稱會依瀏覽器自動判斷（例如「iPhone」「Windows 電腦（Chrome）」），按「改名」可以自訂，例如「Oscar 的 iPhone」。
- 同一個瀏覽器的多個分頁算同一台裝置；重新整理頁面不會變成新裝置。
- 沒人回應的請求 30 分鐘後失效；傳到主機卻一直沒被下載的檔案保留 24 小時。主機重新啟動後，進行中的裝置間傳送都會取消。
- 傳送中請保持傳送端的頁面開著：重新整理頁面後，瀏覽器就拿不到原本選的檔案了。
- 有人上傳檔案到共享資料夾時，所有人的檔案列表都會自動更新。

### 從另一台電腦用指令傳檔

電腦之間也可以不開瀏覽器，用同一個執行檔傳檔。它會自動找到同一個網路上的主機：

```powershell
.\simpleftp-windows-amd64.exe discover                      # 找出主機
.\simpleftp-windows-amd64.exe list                          # 列出檔案
.\simpleftp-windows-amd64.exe send report.zip *.jpg         # 傳到主機
.\simpleftp-windows-amd64.exe get report.zip -o D:\Downloads # 從主機下載
```

- 第一次連線會詢問主機畫面上的 PIN，也可以用 `-pin` 或環境變數 `SIMPLEFTP_PIN` 指定。
- 傳到一半中斷時，再執行一次相同的 `send` 指令就會續傳。
- `send -to 資料夾` 可以放到共享資料夾裡已存在的子資料夾。`get` 不會覆蓋電腦上已有的檔案。
- 找到不只一台主機，或網路擋掉自動尋找時，用 `-host` 指定主機的名稱或網址，例如 `-host 192.168.1.10:8000`。
- 主機使用 `-tls` 自簽憑證時，會先顯示指紋；和主機畫面比對相同後，加上 `-fingerprint` 再執行。

### 參數

| 參數 | 預設 | 說明 |
|---|---|---|
| `-port` | `8000` | 監聽的連接埠 |
| `-dir` | `shared` | 共享資料夾路徑 |
| `-bind` | （全部） | 只在指定 IP 監聽，例如 `127.0.0.1` |
| `-max-size` | `0` | 單一檔案上限（MB），0 為不限制 |
| `-min-free` | `256` | 上傳後磁碟至少保留的空間（MB），不足時拒絕上傳 |
| `-pin` | （隨機） | 固定 PIN 碼（4–12 位數字）；預設每次啟動隨機產生 6 位數 |
| `-no-auth` | | 關閉 PIN 驗證（不建議） |
| `-tls` | | 啟用 HTTPS，自動產生自簽憑證 |
| `-cert` / `-key` | | 使用自備的憑證與私鑰（PEM），會自動啟用 HTTPS |
| `-no-qr` | | 不在終端機顯示 QR Code |
| `-name` | （電腦名稱） | 自動尋找時顯示的主機名稱 |
| `-no-mdns` | | 不讓 `discover` 自動找到這台主機 |
| `-version` | | 顯示版本 |

```powershell
.\simpleftp-windows-amd64.exe -dir D:\Share -port 9000 -max-size 4096
```

## 常見問題

- **手機連不上**：第一次執行時 Windows 防火牆會詢問，請允許。防火牆沒有放行時，SimpleFTP 啟動時會在終端機提醒，但不會自己修改設定。若當時按了取消，到「Windows 安全性 → 防火牆與網路保護 → 允許應用程式通過防火牆」中加入。放行的網路類型（私人／公用）要和目前 Wi-Fi 的設定檔相同，否則仍會被擋下。
- **顯示多個網址**：電腦有多張網卡（VPN、WSL、Hyper-V）時會全部列出，並標示是 Wi-Fi、有線網路還是虛擬網卡。箭頭標示的網址會用在 QR Code，優先選 Wi-Fi，因為手機只能連 Wi-Fi；網頁上的「其他裝置連線」可切換。
- **執行中換了 Wi-Fi 或熱點**：不用重新啟動，幾秒後終端機會印出新的網址和 QR Code；網頁上則重新開啟「其他裝置連線」即可。
- **公共或公司 Wi-Fi 連不到**：這類網路可能會隔離裝置（AP isolation），或只限制手機，這種情況無法互傳。可以改用手機熱點：讓電腦連上手機的熱點，再掃新的 QR Code。
- **瀏覽器顯示「憑證不受信任」**（使用 `-tls` 時）：這是自簽憑證的正常現象。先確認瀏覽器顯示的 SHA-256 指紋和終端機印出的一致，再選擇「繼續前往」。憑證存在 `%AppData%\SimpleFTP\tls`（macOS／Linux 為使用者設定資料夾），重新啟動會沿用；電腦的 IP 改變時會自動重新產生。

## 安全性

- **PIN 配對**：每次啟動隨機產生 6 位數 PIN。輸入正確後，瀏覽器會取得 24 小時有效的登入工作階段，存在 HttpOnly、SameSite=Strict 的 cookie 裡。重新啟動伺服器後，所有裝置都要重新登入。
- **QR Code 內含 PIN**：PIN 放在網址的 `#pin=` 片段，瀏覽器不會把這段送給伺服器，網頁載入後也會立刻從網址列清除。能看到主機螢幕的人就能連線，請只讓信任的人掃描。
- **防暴力破解**：同一個 IP 連續輸錯 5 次會被鎖定 1 分鐘，之後每次再被鎖定，時間加倍，最長 15 分鐘。
- **跨站請求防護**：拒絕來自其他網站的 POST 請求（CSRF）。
- **磁碟空間**：上傳前先檢查剩餘空間，不足時直接拒絕，不會把磁碟寫滿。
- **HTTPS 為選用**：在家用 Wi-Fi 上，PIN 驗證通常就夠了。如果網路上有不信任的裝置，可以加上 `-tls` 加密傳輸內容。

## 開發

架構圖、通訊協定與各模組的技術細節請看 [ARCHITECTURE.md](ARCHITECTURE.md)。

需要 Go 1.25 以上（使用 `os.Root` 防止路徑逃逸）。

```powershell
go test ./...
go run . -bind 127.0.0.1
.\build.ps1 -Version 0.1.0          # 建置全部平台 × amd64/arm64 到 dist/
.\build.ps1 -OS windows             # 只建置 Windows
```

### 發佈新版本

推送到 `master` 或開 Pull Request 時，GitHub Actions 會自動測試並建置所有平台。要發佈新版本，在 `master` 上建立版本標籤並推送：

```powershell
git tag v0.6.0
git push origin v0.6.0
```

測試通過後，執行檔會自動出現在 Releases 頁面。帶有後綴的標籤（例如 `v0.6.0-rc.1`）會標示為預覽版。

### 專案結構

```
main.go                   進入點：參數、網址偵測、QR Code、啟動伺服器
cli.go                    命令列客戶端：discover、list、send、get
internal/client/          連到主機的 API 客戶端：分塊上傳、續傳、下載
internal/mdns/            在區域網路自動尋找主機
internal/firewall/        檢查 Windows 防火牆是否放行（只讀取）
internal/server/          HTTP API（列表、上傳、下載、QR Code）、WebSocket、裝置間傳送 API
internal/storage/         共享資料夾的安全存取、檔名清理、同名改名、分塊上傳與續傳狀態、傳送暫存區
internal/hub/             線上裝置、即時事件推送、裝置間傳送的狀態
internal/auth/            PIN 驗證、工作階段、登入鎖定
internal/tlsutil/         自簽憑證的產生與重複使用
internal/netutil/         偵測區網 IP
web/static/               網頁介面（編譯時嵌入執行檔）
build.ps1                 交叉編譯腳本
.github/workflows/        自動測試（ci.yml）與發佈（release.yml）
```

### API

除了 `/api/session`、`/api/auth`、`/api/logout`，其他 API 都需要登入：瀏覽器用 cookie，腳本可以用 `Authorization: Bearer <token>`。

| 方法 | 路徑 | 說明 |
|---|---|---|
| `GET` | `/api/session` | 是否需要登入、是否已登入（不需登入） |
| `POST` | `/api/auth` | `{"pin":"123456"}` 換取工作階段（cookie，也會回傳 token） |
| `POST` | `/api/logout` | 登出 |
| `GET` | `/api/info` | 版本、連線網址、大小上限、剩餘空間 |
| `GET` | `/api/files?path=` | 列出資料夾內容 |
| `POST` | `/api/upload?path=` | multipart 一次上傳（適合 curl 等簡單用途） |
| `POST` | `/api/uploads` | `{"path","name","size","lastModified"}` 開始或接續分塊上傳，回傳 `id`、`chunkSize`、`missing` |
| `GET` | `/api/uploads/{id}` | 查詢還缺哪些分塊 |
| `PUT` | `/api/uploads/{id}/chunks/{index}` | 上傳一個分塊（原始位元組；可附 `X-Chunk-CRC32` 十六進位） |
| `POST` | `/api/uploads/{id}/complete` | 全部到齊後完成；缺分塊時回 409 與 `missing` |
| `DELETE` | `/api/uploads/{id}` | 取消並刪除暫存資料 |
| `GET` | `/api/download/{path}` | 下載，支援 `Range` 續傳 |
| `GET` | `/api/qr.png?url=` | 指定連線網址的 QR Code（只接受主機自己的網址） |
| `WS` | `/api/ws` | 即時連線：先送 `{"type":"hello","key","name"}`，之後收到 `welcome`、`devices`、`files_changed`、`transfer`、`you` 事件；可送 `rename`、`ping` |
| `POST` | `/api/transfers` | `{"to","files":[{"name","size"}]}` 向另一台裝置提出傳送請求 |
| `POST` | `/api/transfers/{id}/accept` · `/decline` | 接收端接受／拒絕 |
| `POST` | `/api/transfers/{id}/cancel` | 任一端取消 |
| `POST` | `/api/transfers/{id}/files/{i}/upload` | 傳送端開始（或接續）上傳第 i 個檔案，之後同樣用 `/api/uploads/{id}/...` 傳分塊 |
| `GET` | `/api/transfers/{id}/files/{i}?t=` | 接收端下載（`t` 是只發給接收端的權杖），完整下載後主機刪除暫存檔 |

裝置間傳送的 API 用 `X-Device-Key` 標頭表明是哪台裝置（與 `/api/ws` 的 `hello` 送出的金鑰相同）。
