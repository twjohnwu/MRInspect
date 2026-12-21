---
language: zh-TW
---

# tasks — mcp-server

原則上依 test file 分組。兩個例外：

- `internal/mcpserver/review_test.go` 承載 S-06 到 S-11 與 S-21，拆成 T6 到 T9 四個 task。原因：它們依序疊在同一條呼叫鏈上（成功路徑 → 失敗分類 → 排隊 → RAG 與 log），合成一個 task 會跨 8 個以上檔案，超過一次 dispatch 的範圍。後一個 task 只在前一個標 `[x]` 後才重開該檔。
- `internal/mcpserver/server_test.go` 承載 S-05、S-02、S-18，拆成 T5 與 T12。原因：S-02 與 S-18 要三個工具都存在才能測。

已知的兩點（核准時請留意）：

- T12 的 S-02 沒有自然的 RED：前面的 task 完成後它就會通過，所以改用變異證明測試有效。S-18 有自然的 RED，因為允許清單的檢查刻意留到 T12 才加。
- T6、T10、T11 完成時，三個工具還沒有允許清單的檢查；T12 完成前這個 change 不算可用。

所有測試指令全機同時只跑一個（go test、build、lint、docker 都算）。

## T1 `[x]` [INFRA] 加入 MCP Go SDK 並確認可用

- 原因：純相依與編譯確認，沒有對應的 scenario。
- 檔案：`go.mod`、`go.sum`、`internal/mcpserver/sdk_smoke_test.go`（NEW）
- 內容：`go get github.com/modelcontextprotocol/go-sdk@v1.9.1`；確認 `go.mod` 的 `go` 與 `toolchain` 行沒有被改低。寫一個 smoke test：以 `mcp.NewInMemoryTransports` 連上一個註冊了一個空工具的 server，client 呼叫 `ListTools` 得到 1 個工具，另外用測試記下三件事：（1）同一個 session 同時送出兩個工具呼叫時，兩個 handler 是否同時在執行；（2）handler 執行中 client 取消呼叫，handler 的 context 是否被取消；（3）handler panic 時，server 是否仍能回應下一個呼叫。三件事都只記錄結果、不當成通過條件，但結果要寫進回報。
- 回報：SDK 實際的型別與函式名稱（`NewServer`、`AddTool`、`CallToolResult` 的欄位、`ToolAnnotations`）；與 design-be.md 不同的地方逐項列出。
- 停止條件：`make vuln` 回報可達的弱點時停下回報，不繼續。第（1）或（2）項的結果是「否」時也停下回報：T8 的排隊設計依賴這兩項。
- Verification command: `go test ./internal/mcpserver/ -run 'TestSDKSmoke' -count=1 -v && make vuln`

## T2 `[x]` `S-19` [MODIFY] GitLab 錯誤帶狀態碼；有上限的列 note

- 檔案：`internal/gitlab/client.go`（`getJSON` :199、`ListNotes` :129、`writeJSON` :231、`doWithRetry` :259）、`internal/interfaces/interfaces.go`（`IGitLabClient` :13-23）、`internal/testfake/gitlab_client.go`、`internal/reviewer/reviewer_test.go`（`fakeGitLab` :517 補一個 `ListNotesBounded`，否則 reviewer 的測試無法編譯）、`internal/gitlab/client_status_test.go`（NEW）
- RED：`TestClient_ErrorsExposeHTTPStatus`（REQ-08 / S-19）：假 HTTP server 回 404、403、每次都 500；讀 MR 與列 note 各測一次；`errors.As` 取得狀態碼；`Error()` 字串等於測試內寫死的既有字串。同檔另加 `TestClient_ListNotesBoundedStopsAtLimit`（REQ-05 的 client 端）：回應累計超過上限時 `errors.Is(err, ErrNotesTooLarge)` 成立，未超過時結果等於 `ListNotes`；`ListNotesBounded` 遇到 404 時 `errors.As` 取得狀態碼 404；連不上 server、回應不是 JSON、超過頁數上限時 `errors.As` 取得 `RequestError`。stub：`StatusError`、`RequestError` 型別、`ErrNotesTooLarge`、回傳 `nil, nil` 的 `ListNotesBounded`。
- GREEN：四處錯誤改回傳 `StatusError`（重試用盡時帶最後一次的狀態碼，字串不變）；沒有收到回應與回應無法解析時回傳 `RequestError`（字串不變）；實作 `ListNotesBounded`，它的失敗同樣帶 `StatusError` 或 `RequestError`；先用 grep 找出所有實作 `IGitLabClient` 的型別，沒有內嵌介面的都補上方法；介面與 testfake 加上方法。testfake 另加可設定的 `CurrentUser` 回傳值與錯誤，預設行為不變。
- REFACTOR：SOLID＋DRY 檢查。`ListNotes` 與 `ListNotesBounded` 的分頁邏輯只留一份。
- Spec re-check：`/stdd-lint`；`go test ./internal/gitlab/ ./internal/reviewer/ -count=1` 全綠。
- Verification command: `go test ./internal/gitlab/ -run 'TestClient_ErrorsExposeHTTPStatus|TestClient_ListNotesBoundedStopsAtLimit' -count=1 -v`

