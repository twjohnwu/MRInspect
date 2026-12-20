---
language: zh-TW
---

# design-be — mcp-server

Implements `REQ-01`–`REQ-08`（spec.md，fingerprint `307f824dcbadaa45…`）。純 backend/CLI：design-fe.md 與 api.yml 均 N/A（MCP 工具的 schema 由 Go struct 產生，不另寫 OpenAPI）。

## 模組配置

| 位置 | 內容 | 對應 REQ |
|---|---|---|
| `go.mod` [MODIFY] | 加 `github.com/modelcontextprotocol/go-sdk` v1.9.1 | REQ-01 |
| `internal/gitlab/client.go` [MODIFY] | 匯出型別 `StatusError`（匯出欄位 `Status int`，另有未匯出欄位保存既有的錯誤字串），`Error()` 回傳既有字串；`getJSON`（:199）、`ListNotes`（:129）、`writeJSON`（:231）與重試用盡（`doWithRetry` :259）四處改回傳它。匯出型別 `RequestError{Err error}`（`Error()` 回傳 `Err` 的字串，有 `Unwrap`）：沒有收到 HTTP 回應、回應內容無法解析，或列 note 超過頁數上限（:170）時回傳它。新增 `ListNotesBounded(ctx, projectID, mrIID, maxBytes)` 與 sentinel `ErrNotesTooLarge`；`ListNotesBounded` 的失敗同樣帶 `StatusError` 或 `RequestError` | REQ-08、REQ-05 |
| `internal/interfaces/interfaces.go` [MODIFY] | `IGitLabClient` 加 `ListNotesBounded` | REQ-05 |
| `internal/testfake/gitlab_client.go` [MODIFY] | `ListNotesBounded`（共用既有的 ListNotes 佇列，另可設定「超過上限」）；`CurrentUser` 的回傳值與錯誤可設定；預設行為不變 | REQ-01、REQ-05 |
| `internal/diffbudget/diffbudget.go` [MODIFY] | `Reduce`（:77）在 :175 回傳的「放不進預算」錯誤改為包住匯出的 sentinel `ErrCannotFit`，訊息文字不變 | REQ-03 |
| `internal/reviewer/nopost.go` [NEW] | `ReviewOutcome`、`ReviewError`、`(*MRInspectReviewer).ReviewWithoutPosting(ctx, mode)` | REQ-03 |
| `internal/reviewer/reviewer.go` [MODIFY] | `postReviewWithFindings`（:666）裡組出清理後內容的那一行抽成未匯出的 `sanitizedContent(content, footer string) string`，`Run` 與 `ReviewWithoutPosting` 共用；`Run` 的輸出不變。「所有嘗試都失敗」的錯誤（`generateReviewWithFindings` :487 內，:565）改為同時包住匯出的 sentinel `ErrGenerateFailed`，訊息文字不變 | REQ-03 |
| `internal/reviewer/findings_block.go` [MODIFY] | 把既有的未匯出項目改為匯出，內容不變：`blockFinding` → `BlockFinding`、`blockPayload` → `BlockPayload`、行長度上限常數 → `FindingsBlockLineLimit`、區塊開頭與結尾常數 → `FindingsBlockOpen`、`FindingsBlockClose`、`encodeFindingsBlock` → `EncodeFindingsBlock`。新增 `BlockFindings(res FindingsResult) []BlockFinding`（由 `EncodeFindingsBlock` 內既有的轉換抽出） | REQ-03、REQ-05 |
| `internal/mcpserver/items.go` [NEW] | `toItems([]reviewer.BlockFinding) []reviewer.BlockFinding`：對每個字串欄位與 `ReportedBy` 的每個元素套用 `stripControl`；`stripControl(s string) string` 去掉 `\n`、`\t` 以外的控制字元。`review_mr` 與 `list_findings` 的 `items` 都經過它 | REQ-03、REQ-05 |
| `internal/mcpserver/config.go` [NEW] | `Config`；`Config{ProjectID string; RAGRef string; AllowedProjects []string; BotUserIDs []int}`；`LoadConfig(lookupEnv func(string) (string, bool), lookupTokenUser func() (int, error)) (Config, []string, error)`，第二個回傳值是啟動 Warn。環境變數用 `os.LookupEnv` 形式的函式讀，因為 spec 區分「沒設定」與「設為空字串」；`RegisterRAGSources(cfg Config, register func(projectID, ref string))`，有啟動專案時呼叫 `register` 一次 | REQ-01、REQ-07 |
| `internal/mcpserver/errors.go` [NEW] | 錯誤碼常數、`toolError(code, msg)`、`classify(ctx, err) string` | REQ-03 |
| `internal/mcpserver/store.go` [NEW] | 容量 32 的先進先出儲存；`Put`、`Get`、`Len`；review id 由 `crypto/rand` 16 位元組轉十六進位 | REQ-04 |
| `internal/mcpserver/block.go` [NEW] | `decodeFindingsBlock(body string) (payload reviewer.BlockPayload, reason string)`；純函式。它自己做 spec 的五步檢查（找區塊行、`reviewer.FindingsBlockLineLimit`、版本、base64、JSON 與最低結構）；`reason` 為空字串代表成功，`payload.Partial` 與 `payload.Findings` 可用 | REQ-05 |
| `internal/mcpserver/server.go` [NEW] | `Deps`、`New(deps) (*Server, error)`、三個工具的註冊：輸入 struct（必填欄位不加 `omitempty`）、description 與 annotation 逐項照 spec REQ-02（description 含英文字 `untrusted`；`review_mr` 的 description 說明它會呼叫 AI provider、會產生費用）。`(*Server).Run(ctx, transport)` 是 `cmd/mrinspect` 啟動 stdio 的入口。允許清單的檢查是 `(*Server).checkAllowed(projectID string)`：每個處理函式在自己的輸入檢查通過之後立刻呼叫它，不是包在處理函式外面 | REQ-02、REQ-07 |
| `internal/mcpserver/review.go` [NEW] | `review_mr` 的處理函式、排隊、逾時 | REQ-03 |
| `internal/mcpserver/findings.go` [NEW] | `list_findings` 的處理函式、審查 note 的挑選、篩選 | REQ-05 |
| `internal/mcpserver/history.go` [NEW] | `review_history` 的處理函式 | REQ-06 |
| `internal/mcpserver/wire.go` [NEW] | `forceMCPSettings(cfg config.Config, mode string) config.Config`：回傳套用下表的設定副本；`newCallReviewer`：先呼叫 `forceMCPSettings`，再以一次呼叫的 logger、GitLab client、provider 建立 reviewer | REQ-01、REQ-03 |
| `internal/ragcmd/index.go` [MODIFY] | `PathMCP`；`Dispatch`（:32）加 `mcp` | REQ-01 |
| `cmd/mrinspect/main.go` [MODIFY] | `mcp` 分支：載入設定、組 `Deps`、以 stdio 執行 | REQ-01 |

