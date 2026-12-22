---
language: zh-TW
---

# mcp-quality-eval：後端設計

實作 `REQ-01` 到 `REQ-06`。沒有對外 API（`api.yml` 不適用），沒有資料表（Table schema 不適用），沒有前端（`design-fe.md` 不適用）。

## 套件與檔案

| 位置 | 內容 | 對應 |
|---|---|---|
| `internal/evalfile/`（新） | 兩個 eval 共用的檔案工具：附加一行 JSON、逐行讀 JSON、限量讀檔、寫報告與 `.incomplete.md` | `REQ-05`、`REQ-06` |
| `internal/toolselecteval/` | 改用 `evalfile`；`ParseOptions` 加 `-quality`，放寬 `-interval` | `REQ-01` |
| `internal/qualityeval/options.go`（新） | `ParseOptions`：呼叫既有的解析（它回傳的 `Options` 新增 `Quality`、`Modes`、`ModesSet`、`ReportSet` 欄位；`-quality` 與 `-tools`、`-retrieval` 互斥的檢查也在那裡），再檢查 `-modes` 與 `-report` | `REQ-01` |
| `internal/qualityeval/cases.go`（新） | `LoadCases`：讀題庫與 diff 檔，檢查 `REQ-04` 的規則 | `REQ-04` |
| `internal/qualityeval/difffile.go`（新） | 把 unified diff 檔拆成每個檔案的改動與新檔行範圍 | `REQ-02`、`REQ-04` |
| `internal/qualityeval/review.go`（新） | 組出行程內的 MCP server、由題庫提供資料的 GitLab client、包住 provider 的計數與間隔 | `REQ-02` |
| `internal/qualityeval/run.go`（新） | `Run`：分輪、沿用、停止規則、每個次都有結果 | `REQ-05` |
| `internal/qualityeval/state.go`（新） | 識別鍵、輸入雜湊、狀態行的格式 | `REQ-05` |
| `internal/qualityeval/score.go`（新） | 比對與計分 | `REQ-03` |
| `internal/qualityeval/report.go`（新） | 報告內容與訊號 | `REQ-06` |
| `cmd/mrinspect/evalquality.go`（新） | 接線：讀設定、建 provider、呼叫 `Run`、寫報告、exit code | `REQ-01` |
| `eval/quality-cases.yaml`、`eval/quality-cases/`（新） | 12 題與說明檔 | `REQ-04` |

`qualityeval` 不引用 `cmd/mrinspect`，不呼叫 `mcpserver.LoadConfig`，不註冊任何檢索來源。

## 共用工具要搬的函式

從 `internal/toolselecteval` 搬到 `internal/evalfile`，`toolselecteval` 改成呼叫它們，自己的對外行為不變：

| 現在的位置 | 搬過去之後 |
|---|---|
| `state.go` 的 `appendRecord`、`newlinePrefix` | `AppendJSONLine(path string, v any) error` |
| `state.go` 的 `loadState` 裡逐行讀的迴圈 | `ReadJSONLines(path string, fn func(n int, line []byte)) error`：`n` 是行號；檔案不存在時不算錯誤、不呼叫 `fn`；其他開檔與讀取的錯誤回傳給呼叫端 |
| `report.go` 的 `ReportFilePath`、`incompletePath`、`WriteReport`、`writeAtomic` | 同名搬移 |
| `prompts.go` 的 `readBounded`（目前上限寫死） | `ReadBounded(path string, limit int64) ([]byte, error)`，上限改由呼叫端給 |

`toolselecteval.loadState` 繼續把讀取錯誤當成空狀態並寫 Warn。`qualityeval` 收到錯誤就不執行。執行迴圈（`run.go`）與各自的報告內容不搬。

## 一次審查怎麼組

```mermaid
sequenceDiagram
  participant R as qualityeval.Run
  participant S as 行程內 MCP server
  participant G as 題庫 GitLab client
  participant W as provider 包裝
  participant P as AI provider
  R->>S: review_mr 專案 MR 編號 模式
  S->>G: 取 MR 與改動
  G-->>S: 標題 說明 改動
  S->>W: 產生審查
  W->>W: 等到距上一個請求滿間隔
  W->>P: 請求
  P-->>W: 回應或錯誤
  W-->>S: 回應或錯誤
  S-->>R: findings 與審查內容
  R->>R: 依請求數與成敗判定完成
```