## T3 `[x]` `S-03,S-04` [NEW] `mcp` 子指令的設定

- 檔案：`internal/mcpserver/config.go`（NEW）、`internal/mcpserver/config_test.go`（NEW）
- RED：`TestConfig_InvalidStartupIsRejected`（REQ-01 / S-03）、`TestConfig_RAGSourcesUseMCPSettings`（REQ-01 / S-04）。設定以注入的 `lookupEnv func(string) (string, bool)` 讀取（要能區分沒設定與空字串），token 使用者以注入的函式查詢，RAG 註冊以注入的函式進行；測試不改 process 的環境變數。stub：回傳零值的 `LoadConfig` 與空的 `RegisterRAGSources`（簽名見 design-be.md「模組配置」）。
- GREEN：`LoadConfig` 做四個變數的解析與驗證，沒設定 bot ID 時查一次 token 使用者，回傳四則 Warn；`RegisterRAGSources` 在有啟動專案時呼叫註冊函式一次，沒有時不呼叫。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/mcpserver/ -run 'TestConfig_InvalidStartupIsRejected|TestConfig_RAGSourcesUseMCPSettings' -count=1 -v`

## T4 `[x]` `S-05` [NEW] server 骨架與三個工具的宣告

- 檔案：`internal/mcpserver/server.go`（NEW）、`internal/mcpserver/errors.go`（NEW）、`internal/mcpserver/items.go`（NEW）、`internal/reviewer/findings_block.go`（MODIFY：`blockFinding`、`blockPayload`、`encodeFindingsBlock` 與三個常數改為匯出，新增 `BlockFindings`；名稱見 design-be.md「模組配置」）、`internal/mcpserver/server_test.go`（NEW）
- RED：`TestServer_ListsThreeReadOnlyTools`（REQ-02 / S-05）。stub：`New` 回傳沒有註冊任何工具的 server。
- GREEN：`Deps`、`New`；三個工具的輸入輸出 struct（必填欄位不加 `omitempty`，`items` 的型別是 `reviewer.BlockFinding`）、description 與 annotation 逐項照 spec REQ-02。`(*Server).Run`。三個處理函式先寫在 `server.go`，一律回 `internal_error`；註冊時都包上接住 panic 的包裝（design-be.md「關鍵設計決定」），並在 `server_test.go` 加 `TestServer_HandlerPanicReturnsInternalError`：處理函式 panic 時工具錯誤是 `internal_error`，下一次呼叫仍有回應。錯誤碼常數與 `toolError`。`items.go` 的 `toItems` 與 `stripControl`。`findings_block.go` 只改名稱與抽出 `BlockFindings`，行為不變。這個 task 不加允許清單的檢查（留到 T12）。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Spec re-check 另加：`go test ./internal/reviewer/ -count=1` 全綠（改名沒有改變行為）。
- Verification command: `go test ./internal/mcpserver/ -run 'TestServer_ListsThreeReadOnlyTools|TestServer_HandlerPanicReturnsInternalError' -count=1 -v`

## T5 `[x]` `S-12` [NEW] 記憶體中的審查結果

- 檔案：`internal/mcpserver/store.go`（NEW）、`internal/mcpserver/findings.go`（NEW，只含 review id 來源）、`internal/mcpserver/server.go`、`internal/mcpserver/store_test.go`（NEW）
- RED：`TestStore_KeepsNewest32`（REQ-04 / S-12），含「以第 1 份的 review id 呼叫 `list_findings` 回 `review_not_found`」。stub：空的 `Put`、`Get`。
- GREEN：先進先出、容量 32、`crypto/rand` 產生 id、以 mutex 保護。`list_findings` 的處理函式從 `server.go` 搬到 `findings.go`。收到 review id 時查 store：查不到回 `review_not_found`；查到時依 spec REQ-05 回記憶體來源的完整輸出（findings 不可用時 `status=no_structured_data`，不帶數量與 `items`；可用時 `items` 經 `toItems`）。篩選與 MR 來源留到 T10。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/mcpserver/ -run 'TestStore_KeepsNewest32' -count=1 -v`