## Table schema

N/A。本 change 不新增任何持久化資料；審查結果只在記憶體。

## 主要型別

```go
// internal/reviewer/nopost.go
type ReviewStage string // "mr" | "diff" | "generate"
type ReviewError struct { Stage ReviewStage; Err error } // Unwrap 回 Err
type ReviewOutcome struct {
    ReviewText string         // sanitizedContent(content, footer)
    Findings   FindingsResult
    HeadSHA    string         // GetMergeRequest 回傳的 mr.SHA
}

// internal/mcpserver/server.go
type Deps struct {
    Cfg            config.Config            // 原樣傳入；每次呼叫由 forceMCPSettings 套用下表
    MCP            Config
    GitLabFor      func(config.Config, *logger.Logger) interfaces.IGitLabClient
    ProviderFor    func(config.Config, *logger.Logger) (ai.Provider, error)
    RAGPath        reviewer.RAGReviewPath        // 沒有啟動專案時為 nil
    MultiLane      *reviewer.MultiLaneReviewPath // 沒有啟動專案時為 nil
    LogWriter      io.Writer                // 正式環境是 os.Stderr
    ReviewTimeout  time.Duration            // 正式環境固定 600 秒
    NoteByteLimit  int64                    // 正式環境固定 64 MiB
}
```

