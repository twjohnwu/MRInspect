---
language: zh-TW
---

# design-be — mcp-server

Implements `REQ-01`–`REQ-09`（spec.md，fingerprint `6a58ec0740760bab…`）。純 backend/CLI：design-fe.md 與 api.yml 均 N/A（MCP 工具的 schema 由 Go struct 產生，不另寫 OpenAPI）。

## 模組配置

| 位置 | 內容 | 對應 REQ |
|---|---|---|
| `go.mod` [MODIFY] | 加 `github.com/modelcontextprotocol/go-sdk` v1.9.1 | REQ-01 |
| `internal/gitlab/client.go` [MODIFY] | 匯出型別 `StatusError`（匯出欄位 `Status int`，另有未匯出欄位保存既有的錯誤字串），`Error()` 回傳既有字串；`getJSON`（:199）、`ListNotes`（:129）、`writeJSON`（:231）與重試用盡（`doWithRetry` :259）四處改回傳它。匯出型別 `RequestError{Err error}`（`Error()` 回傳 `Err` 的字串，有 `Unwrap`）：沒有收到 HTTP 回應、回應內容無法解析，或列 note 超過頁數上限（:170）時回傳它。新增 `ListNotesBounded(ctx, projectID, mrIID, maxBytes)` 與 sentinel `ErrNotesTooLarge`；`ListNotesBounded` 的失敗同樣帶 `StatusError` 或 `RequestError`。新增 `ClientOption` `WithMaxResponseBytes(n)`（:47）：JSON 呼叫（讀 MR、changes 等，`getJSON`／`postJSON`）的單一回應超過 `n` 位元組時回 `ErrResponseTooLarge`（:400），最多多讀 1 位元組；預設 0＝不設限。`mcp` 子指令以 32 MiB 建立（cmd/mrinspect/mcp.go:27、:87）。`New` 建立的 `http.Client` 以 `RedirectPolicy`（:55）當 `CheckRedirect` | REQ-08、REQ-05、REQ-03、REQ-09 |
| `internal/gitlab/redirect.go` [NEW] | `RedirectPolicy`：照常跟隨重導向（上限 10 次），但目標的 scheme 或 host（含 port）與原請求不同時，刪掉 `PRIVATE-TOKEN` 標頭（:21-30）；https 降到 http 同一主機也算。RAG artifact 下載的 client 也用它（internal/rag/gitlabsource.go:132、:135） | REQ-09（S-25） |
| `internal/logger/redact.go` [NEW] | 遮蔽器：`NewRedactingWithWriter(level, metricsFile, w, secrets)`（logger.go:89）在 JSON handler 寫出的每一筆 record 的位元組上，把每個 secret 的原樣、JSON 跳脫（含 HTML 跳脫與否）、兩層 JSON 跳脫、`%q` 引號形式換成 `[redacted]`（redact.go:15、:67-96）；長度不到 6 位元組的 secret 不處理（:20）；`[]byte` 值先轉成文字再遮蔽（:123-140）；沒有可遮蔽的 secret 時輸出與 `NewWithWriter` 相同（logger.go:91）。metrics 不遮蔽（logger.go:88）。secret 來源是 `config.CredentialSecrets`（config.go:341）：GitLab token、AI key、RAG embedding key | REQ-01、REQ-09（S-24） |
| `internal/pathconfine/` [NEW] | `pathconfine.go`：`Resolve(root, candidate)` 解開 root 與 candidate 的 symlink，不在 root 內回 `ErrEscapesRoot`（:36-56）；再用 `checkOnDiskNames`（:75）要求路徑每一段與所在目錄列出的名稱逐位元組相同，否則 `ErrNonCanonicalName`（目錄無法列出也是）；最後 `sensitive`（:98）：root 以下任何一段以 `.` 開頭，或檔名符合 `intake.IsDenylisted`（與 RAG 匯入同一份黑名單）回 `ErrSensitivePath`；`ReadFile` 只讀 `Resolve` 回傳的路徑（:113）。`names_cache.go`：目錄清單快取，最多 256 筆（先進先出淘汰），目錄的身分、修改時間與大小都沒變才沿用，而且清單取得時目錄已靜置至少 200 ms 才可信（:12-17、:38-68）。`projects.go`：`CheckProjectsDir`（相對路徑要解開後仍在 root 內；絕對路徑視為操作者指定而信任，:18-26）、`MapProjectsPath`（絕對或非預設的 projects 資料夾下，宣告的路徑必須以 `projects/` 開頭，剩下的接在該資料夾後，否則 `ErrNotUnderProjects`，:39-45）、`RelativeProjectsDir`（:51） | REQ-09 |
| `internal/interfaces/interfaces.go` [MODIFY] | `IGitLabClient` 加 `ListNotesBounded` | REQ-05 |
| `internal/testfake/gitlab_client.go` [MODIFY] | `ListNotesBounded`（共用既有的 ListNotes 佇列，另可設定「超過上限」）；`CurrentUser` 的回傳值與錯誤可設定；預設行為不變 | REQ-01、REQ-05 |
| `internal/diffbudget/diffbudget.go` [MODIFY] | `Reduce`（:77）在 :175 回傳的「放不進預算」錯誤改為包住匯出的 sentinel `ErrCannotFit`，訊息文字不變 | REQ-03 |
| `internal/reviewer/nopost.go` [NEW] | `ReviewOutcome`、`ReviewError`、`(*MRInspectReviewer).ReviewWithoutPosting(ctx, mode)` | REQ-03 |
| `internal/reviewer/reviewer.go` [MODIFY] | `postReviewWithFindings`（:666）裡組出清理後內容的那一行抽成未匯出的 `sanitizedContent(content, footer string) string`，`Run` 與 `ReviewWithoutPosting` 共用；`Run` 的輸出不變。「所有嘗試都失敗」的錯誤（`generateReviewWithFindings` :487 內，:565）改為同時包住匯出的 sentinel `ErrGenerateFailed`，訊息文字不變 | REQ-03 |
| `internal/reviewer/findings_block.go` [MODIFY] | 把既有的未匯出項目改為匯出，內容不變：`blockFinding` → `BlockFinding`、`blockPayload` → `BlockPayload`、行長度上限常數 → `FindingsBlockLineLimit`、區塊開頭與結尾常數 → `FindingsBlockOpen`、`FindingsBlockClose`、`encodeFindingsBlock` → `EncodeFindingsBlock`。新增 `BlockFindings(res FindingsResult) []BlockFinding`（由 `EncodeFindingsBlock` 內既有的轉換抽出） | REQ-03、REQ-05 |
| 專案設定資料夾的三個使用端 [MODIFY] | 都經 `pathconfine` 讀檔：（1）專案載入器 `internal/project/loader.go`：`CheckProjectsDir`（:41、:50、:162）、registry 與 `system.yaml` 與資料夾內檔案的 `Resolve`（:88、:107、:179）；（2）lane 註冊與組 prompt `internal/lane/registry.go`：`RelativeProjectsDir`＋`CheckProjectsDir`（:98-99）、`MapProjectsPath`（:131）、`ReadFile`（:164）、lane ID 必須符合 `^[a-z0-9][a-z0-9_-]{0,63}$`（:184、:193）；`internal/lane/compose.go` 的 `resolveTemplatePath`（:373-410）：操作者指定的資料夾是唯一的 root，先 `MapProjectsPath` 再 `Resolve`；（3）RAG 資源 `internal/rag/resources/loader.go`（`CheckProjectsDir` :58-59、`ReadFile` :157、`MapProjectsPath` :243、`Resolve` :258、資源集名稱同一個正則 :177、:183）與 `internal/ragwire/lane_resources.go`（`Resolve` :149、:187）、`internal/ragwire/review_path.go`（`Resolve` :151；被拒絕的路徑計入略過的檔案數）。`PROJECTS_DIR` 預設 `./projects`（internal/config/config.go:144、:267） | REQ-09 |
| `internal/ragwire/degradation.go` [MODIFY] | 降級說明只放固定文字與數量：資源問題以 `N resource(s) <原因>` 呈現，原因是固定詞彙（`outside the resource root`、`hidden or secret file`、`name differs from the name on disk`、`not found`、`not readable`，:79-91；略過的資源是 `skipped: <reason>`，lane_resources.go:180），檔名與細節只寫 log（lane_resources.go:179；`resourceName` 不顯示絕對路徑，:70-77）。multi 在資料夾不可用或 lane 設定載入失敗時改用 single，降級原因是固定的 `lanes configuration could not be loaded`，載入錯誤本身只寫 log（internal/reviewer/multilane.go:15-35） | REQ-09 |
| `internal/mcpserver/items.go` [NEW] | `stripControl(s)`：去掉 `\n`、`\t` 以外的控制字元、Unicode 格式字元（Cf）與 U+2028、U+2029（:15-22）；`stripLineControl(s)` 再加去掉 `\n`、`\t`（:25-32）；`toItems([]reviewer.BlockFinding)`：對每個字串欄位與 `ReportedBy` 的每個元素套用 `stripLineControl`（:42-64）。`review_mr` 的 `review_text` 用 `stripControl`，`head_sha` 用 `stripLineControl`（review.go:92）；`items` 都經過 `toItems`（review.go:201、findings.go:182）；`review_history` 的 `created_at`、`updated_at` 與 state 的 `sha`、`base`、`mode` 用 `stripLineControl`（history.go:40-41、:64-66） | REQ-03、REQ-05、REQ-06 |
| `internal/mcpserver/config.go` [NEW] | `Config`；`Config{ProjectID string; RAGRef string; AllowedProjects []string; BotUserIDs []int}`；`LoadConfig(lookupEnv func(string) (string, bool), lookupTokenUser func() (int, error)) (Config, []string, error)`，第二個回傳值是啟動 Warn。環境變數用 `os.LookupEnv` 形式的函式讀，因為 spec 區分「沒設定」與「設為空字串」；`RegisterRAGSources(cfg Config, register func(projectID, ref string))`，有啟動專案時呼叫 `register` 一次 | REQ-01、REQ-07 |
| `internal/mcpserver/errors.go` [NEW] | 錯誤碼常數（含 `busy`、`too_large`，:31-32）、`toolError(code, msg)`、固定說明文字（不含上游回應內容）、`contextFailure`、`classify(err)`、`classifyNotes(ctx, err)` | REQ-03 |
| `internal/mcpserver/store.go` [NEW] | 容量 32 的先進先出儲存；`Put`、`Get`、`Len`；review id 由 `crypto/rand` 16 位元組轉十六進位 | REQ-04 |
| `internal/mcpserver/block.go` [NEW] | `decodeFindingsBlock(body string) (payload reviewer.BlockPayload, reason string)`；純函式。它自己做 spec 的五步檢查（找區塊行、`reviewer.FindingsBlockLineLimit`、版本、base64、JSON 與最低結構）；`reason` 為空字串代表成功，`payload.Partial` 與 `payload.Findings` 可用 | REQ-05 |
| `internal/mcpserver/server.go` [NEW] | `Deps`、`New(deps) (*Server, error)`、三個工具的註冊：輸入 struct（必填欄位不加 `omitempty`）、description 與 annotation 逐項照 spec REQ-02（description 含英文字 `untrusted`；`review_mr` 的 description 說明它會呼叫 AI provider、會產生費用）。`(*Server).Run(ctx, transport)` 是 `cmd/mrinspect` 啟動 stdio 的入口。允許清單的檢查是 `(*Server).checkAllowed(projectID string)`：每個處理函式在自己的輸入檢查通過之後立刻呼叫它，不是包在處理函式外面 | REQ-02、REQ-07 |
| `internal/mcpserver/review.go` [NEW] | `review_mr` 的處理函式、排隊（至多 4 個等待，超過回 `busy`）、逾時、結果存入後的取消檢查與刪除、`review_text` 900000 位元組上限 | REQ-03 |
| `internal/mcpserver/findings.go` [NEW] | `list_findings` 的處理函式、審查 note 的挑選、篩選 | REQ-05 |
| `internal/mcpserver/history.go` [NEW] | `review_history` 的處理函式 | REQ-06 |
| `internal/mcpserver/wire.go` [NEW] | `forceMCPSettings(cfg config.Config, mode string) config.Config`：回傳套用下表的設定副本（:26-36）；`newCallLogger`：每次呼叫一個新的遮蔽 logger（:54-64）；`newCallReviewerWithLogger`：以呼叫的 forced 設定、logger、唯讀 GitLab client 與 provider 建立 reviewer（:70-85）；`readOnlyGitLab`：內嵌 `IGitLabClient`，`PostNote`、`UpdateNote` 覆寫為回 `errReadOnly`、不碰網路，其餘方法穿透（:108-131）；`newCallGitLab` 是 server 發出每一個 client 的唯一入口 | REQ-01、REQ-03 |
| `internal/ragcmd/index.go` [MODIFY] | `PathMCP`；`Dispatch`（:32）加 `mcp` | REQ-01 |
| `cmd/mrinspect/main.go` [MODIFY]、`mcp.go` [NEW]、`wiring.go` | `mcp` 分支：載入設定、組 `Deps`、以 stdio 執行（mcp.go:33-74）。遮蔽 logger 裝在三處：`mcp` 子指令的 process logger 寫 stderr（mcp.go:39），並以 `installDefaultLogger` 設成 `slog` 預設，讓專案載入器、ragwire 等走預設 logger 的套件也被遮蔽（mcp.go:40、wiring.go:73-75）；`mcpserver.New` 自己的 server logger（server.go:61）；每次呼叫的 logger（wire.go:63）。CI 路徑（`review`、`eval`）經 `newCILogger` 套用同一套遮蔽（wiring.go:65-67、main.go:132-133、:153-154）。`mcp` 的 `GitLabFor` 以 `WithMaxResponseBytes(32 MiB)` 建 client（mcp.go:86-88） | REQ-01、REQ-03、REQ-09 |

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
| `ErrorReporting.PostToMR` | false | 錯誤回報不貼 MR（wire.go:34） |