## T6 `[x]` `S-06,S-11` [MODIFY] `review_mr` 成功路徑

- 檔案：`internal/reviewer/nopost.go`（NEW）、`internal/reviewer/reviewer.go`（`postReviewWithFindings` :666 抽出 `sanitizedContent`）、`internal/mcpserver/wire.go`（NEW）、`internal/mcpserver/review.go`（NEW）、`internal/mcpserver/server.go`、`internal/mcpserver/review_test.go`（NEW）。共 6 個檔案，超過一般的 5 個：`server.go` 只是把處理函式搬走，另外五個缺一個測試就無法通過。
- RED：`TestReviewMR_ReturnsTextAndFindingsWithoutPosting`（REQ-03 / S-06）、`TestReviewMR_TextMatchesPostedNoteBody`（REQ-03 / S-11；比對時從 note body 去掉第一行的 marker 與結尾的「換行加 findings 區塊行」）。S-06 的測試把 `MRI_AI_LOG_DIR` 對應的設定值設為一個暫存目錄，確認 `forceMCPSettings` 生效。stub：回傳零值的 `ReviewWithoutPosting`。
- GREEN：`ReviewWithoutPosting` 依 design-be.md 的五個步驟；`forceMCPSettings`（design-be.md「每次 `review_mr` 的設定」的七個欄位）與 `newCallReviewer`；處理函式從 `server.go` 搬到 `review.go`，檢查輸入、建立 reviewer、存入 store、組輸出（`items` 經 `reviewer.BlockFindings` 與 `toItems`）。這個 task 還沒有排隊與逾時。
- REFACTOR：SOLID＋DRY 檢查。`Run` 與新入口不得各有一份清理程式。
- Spec re-check：`/stdd-lint`；`go test ./internal/reviewer/ -count=1` 全綠（`Run` 的行為不變）。
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewMR_ReturnsTextAndFindingsWithoutPosting|TestReviewMR_TextMatchesPostedNoteBody' -count=1 -v`

## T7 `[x]` `S-07,S-08` [MODIFY] `review_mr` 的失敗分類與不可用的 findings