- **server。** 用 `mcpserver.New` 與 `mcpserver.Deps` 直接組，做法比照 `internal/mcpserver/tooldefs.go` 的行程內傳輸。`Deps.GitLabFor` 回傳題庫 client；`Deps.ProviderFor` 回傳 provider 包裝；`Deps.MCP.ProjectID` 與允許清單都只有那一個固定的專案；`Deps.MCP.BotUserIDs` 給一個固定的正整數（`mcpserver.New` 不接受空的）；`Deps.ReviewTimeout` 是 600 秒加上間隔乘以應有的請求數。
- **設定。** 從現有設定複製一份再改：兩種重試次數設成 1、關掉 SDK 重試、lane 並行數設成 1、關掉檢索的 embedding、不寫對話紀錄。`mcpserver` 自己已經關掉 enrichment、對話紀錄與 metrics。
- **multi。** `Deps.MultiLane` 給一個資源清單是空的、沒有檢索器也沒有全文載入器的路徑。
- **題庫 GitLab client。** 實作 `interfaces.IGitLabClient` 的每一個方法：`GetMergeRequest` 與 `GetMRChanges` 回題庫的資料，其餘一律回錯誤（不內嵌空的介面，避免被呼叫時 panic）。MR 的編號、作者、分支、commit 編號是套件裡的常數。
- **provider 包裝。** 記錄這一次審查送了幾個請求、有幾個失敗；送出前等到距離上一個請求滿 `-interval`。時鐘與等待函式可替換，測試用假的。
- **應有的請求數。** `single` 1、`reflect` 2、`multi` 先載入專案設定取得系統目錄，再用審查同一個載入函式（`internal/lane` 的 `LoadWithProjectsDir`，含系統覆寫）算出啟用的 lane 數；任何一步失敗或沒有啟用的 lane 記為 0。
- **完成的判定。** 依 `REQ-02`。兩種略過標記取 `internal/reviewer/footer.go` 產生的那兩行開頭；退回單一審查的標記取 `internal/reviewer/multilane.go` 產生的那一行。標記的文字放在 `qualityeval` 的常數，並有一個測試直接呼叫審查流程產生這些文字來確認常數沒有過期。

## diff 檔與改動

`difffile.go` 把題庫的 unified diff 拆成每個檔案一筆：舊路徑、新路徑、是不是新增或刪除、hunk 內容、每個 hunk 的新檔行範圍。同一份結果用在三處：載入時的檢查（`REQ-04`）、題庫 GitLab client 回傳的改動、以及用 `diff.ConvertChangesToDiff` 轉回文字後交給 `validator.New(cfg)` 建出的檢查器的 `ValidateDiff` 做與正式審查相同的檢查。

## 狀態行

```json
{"provider":"gemini","model":"m","mode":"single","input":"<sha256>","run":1,"case":"planted-nil-check","findings":[{"file":"testdata/quality-fixture/a.go","line":12,"end_line":14,"severity":"high"}],"structured":true,"time":"2026-12-22T10:00:00Z"}
```

`findings` 一律是陣列。`line` 與 `end_line` 可以是 `null`。

## 設計原則檢查

- **單一職責。** 載入、審查、執行、計分、報告各一個檔案；計分與報告不碰檔案系統以外的東西。
- **相依反轉。** `Run` 透過 `Deps` 收審查函式、時鐘、等待、狀態檔路徑，測試全部用假的。
- **不重複。** 檔案層的工具只有 `evalfile` 一份。兩個 eval 的執行迴圈鍵與紀錄不同，各自保留。
- **設計模式。** provider 包裝是裝飾者，理由是要在不改正式程式的前提下數請求與插入等待。沒有其他模式。

## Requirements Checklist

- [ ] `REQ-01` 旗標與啟動
- [ ] `REQ-02` 經 `review_mr` 審查、完成的判定
- [ ] `REQ-03` 計分
- [ ] `REQ-04` 題庫與隨 repo 的 12 題
- [ ] `REQ-05` 存檔與接著跑
- [ ] `REQ-06` 報告與訊號
- [ ] `mcp-tool-eval` 的行為與既有測試不變