`reviewer.MultiLaneReviewPath` 是既有的 struct（reviewer.go:70-77）；`cmd/mrinspect` 以和 CI 相同的方式組出它（main.go:175-220）。RAG 的註冊不放在 `Deps`：`cmd/mrinspect` 在建立 server 之前呼叫 `mcpserver.RegisterRAGSources(cfg, rag 的註冊函式)`。

## `ReviewWithoutPosting` 的步驟

1. `fetchMRDetails`（reviewer.go:331）。失敗 → `ReviewError{Stage: "mr"}`。
2. `fetchDiff`（:345，內含 `reduceAndValidate` :394）。失敗 → `ReviewError{Stage: "diff"}`。
3. `generateReviewForExplicitModeWithStatus(mode)`（:290）。失敗 → `ReviewError{Stage: "generate"}`。
4. 與 `Run` 相同的 footer 彙整（:252-255）。
5. `sanitizedContent(content, footer)`，回傳 `ReviewOutcome`。

不呼叫：`validateSystem`、`planIncremental`、`postReviewWithFindings`、`postIncrementalNote`、`postErrorComment`、`SaveMetrics`。

## 每次 `review_mr` 的設定

`forceMCPSettings` 在每次呼叫時把下列欄位固定下來，讓 provider 與 reviewer 內部讀設定的地方都得到 MCP 的行為。放在 `mcpserver` 而不是 `cmd/mrinspect`，是因為 S-02 與 S-10 的測試在 `mcpserver` 層設定這些環境值：

| 欄位 | 值 | 原因 |
|---|---|---|
| `ReviewMode` | 工具的 `mode` | `fetchDiff` 依它決定 `GetMRChanges` 失敗是否致命（reviewer.go:362）；不跟著 `MRI_REVIEW_MODE` |
| `SelfReflection` | false | 模式只由工具的 `mode` 決定；multi 降級為 single 時也不做 reflection（multilane.go:100） |
| `Incremental.Enabled` | false | 不做增量 |
| `Enrichment.Enabled` | false | 不用 enrichment |
| `ReviewDumpEnabled` | false | 不 dump |
| `API.AILogDir` | 空字串 | 不寫 AI 對話紀錄檔（config.go:42；provider 經 `ai.NewProvider(cfg, log)` 取得設定，retry.go:65、:92 讀它） |
| `MetricsFile` | 空字串 | 不寫 metrics 檔 |

`newCallReviewer` 用一個包住既有 validator 的型別：`GetProjectID`、`GetMRIID` 回傳工具的輸入，`GetSourceBranch`、`GetTargetBranch` 回空字串，其餘方法照轉。diff 一律用 `diff.NewAPIDiffFetcher`（internal/diff/api.go:22）；它不使用分支名稱（api.go:38），所以空字串沒有影響。不使用讀本機 git 的 fetcher。被審專案等於啟動專案時才呼叫 `SetRAGReviewPath` 與 `SetMultiLaneReviewPath`。`GitLabFor` 與 `ProviderFor` 收到的是 `forceMCPSettings` 的結果，不是原始設定；project loader、prompt composer 與 error handler 也由 `newCallReviewer` 以同一份設定建立，建構方式與 `cmd/mrinspect` 的 review 分支相同（main.go:150-240）。

## 錯誤分類（`classify`）

由上而下，第一個符合的決定錯誤碼：