- 檔案：`internal/mcpserver/errors.go`（`classify`）、`internal/mcpserver/review.go`、`internal/diffbudget/diffbudget.go`（`Reduce` :77，:175 的錯誤包住 NEW sentinel `ErrCannotFit`）、`internal/reviewer/reviewer.go`（`generateReviewWithFindings` :487，:565 的錯誤包住 NEW sentinel `ErrGenerateFailed`）、`internal/mcpserver/review_test.go`
- RED：`TestReviewMR_FailuresReturnCodesAndNeverPost`（REQ-03 / S-07，表格驅動，列與 spec「`review_mr` 的錯誤」中 Scenario 為 S-07 的列一一對應；`project_not_allowed` 屬 S-18，不在這裡；「沒有收到 HTTP 回應」這一列由假 client 回傳 `gitlab.RequestError`）、`TestReviewMR_UnavailableFindingsCarryNoCount`（REQ-03 / S-08；這個 task 先寫 single 的情況，multi 所有 lane 都失敗的情況在 T9 接上 multi 之後補進同一個函式）。S-07 要逾時，所以本 task 一併加入 `context.WithTimeout`（`Deps.ReviewTimeout`）。stub：`classify` 一律回 `internal_error`。
- GREEN：`classify` 依 design-be.md 的七個步驟；審查函式返回後先檢查 context，取消或逾時優先於審查本身的結果，而且這時不存入 store；`available=false` 時輸出省略三個欄位；審查文字超過 900000 位元組回 `review_failed`。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`；`go test ./internal/diffbudget/ ./internal/reviewer/ -count=1` 全綠。
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewMR_FailuresReturnCodesAndNeverPost|TestReviewMR_UnavailableFindingsCarryNoCount' -count=1 -v`

## T8 `[x]` `S-09` [MODIFY] 一次只跑一個審查

- 檔案：`internal/mcpserver/review.go`、`internal/mcpserver/review_test.go`
- RED：`TestReviewMR_RunsOneAtATimeAndHonoursCancel`（REQ-03 / S-09）。測試內自備一個不理會取消的 provider。stub：`Server.waiting()` 回 0。
- GREEN：容量 1 的許可 channel；等待中被取消時寫 Info log 並返回；審查函式返回後才歸還許可。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewMR_RunsOneAtATimeAndHonoursCancel' -count=1 -race -v`

## T9 `[x]` `S-10,S-21` [MODIFY] RAG 只給啟動專案；每次呼叫各自的 log 統計

- 檔案：`internal/mcpserver/wire.go`、`internal/mcpserver/review.go`、`internal/mcpserver/review_test.go`
- RED：`TestReviewMR_RAGOnlyForStartupProjectAndNoEnrichment`（REQ-03 / S-10）、`TestServer_LogStatisticsAreScopedPerCall`（REQ-03 / S-21，用真的 `gitlab.Client` 連 `httptest` server）。另在 `TestReviewMR_UnavailableFindingsCarryNoCount` 補上 multi 的情況。不需要 stub：完成 log 與 multi 的接線都還不存在，RED 以斷言失敗收場。
- GREEN：被審專案等於啟動專案時才設定 RAG 與 multi 的相依；`mode=multi` 用在其他專案時回 `invalid_argument`；每次呼叫建立自己的 logger、client、provider；結束時寫完成 log，`steps` 與 `apiCalls` 取自 `MetricsSnapshot()`（logger.go:175）。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewMR_RAGOnlyForStartupProjectAndNoEnrichment|TestServer_LogStatisticsAreScopedPerCall|TestReviewMR_UnavailableFindingsCarryNoCount' -count=1 -v`

## T10 `[x]` `S-13,S-14,S-15` [NEW] `list_findings`

