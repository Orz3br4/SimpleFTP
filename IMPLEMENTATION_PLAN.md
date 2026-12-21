# 區域網路無線檔案傳輸系統：實作計畫

## 一、目標與範圍

**核心需求**
- 同一個 Wi-Fi 或區網內的裝置可以互傳檔案，雙向都行
- 支援 Windows、macOS、Linux、手機（iOS 和 Android）
- 不需要網際網路，也不需要雲端帳號

**建議做法：以瀏覽器為客戶端**
在電腦上跑一個小型 HTTP 伺服器，其他裝置用瀏覽器開網址，或掃 QR Code 連進來。手機不用裝 App，跨平台問題一次解決。這也是 LocalSend、Snapdrop 這類工具的基本思路。

**暫不做的項目（MVP 先不碰）**：跨網段傳輸、NAT 穿透、端對端加密、App 商店上架。

---

## 二、技術選型

| 層面 | 建議 | 理由 |
|---|---|---|
| 後端語言 | **Python 3.11+ 搭配 FastAPI + Uvicorn** | 開發快，原生支援串流上傳下載和 WebSocket |
| 替代方案 | Go | 想打包成單一 exe、免裝 Python 時再考慮 |
| 前端 | 原生 HTML、CSS、JS（不用框架） | 頁面簡單，不需要建置流程 |
| 即時通知 | WebSocket | 推送「有新檔案」、傳輸進度、上線裝置清單 |
| 裝置探索 | QR Code、mDNS（`zeroconf` 套件） | QR Code 給手機用，mDNS 給電腦互相找 |
| 打包 | PyInstaller | 產出 Windows 單一 exe |

---

## 三、系統架構

```
┌──────────────────────────────┐
│  主機（Windows PC）           │
│  ┌────────────────────────┐  │
│  │ FastAPI Server :8000   │  │
│  │  ├ REST API（上傳/下載） │  │
│  │  ├ WebSocket（事件推送） │  │
│  │  ├ 靜態網頁（Web UI）    │  │
│  │  └ mDNS 廣播            │  │
│  ├────────────────────────┤  │
│  │ 儲存區 ./shared/        │  │
│  │ 暫存區 ./shared/.tmp/   │  │
│  └────────────────────────┘  │
└──────────▲───────────────────┘
           │ HTTP / WS（區網）
   ┌───────┴────────┬─────────────┐
 手機瀏覽器       平板瀏覽器      另一台電腦
```

**兩種傳輸模式**
1. **共享資料夾模式**：主機開一個資料夾，大家都能上傳和下載。先做這個。
2. **點對點推送模式**：A 選擇「傳給 B」，B 收到通知後按接受才開始傳，由主機伺服器中繼。第二階段再做。

---

## 四、專案結構

```
SimpleFTP/
├─ app/
│  ├─ main.py            # 進入點：啟動 server、印出網址與 QR Code
│  ├─ config.py          # 連接埠、共享目錄、大小上限、PIN
│  ├─ api/
│  │  ├─ files.py        # 列表/上傳/下載/刪除
│  │  ├─ transfer.py     # 分塊上傳、續傳
│  │  └─ ws.py           # WebSocket 事件
│  ├─ core/
│  │  ├─ storage.py      # 安全路徑處理、寫檔、雜湊
│  │  ├─ auth.py         # PIN 配對與 token
│  │  ├─ devices.py      # 線上裝置管理
│  │  └─ discovery.py    # mDNS 廣播、取得本機 IP
│  └─ static/
│     ├─ index.html
│     ├─ app.js
│     └─ style.css
├─ shared/               # 預設共享目錄
├─ tests/
├─ requirements.txt
└─ README.md
```

---

## 五、API 設計

| 方法 | 路徑 | 說明 |
|---|---|---|
| `POST` | `/api/auth` | 送出 PIN，取得 session token |
| `GET` | `/api/files?path=` | 列出檔案（名稱、大小、修改時間） |
| `POST` | `/api/upload` | 一般上傳（multipart，用串流寫入） |
| `POST` | `/api/upload/init` | 大檔上傳初始化，回傳 `upload_id` |
| `PUT` | `/api/upload/{id}/chunk?index=` | 上傳單一分塊 |
| `GET` | `/api/upload/{id}/status` | 查詢已收到哪些分塊（續傳用） |
| `POST` | `/api/upload/{id}/complete` | 合併分塊並驗證 SHA-256 |
| `GET` | `/api/download/{path}` | 下載，支援 `Range` 標頭以便續傳 |
| `DELETE` | `/api/files/{path}` | 刪除（可設定為僅主機能刪） |
| `WS` | `/ws` | 事件：`file_added`、`progress`、`device_online`、`transfer_request` |

---

## 六、分階段實作

### 第 1 階段：MVP 共享資料夾（約 1–2 天）
1. 建立 FastAPI 專案，掛載靜態網頁
2. 實作 `GET /api/files`、`POST /api/upload`、`GET /api/download`
   - 上傳用 `UploadFile` 分段讀取寫入（每次 1 MB），避免整個檔案吃進記憶體
   - 下載用 `FileResponse`