`newCallReviewerWithLogger` 用一個包住既有 validator 的型別（`callValidator`）：`GetProjectID`、`GetMRIID` 回傳工具的輸入，`GetSourceBranch`、`GetTargetBranch` 回空字串，其餘方法照轉。diff 一律用 `diff.NewAPIDiffFetcher`（internal/diff/api.go:22）；它不使用分支名稱（api.go:38），所以空字串沒有影響。不使用讀本機 git 的 fetcher。被審專案等於啟動專案時才呼叫 `SetRAGReviewPath` 與 `SetMultiLaneReviewPath`（wire.go:96-106）。`GitLabFor` 與 `ProviderFor` 收到的是 `forceMCPSettings` 的結果，不是原始設定；reviewer 拿到的 GitLab client 與 diff fetcher 用的 client 都是 `newCallGitLab` 回傳的唯讀包裝（wire.go:74、:80-81）。project loader 以 `project.NewLoaderInRoot(cfg.Projects, ".")` 建立，讀檔經 `pathconfine`（wire.go:82）；prompt composer 與 error handler 以同一份設定建立。

## 錯誤分類（`classify`）

由上而下，第一個符合的決定錯誤碼：

1. 呼叫的 context 已取消 → `cancelled`；已逾時 → `timeout`。這一步在審查返回之後檢查，所以審查內部成功時也適用。
2. `errors.As` 取得 `gitlab.StatusError`：404 → `not_found`；401、403 → `forbidden`；其他 → `gitlab_error`。
3. `errors.Is(err, gitlab.ErrResponseTooLarge)` → `too_large`（errors.go:100-102）。
4. `errors.As` 取得 `gitlab.RequestError`，或 `errors.Is(err, gitlab.ErrNotesTooLarge)` → `gitlab_error`。
5. `errors.As` 取得 `*validator.ValidationError`（validator.go:13-18），依 `Code`：`INVALID_MR` → `invalid_mr`；`EMPTY_DIFF`、`DIFF_TOO_LARGE`、`TOO_MANY_FILES`、`NO_SUPPORTED_FILES` → `diff_rejected`；其他 code 不在這一步處理。
6. `errors.Is(err, diffbudget.ErrCannotFit)` → `diff_rejected`。
7. `errors.Is(err, reviewer.ErrGenerateFailed)` → `review_failed`。這個 sentinel 只包在 single 與 reflect 的「所有嘗試都失敗」（reviewer.go:565）；provider 失敗與審查內容重試後仍未通過驗證都走到這裡。multi 模式所有 lane 都失敗時不回傳錯誤，而是回 findings 不可用（multilane.go:78-80），所以 multi 不需要包。
8. 其他 → `internal_error`（例如 diff 轉換失敗、prompt 組裝失敗、lane 設定載入失敗、fan-out 前置檢查失敗）。