1. 呼叫的 context 已取消 → `cancelled`；已逾時 → `timeout`。這一步在審查返回之後檢查，所以審查內部成功時也適用。
2. `errors.As` 取得 `gitlab.StatusError`：404 → `not_found`；401、403 → `forbidden`；其他 → `gitlab_error`。
3. `errors.As` 取得 `gitlab.RequestError`，或 `errors.Is(err, gitlab.ErrNotesTooLarge)` → `gitlab_error`。
4. `errors.As` 取得 `*validator.ValidationError`（validator.go:13-18），依 `Code`：`INVALID_MR` → `invalid_mr`；`EMPTY_DIFF`、`DIFF_TOO_LARGE`、`TOO_MANY_FILES`、`NO_SUPPORTED_FILES` → `diff_rejected`；其他 code 不在這一步處理。
5. `errors.Is(err, diffbudget.ErrCannotFit)` → `diff_rejected`。
6. `errors.Is(err, reviewer.ErrGenerateFailed)` → `review_failed`。這個 sentinel 只包在 single 與 reflect 的「所有嘗試都失敗」（reviewer.go:565）；provider 失敗與審查內容重試後仍未通過驗證都走到這裡。multi 模式所有 lane 都失敗時不回傳錯誤，而是回 findings 不可用（multilane.go:78-80），所以 multi 不需要包。
7. 其他 → `internal_error`（例如 diff 轉換失敗、prompt 組裝失敗、lane 設定載入失敗、fan-out 前置檢查失敗）。

從 GitLab client 到 `ReviewWithoutPosting` 的每一層都用 `%w` 包錯誤（client.go:66、:77；reviewer.go:335-420；diff/api.go:41），所以第 2、3、4、5 步的比對不需要改動既有的包法。

`list_findings` 與 `review_history` 呼叫 `ListNotesBounded` 失敗時用 `errors.go` 的 `classifyNotes(ctx, err)`：走第 1、2 步，其餘一律 → `gitlab_error`。錯誤文字固定由 `toolError` 以錯誤碼對應的說明組成，不帶 `err.Error()`。

## 排隊

`review.go` 用一個容量 1 的 channel 當許可。處理函式先 `select` 等許可或 context 結束；等不到就寫 Info log 並回 `cancelled`。拿到許可後以 `context.WithTimeout` 執行審查，審查函式返回之後才歸還許可。測試用的 hook：`Server.waiting()` 回傳目前等待中的呼叫數（未匯出，同 package 的測試可用）。

## 服務關係

```mermaid
graph TD
    Main[cmd/mrinspect mcp 分支] --> Srv[mcpserver.Server]
    Srv --> Review[review.go]
    Srv --> Find[findings.go]
    Srv --> Hist[history.go]
    Review --> Wire[wire.go newCallReviewer]
    Wire --> Rev[reviewer.ReviewWithoutPosting]
    Review --> Store[store.go]
    Find --> Store
    Find --> Block[block.go]
    Hist --> Block
    Find --> GL[gitlab client ListNotesBounded]
    Hist --> GL
    Rev --> GL
    Rev --> AI[ai.Provider]
```

## 執行序（`review_mr` 成功）

```mermaid
sequenceDiagram
    participant C as MCP client
    participant S as mcpserver
    participant R as reviewer
    participant G as GitLab
    participant A as AI provider
    C->>S: tools/call review_mr
    S->>S: 檢查輸入與允許清單
    S->>S: 等許可
    S->>R: ReviewWithoutPosting(mode)
    R->>G: GetMergeRequest
    R->>G: GetMRChanges
    R->>A: Generate
    A-->>R: 回覆
    R-->>S: ReviewOutcome
    S->>S: 存入 store，寫完成 log
    S-->>C: review_id、review_text、findings
```

## 關鍵設計決定