- 檔案：`internal/mcpserver/block.go`（NEW）、`internal/mcpserver/findings.go`（T5 建立，這裡補完）、`internal/mcpserver/errors.go`（`classifyNotes`）、`internal/mcpserver/findings_test.go`（NEW）
- RED：`TestListFindings_DecodesBlockPerTable`（REQ-05 / S-13，表格驅動，列與 spec「findings 區塊的讀取」一一對應；合法區塊以 `reviewer.EncodeFindingsBlock` 產生）、`TestListFindings_TrustsOnlyBotAuthors`（REQ-05 / S-14）、`TestListFindings_SourceAndFilters`（REQ-05 / S-15）。stub：`decodeFindingsBlock` 回 `no_block`。
- GREEN：`decodeFindingsBlock` 依 spec 的五個步驟，簽名見 design-be.md；輸入規則（來源二選一、`severity` 的合法值）不符時回 `invalid_argument`；用 `ListNotesBounded` 讀 note，失敗時依 `classifyNotes` 回錯誤碼；只看作者 ID 在 bot 清單內、第一行是 marker 的 note，挑出 note ID 最大的一則；區塊讀不出來時寫一則含 `reason` 的 Warn；篩選；`items` 經 `toItems`；輸出省略規則。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/mcpserver/ -run 'TestListFindings_DecodesBlockPerTable|TestListFindings_TrustsOnlyBotAuthors|TestListFindings_SourceAndFilters' -count=1 -v`

## T11 `[x]` `S-16,S-17` [NEW] `review_history`

- 檔案：`internal/mcpserver/history.go`（NEW）、`internal/mcpserver/server.go`、`internal/mcpserver/findings.go`（挑審查 note 的函式改為兩個工具共用）、`internal/mcpserver/history_test.go`（NEW）
- RED：`TestReviewHistory_ListsBotReviewNotes`（REQ-06 / S-16）、`TestReviewHistory_EmptyAndGitLabFailures`（REQ-06 / S-17，同時驗 `list_findings` 的三種失敗）。stub：處理函式回空的 `entries`。
- GREEN：處理函式從 `server.go` 搬到 `history.go`；用 `ListNotesBounded` 讀 note；列出審查 note、由大到小排序、第 2 行套 `ParseState`、每筆的 findings 狀態用 `decodeFindingsBlock`；`ListNotesBounded` 的失敗依 `classifyNotes` 回錯誤碼。
- REFACTOR：SOLID＋DRY 檢查。挑審查 note 的邏輯與 T10 共用一份。
- Spec re-check：`/stdd-lint`。驗證指令的最後一個測試是重跑：S-09「`review_history` 不必等」這一句到這裡才對上真的處理函式。
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewHistory_ListsBotReviewNotes|TestReviewHistory_EmptyAndGitLabFailures|TestReviewMR_RunsOneAtATimeAndHonoursCancel' -count=1 -race -v`

## T12 `[x]` `S-02,S-18` [MODIFY] stdout 乾淨；允許清單管三個工具

- 檔案：`internal/mcpserver/server.go`（`checkAllowed`）、`internal/mcpserver/review.go`、`internal/mcpserver/findings.go`、`internal/mcpserver/history.go`、`internal/mcpserver/server_test.go`
- RED：`TestServer_SuccessfulReviewWritesNothingToStdout`（REQ-01 / S-02）、`TestServer_AllowlistGatesEveryTool`（REQ-07 / S-18）。S-18 有自然的 RED（允許清單的檢查還不存在）。S-02 在前面的 task 完成後就會通過，所以用變異證明測試有效：暫時讓一個處理函式寫一行到 stdout，確認測試轉紅，再復原；變異前後的輸出都寫進回報。
- GREEN：`server.go` 加 `checkAllowed`；三個處理函式在自己的輸入檢查通過之後立刻呼叫它（格式錯誤仍先回 `invalid_argument`）；這個檢查排在「`mode=multi` 只給啟動專案」的檢查之前，也在任何 GitLab 或 AI 呼叫之前；`review_id` 來源的 `list_findings` 不檢查（結果存入時已經檢查過）。
- REFACTOR：SOLID＋DRY 檢查。允許清單的檢查只留一份。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/mcpserver/ -run 'TestServer_SuccessfulReviewWritesNothingToStdout|TestServer_AllowlistGatesEveryTool|TestReviewMR_FailuresReturnCodesAndNeverPost|TestListFindings_SourceAndFilters' -count=1 -v`

## T13 `[x]` `S-01` [MODIFY] `mrinspect mcp` 子指令

- 檔案：`internal/ragcmd/index.go`（`Dispatch` :32）、`cmd/mrinspect/main.go`（review 分支之前加 `mcp` 分支）、`cmd/mrinspect/mcp_stdio_test.go`（NEW）
- RED：`TestMCP_StdoutCarriesOnlyProtocolFrames`（REQ-01 / S-01）。測試以 `go build` 產生的執行檔當子程序。stub：`Dispatch` 認得 `mcp`，`main` 的分支直接以非 0 結束。
- GREEN：`LoadConfig`、輸出啟動 Warn、`RegisterRAGSources`、組 `Deps`（`Cfg` 原樣傳入）、以 stdio 執行；log 一律用 `logger.NewWithWriter` 寫 stderr。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`；`make lint-lane-ids` 通過。
- Verification command: `go test ./cmd/mrinspect/ -run 'TestMCP_StdoutCarriesOnlyProtocolFrames' -count=1 -v`