從 GitLab client 到 `ReviewWithoutPosting` 的每一層都用 `%w` 包錯誤（client.go:66、:77；reviewer.go:335-420；diff/api.go:41），所以第 2 至 6 步的比對不需要改動既有的包法。

`list_findings` 與 `review_history` 呼叫 `ListNotesBounded` 失敗時用 `errors.go` 的 `classifyNotes(ctx, err)`：走第 1、2 步，其餘一律 → `gitlab_error`。錯誤文字固定由 `toolError` 以錯誤碼對應的說明組成，不帶 `err.Error()`（HTTP 狀態數字與驗證規則類別是僅有的例外，errors.go:44-46、:88、:112）。

## 排隊

`review.go` 用一個容量 1 的 channel 當許可（`acquirePermit`，review.go:211-232）。先非阻塞地試著拿許可；拿不到時，把等待計數加 1，超過 `maxQueuedReviews`（4，review.go:241）就把計數還回去、寫 Info log 並立刻回 `busy`，不排隊；否則 `select` 等許可或 context 結束，context 先結束就寫 Info log 並回 `cancelled` 或 `timeout`。拿到許可後以 `context.WithTimeout` 執行審查，審查函式返回之後才歸還許可（`defer release()`，review.go:64）。測試用的 hook：`Server.waiting()` 回傳目前等待中的呼叫數（review.go:235，未匯出，同 package 的測試可用）。