- **新入口放在 `internal/reviewer`，不放在 `mcpserver`。** 它要用未匯出的 `fetchDiff`、`reduceAndValidate` 與 footer 彙整；放在外面就得匯出一串內部函式。
- **`Run` 與新入口共用 `sanitizedContent`。** S-11 要求兩者逐位元組相同；共用一個函式比兩份相同的程式碼可靠。
- **每次呼叫建立新的 logger、GitLab client、provider 與 reviewer。** 既有的 logger 會一直累積統計，client 與 provider 建立時就綁定 logger。完成 log 的 `steps` 與 `apiCalls` 取自既有的 `MetricsSnapshot()`（logger.go:175），不新增 logger 的方法。
- **允許清單的檢查只寫一份。** 三個處理函式都呼叫 `checkAllowed`，在 T12 一次加上。它必須排在輸入檢查之後，因為 spec 要求格式錯誤先回 `invalid_argument`。
- **`mcpserver` 的測試用真的 reviewer 加 `testfake`。** 這樣 S-06、S-11 驗到的是完整流程。只有 S-21 與 S-01 用真的 GitLab client 連假的 HTTP server。
- **findings 區塊的型別與常數只有一份。** `mcpserver` 直接用 `reviewer` 匯出的 `BlockFinding`、`BlockPayload` 與常數，不另外定義，寫入與讀回才不會各走各的。
- **`mcpserver` 自己寫的 log 只含專案 ID、MR IID、模式、錯誤碼、數量與耗時。** 不寫 diff、模型回覆、token 或 AI key。
- **T4 的三個處理函式先放在 `server.go`。** T5、T6、T11 建立 `findings.go`、`review.go`、`history.go` 時再搬過去，所以這三個 task 的檔案清單都含 `server.go`。實作完成後三個處理函式分別在 `review.go`、`findings.go`、`history.go`。
- **每個處理函式自己接住 panic。** T1 實測 SDK v1.9.1 不接 panic，handler 一 panic 整個 process 就結束。三個處理函式都經 `server.go` 的同一個包裝：`recover` 後寫一則 Error log（不含 panic 的值以外的資料），回 `internal_error`；`review_mr` 的許可照常歸還。
- **SDK 的實際型別（T1 確認）。** 工具以 `mcp.AddTool[In, Out]` 註冊；`ReadOnlyHint` 是 `bool`，`DestructiveHint` 與 `OpenWorldHint` 是 `*bool`，要明確指到 `false` 或 `true`；工具錯誤以 `CallToolResult{IsError: true}` 回傳，文字由 `toolError` 組成。
- **沒有引入設計模式。** 三個工具各一個處理函式，沒有重複結構需要抽象。

## 實作順序的硬性依賴

- T1（SDK）先於所有 `mcpserver` 的 task：SDK 的名稱只來自文件摘要，要先編譯通過。
- T2（`StatusError`、`ListNotesBounded`）先於 T7、T10、T11。
- T4（server 骨架）先於 T5：S-12 的最後一句要經 `list_findings` 驗證。
- T6（`ReviewWithoutPosting`）先於 T7、T8、T9。
- T13（子指令）最後：它需要三個工具都存在。

## Requirements Checklist

- [ ] stdout 只有協定訊息；log 走 stderr；不寫 metrics 檔與 AI 紀錄檔（REQ-01）
- [ ] 四個新環境變數與啟動規則（REQ-01）
- [ ] 三個唯讀工具（REQ-02）
- [ ] `review_mr` 不寫 GitLab，含失敗路徑（REQ-03）
- [ ] 排隊、逾時、取消優先（REQ-03）
- [ ] RAG 只給啟動專案；enrichment、增量、dump 不啟用（REQ-03）
- [ ] 記憶體最多 32 份（REQ-04）
- [ ] 讀回 findings 區塊；只認 bot 作者（REQ-05）
- [ ] `review_history`（REQ-06）
- [ ] 允許清單管三個工具（REQ-07）
- [ ] GitLab 錯誤帶狀態碼（REQ-08）