## T14 `[x]` [INFRA] 文件與全套 gate

- 原因：文件與整體檢查，沒有對應的 scenario。
- 檔案：`README.md`（新增 `mrinspect mcp` 一節：用途、四個環境變數、三個工具、已知限制的摘要、MCP client 的設定範例）、`AGENTS.md`（子指令清單若有列出就補上）
- 內容：文件用語依各檔既有的語言。設定範例不含任何真實的 token、專案 ID 或主機名稱。
- Verification command: `make build && make test && make lint-lane-ids && go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run --max-issues-per-linter=0 --max-same-issues=0 && make vuln`

## T15 `[x]` `S-22,S-23,S-24,S-25` [MODIFY] 安全審查後的加固

- 原因：實作完成後的安全審查找到的問題，依修訂後的 spec（REQ-01、REQ-03、REQ-09）補上。四個 scenario 分屬不同的測試檔，因為修正是分批做的，每一批各自有測試先紅後綠。
- 檔案：`internal/pathconfine/`（NEW）、`internal/logger/redact.go`（NEW）、`internal/gitlab/redirect.go`（NEW）、`internal/gitlab/client.go`（回應上限）、`internal/project/loader.go`、`internal/lane/{registry,compose,parse,fanout}.go`、`internal/rag/resources/loader.go`、`internal/rag/intake/denylist.go`、`internal/ragwire/{degradation,lane_resources,review_path}.go`、`internal/reviewer/{multilane,reviewer,footer}.go`、`internal/mcpserver/{review,items,errors,wire,server}.go`、`cmd/mrinspect/{main,mcp,wiring}.go`
- 內容：T7 的錯誤分類加上 `too_large`；T8 的排隊加上 4 個等待的上限與 `busy`；`forceMCPSettings` 加上 `ErrorReporting.PostToMR`。
- RED／GREEN：`TestFullLoaderSkipsSensitiveFiles`（S-22）、`TestAbsoluteProjectsDirIsTheOnlyRoot`（S-23）、`TestReviewMR_LogRedactsCredentials`（S-24）、`TestClient_CrossHostRedirectDropsToken`（S-25）。
- Verification command: `go test -race ./internal/pathconfine/ ./internal/ragwire/ ./internal/lane/ ./internal/rag/resources/ ./internal/logger/ ./internal/mcpserver/ ./internal/gitlab/ ./cmd/mrinspect/`

## Manual verification checklist

- [ ] `S-20` [MANUAL] 掛進真實的 MCP client，對真實 MR 依序呼叫 `review_history`、`list_findings`（MR 來源）、`review_mr`、`list_findings`（review id 來源），依 spec S-20 逐項確認。
  - 原因：需要真實的 GitLab token、AI key 與 MCP client，本機測試無法自動化。

## Task 依賴

```mermaid
flowchart LR
    T1 --> T2
    T1 --> T3
    T1 --> T4
    T3 --> T4
    T4 --> T5
    T2 --> T6
    T5 --> T6
    T6 --> T7
    T7 --> T8
    T8 --> T9
    T3 --> T9
    T9 --> T10
    T10 --> T11
    T11 --> T12
    T12 --> T13
    T13 --> T14
```

實際執行一律依編號串行，一次一個 task。

## Scenario 覆蓋

- [x] S-01 → T13
- [x] S-02 → T12
- [x] S-03、S-04 → T3
- [x] S-05 → T4
- [x] S-06、S-11 → T6
- [x] S-07、S-08 → T7
- [x] S-09 → T8
- [x] S-10、S-21 → T9
- [x] S-12 → T5
- [x] S-13、S-14、S-15 → T10
- [x] S-16、S-17 → T11
- [x] S-18 → T12
- [x] S-19 → T2
- [x] S-22、S-23、S-24、S-25 → T15
- [ ] S-20 → Manual verification checklist
- [x] 文件與全套 gate → T14