## 大小上限、清理與取消後的刪除

- **回應上限。** GitLab client 讀 MR 資料與 diff（`GetMergeRequest`、`GetMRChanges`，client.go:82、:91）時，單一回應超過 32 MiB 回 `ErrResponseTooLarge`，`classify` 對應 `too_large`（見上）。
- **清理。** 成功時 `review_text` 經 `stripControl`，`head_sha` 經 `stripLineControl`，**之後**才檢查 900000 位元組上限（超過回 `review_failed`，review.go:90-96）；`items` 與 `review_history` 的字串經 `stripLineControl`（items.go 的列見上表）。
- **取消後刪除。** 結果以 `store.Put` 存入後，再檢查一次呼叫的 context；已取消或逾時就 `store.Delete(id)` 並回 `cancelled` 或 `timeout`（review.go:97-107；`Delete` 在 store.go:87）。
- **唯讀 GitLab。** 見 `wire.go` 一列；寫入方法在型別上被換成回 `errReadOnly`。

## 憑證遮蔽、重導向與路徑限制

- **遮蔽。** 所有 logger 經 `logger.NewRedactingWithWriter` 建立，secret 為 `config.CredentialSecrets`；安裝位置見 `cmd/mrinspect` 一列。`mcpserver` 的 log 與錯誤文字另外只放固定詞彙（見「關鍵設計決定」）。
- **重導向。** `RedirectPolicy` 裝在 GitLab client 的 `http.Client`（client.go:55）與 RAG artifact 下載的 client（internal/rag/gitlabsource.go:132、:135）。
- **路徑。** `Resolve` 的檢查順序：先解 symlink 並確認在 root 內，再比對磁碟上的名稱，最後判隱藏／黑名單（pathconfine.go:53-67）。先比名稱再判黑名單，是因為不分大小寫或會正規化的檔案系統能以 `ſecrets.yaml` 開到 `secrets.yaml`，黑名單只認磁碟上儲存的名稱（pathconfine.go:57-60）。
- **資料夾不可用。** 專案載入器回 `errProjectsUnavailable` 時，multi 退回 single，降級原因為固定文字（見 `ragwire/degradation.go` 一列）。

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
- [ ] 等待上限 4 個、超過回 `busy`；MR 與 diff 回應超過 32 MiB 回 `too_large`；取消發生在存入之後時刪除結果（REQ-03）
- [ ] log 遮蔽憑證；重導向到其他主機時不帶 token（REQ-01、REQ-09）
- [ ] 專案設定資料夾的讀取經 `pathconfine`；識別字限制字元；降級說明只有固定文字（REQ-09）