3. **路徑安全**：所有路徑都要 `resolve()`，再確認仍在共享目錄底下，防止 `../` 目錄穿越
4. 啟動時自動找出本機區網 IP（用 UDP socket 連一下 `8.8.8.8` 取得本機位址，不會真的送出封包），在終端機印出網址和 QR Code（`qrcode` 套件）
5. Web UI：檔案列表、拖曳上傳、上傳進度條（用 `XMLHttpRequest.upload.onprogress`）

**完成標準**：手機掃碼後能上傳照片到電腦，也能從電腦下載檔案到手機。

### 第 2 階段：安全性（約 1 天）
1. 每次啟動隨機產生 6 位數 PIN，顯示在主機畫面上；客戶端輸入正確 PIN 才發 token（放在 cookie 或 header）
2. 驗證失敗做速率限制，例如連錯 5 次鎖 1 分鐘
3. 設定單檔大小上限，並檢查磁碟剩餘空間
4. 清理檔名：去掉非法字元；遇到同名檔案自動改名，例如 `photo (1).jpg`
5. 選用：用自簽憑證啟用 HTTPS。注意手機瀏覽器會跳警告，所以設成可選

### 第 3 階段：大檔與續傳（約 2 天）
1. 前端用 `File.slice()` 切成 8 MB 分塊，同時送 3 塊
2. 後端分塊存到 `.tmp/{upload_id}/`，全部到齊後合併並比對 SHA-256
3. 斷線重連時先查 `status`，只補傳缺少的分塊
4. 下載端支援 HTTP `Range`
5. 定期清除超過 24 小時沒動靜的暫存上傳

### 第 4 階段：即時互動與點對點推送（約 2 天）
1. WebSocket 連線時登記裝置名稱，例如「Oscar 的 iPhone」，可從 User-Agent 猜出預設名稱
2. 畫面顯示線上裝置清單
3. 推送流程：A 選擇 B → 送出 `transfer_request` → B 彈出接受/拒絕 → 接受後 A 上傳到主機暫存區 → 通知 B 下載 → 下載完成即刪除暫存
4. 有新檔案時廣播，所有人的列表自動更新

### 第 5 階段：探索與發佈（約 1–2 天）
1. 用 `zeroconf` 廣播 `_simpleftp._tcp.local.`，讓其他電腦上的客戶端或 CLI 自動找到主機
2. 選用 CLI 客戶端：`simpleftp send file.zip`、`simpleftp list`
3. 用 PyInstaller 打包成 `SimpleFTP.exe`
4. 首次啟動時提示 Windows 防火牆設定。程式不要自己改防火牆，交給使用者決定

---

## 七、要特別注意的地方

| 問題 | 對策 |
|---|---|
| Windows 防火牆擋掉連線 | 第一次執行時允許「私人網路」；README 附手動設定方式 |
| 電腦有多張網卡（VPN、Hyper-V、WSL） | 列出所有 IPv4 位址，讓使用者選，或優先選 `192.168.x.x` |
| 公共 Wi-Fi 開了 AP 隔離 | 裝置彼此連不到，偵測不到時在畫面提示 |
| 手機休眠導致傳輸中斷 | 靠第 3 階段的分塊續傳；前端可用 Wake Lock API |
| iOS Safari 下載行為特殊 | 加上 `Content-Disposition: attachment`，並實機測試 |
| 中文檔名亂碼 | 用 `filename*=UTF-8''...`（RFC 5987）編碼 |

---

## 八、測試計畫

- **單元測試**（pytest）：路徑穿越防護、檔名清理、分塊合併與雜湊驗證
- **API 測試**：用 FastAPI 的 `TestClient` 測上傳、下載、Range 請求、未授權存取
- **實機測試清單**：
  - Windows Chrome、Android Chrome、iPhone Safari
  - 1 KB、100 MB、4 GB 檔案
  - 傳到一半關掉 Wi-Fi 再打開，確認能續傳
  - 中文、emoji、空白檔名
  - 3 台裝置同時上傳

---

## 九、時程總覽

| 階段 | 內容 | 預估 |
|---|---|---|
| 1 | MVP 共享資料夾與 QR Code | 1–2 天 |
| 2 | PIN 驗證與安全強化 | 1 天 |
| 3 | 分塊上傳與續傳 | 2 天 |
| 4 | WebSocket 與點對點推送 | 2 天 |
| 5 | mDNS、CLI、打包 | 1–2 天 |

**合計約 7–9 個工作天**；只做第 1、2 階段的話，2–3 天就能用。

---

如果你同意這個方向（Python + FastAPI + 瀏覽器客戶端），我可以直接在 `C:\Tools\SimpleFTP` 建好專案骨架，並完成第 1 階段的 MVP。要打包成免安裝的單一 exe 的話，我會改用 Go 實作。你要用 Python 還是 Go？