---
status: approved
approved_date: 2026-12-21
approved_fingerprint: 6a58ec0740760bab03c8a79df407c02e0381dae3ff539c8cdb08ad83c193b99d
design_ux_fingerprint: null
language: zh-TW
---
# mcp-server — `mrinspect mcp`：以 MCP 提供審查、findings 與審查歷史

## 背景與價值

mrinspect 目前只能在 CI 裡跑一次、貼一則 note。agent 想取得某個 MR 的審查結果，只能自己去讀 GitLab 上的 markdown。

本 change 新增子指令 `mrinspect mcp`。它以 stdio 啟動一個 MCP server，提供三個工具：

| 工具 | 作用 | 呼叫 AI | 寫 GitLab |
|---|---|---|---|
| `review_mr` | 審一個 MR，回傳審查文字與 findings | 是 | 否 |
| `list_findings` | 列出一次審查的 findings，可篩選 | 否 | 否 |
| `review_history` | 列出一個 MR 上 bot 貼過的審查 note | 否 | 否 |

代價：`review_mr` 每次呼叫都花 AI 費用，也會把 MR 內容送到 AI provider。

## System context

```mermaid
graph LR
    Agent[MCP client / agent] -- stdio JSON-RPC --> Server[mrinspect mcp]
    Server -- 讀 MR、diff、notes --> GitLab[GitLab API]
    Server -- 審查 prompt --> AI[AI provider]
    Server -- 讀索引 --> RAG[RAG store（只限啟動專案）]
    Server -- log --> Stderr[stderr]
```

## 已知限制（本 change 接受）

- **`review_mr` 不用 enrichment。** enrichment 讀工作目錄的檔案，並假設 checkout 就是 MR 的 head。常駐 server 的 checkout 通常不是。`MRI_REVIEW_ENRICHMENT=true` 在 `mcp` 子指令下不生效。
- **RAG 只給啟動專案，而且整個 process 用同一個 ref。** MR 的 target branch 與 `MRI_MCP_RAG_REF` 不同時，RAG 仍用 `MRI_MCP_RAG_REF`。
- **RAG store 第一次開啟的結果在 process 內只算一次。** 第一次失敗（包括第一次呼叫被取消或逾時）之後，到重啟前 RAG 都不可用。審查照常進行，審查文字的 footer 照既有規則標示降級。
- **每個專案都套用同一份 service 設定。** `MRI_SERVICE_NAME`、`MRI_SERVICE_TYPE` 是 process 層級的設定，啟動專案以外的專案也會用它。
- **`review_mr` 一律完整審查。** 不做增量審查，`MRI_INCREMENTAL_REVIEW` 在 `mcp` 子指令下不生效。
- **multi 模式的 lane、範本、專案設定與 RAG 資源讀自專案設定資料夾。** 位置由 `PROJECTS_DIR` 決定，預設是 server 工作目錄下的 `projects`。這個資料夾的內容會進 AI prompt，所以在不受信任的 checkout 裡啟動 server 時，要把 `PROJECTS_DIR` 設成自己維護的絕對路徑（見 REQ-09）。找不到資料夾、資料夾不可用、找不到 lane 設定或沒有啟用的 lane 時，改用 single 審查；這時同樣不讀 `IS_SELF_REFLECTION`。
- **省略 `mode` 時固定用 `single`。** 不讀 `MRI_REVIEW_MODE` 與 `IS_SELF_REFLECTION`。
- **審查結果只存在記憶體。** server 重啟後 review id 全部失效。
- **回傳內容是不受信任的資料。** 審查文字與 findings 是模型輸出，會受被審 diff 影響；note 內容來自 GitLab。server 不判斷內容真假。呼叫端不得把這些內容當成指示執行。
- **bot 作者名下的 note 內容一律採信。** findings 區塊沒有綁定專案、MR 或 SHA，也沒有簽章。能以 bot 帳號貼文或編輯其 note 的人，可以讓 `list_findings` 與 `review_history` 回傳任意內容。
- **`head_sha` 取自審查開始時讀到的 MR 資料。** 審查進行中 MR 被更新時，它可能與實際被審的 diff 不一致。
- **專案只接受數字 ID。** 不接受 `group/project` 形式的路徑。專案 ID 以字串原樣比較：允許清單寫 `0100` 不會符合 `100`。
- **成功的 `review_text` 可能含降級說明。** 說明只有固定文字與數量（例如 `1 resource skipped: denylist`），不含本機路徑、檔名或上游的錯誤訊息。細節寫在 stderr 的 log。
- **「最新的審查 note」以 note ID 最大者為準。** CI 的非增量路徑會原地更新舊 note，所以設定了多個 bot 使用者 ID 時，ID 最大的那一則不一定是最近一次審查。
- **RAG 會把索引下載到系統暫存目錄。** process 被強制結束時，該檔案會留下。
- **一個 MR 的 note 超過既有的分頁上限（2000 則），或 note 回應累計超過 64 MiB 時，`list_findings`（MR 來源）與 `review_history` 回 `gitlab_error`。**
- **逾時或取消後，要等審查實際停止才輪到下一個。** AI provider 不理會取消時，該次呼叫與排在後面的呼叫都會等到它返回。
- **stderr 的 log 可能含 GitLab 或 AI provider 的錯誤回應內容。** log 寫出前會把 `GITLAB_TOKEN`、AI key 與 RAG embedding key 的值換成 `[redacted]`（見 REQ-01）。遮蔽不涵蓋：base64、URL 編碼或十六進位形式的憑證；被拆在兩個 log 欄位的憑證；長度不到 6 個字元的憑證；包了三層以上編碼的憑證。log 不含被審的 diff 或完整的模型回覆。
- **`mcp` 子指令不讀 `.env`。** 憑證與設定只來自 process 的環境變數，由 MCP client 的設定提供。CI 路徑照舊讀 `.env`。
- **敏感檔案用黑名單擋，不是白名單。** 專案設定資料夾內，路徑任何一段以 `.` 開頭的檔案，以及檔名符合黑名單（`credentials*`、`*service-account*`、`secret*`、`*.key`、`*.pem`、`id_rsa*` 等）的檔案不會被讀。黑名單以外的檔名仍會進 prompt，例如 `kubeconfig-prod.yaml`，或在黑名單名稱前面多加一個字的檔名。
- **MR 的檔名與檢索到的文件名稱會出現在回傳內容。** footer 的檔案清單含 MR 的檔名；finding 的引用含檢索到的文件名稱。這是功能需要的內容，適用「回傳內容是不受信任的資料」那一條。
- **操作者指定的 RAG 索引檔一律採信。** `MRI_RAG_SOURCE=path` 或 `MRI_RAG_STORE` 指到的索引檔不檢查來源。預設設定下，工作目錄裡的索引檔不會被開啟。
- **檔案檢查以路徑為準。** 檢查與讀取之間，能寫入專案設定資料夾的本機程序可以換掉檔案；hard link 也不檢查。檔名比對的目錄清單快取以目錄的修改時間與大小判斷是否過期，能改寫修改時間的本機程序可以讓過期清單被沿用。
- **離線指令不適用 REQ-09 的單一資料夾規則。** `eval`、`rag index` 與檢索 eval 仍讀工作目錄下的 `projects`。

## 與既有 spec 的關係

- structured-findings 的 D5「從 note body 讀回 findings 區塊的函式」在本 change 實作（REQ-05）。沿用的要求：以數字 `author.id` 認定作者；不用 `created_at == updated_at` 當信任依據；比對前去掉行尾的 `\r`；沒有區塊時回報「未知」，不回報零個 finding。
- **與該 D5 不同的一點：** D5 寫「讀回後重新套用 `lane.Parse` 的上限」。本 change 不套用：那個上限是每個 lane 回覆 50 個 finding，multi 模式的 note 合併多個 lane，數量可以超過。讀回的大小由 findings 區塊既有的位元組上限限制。
- review-enrichment-round：本 change 不改 enrichment，只是在 `mcp` 子指令下不啟用。
- incremental-review：本 change 不改增量審查，只讀它寫的 state 行。

## 凍結介面（本 change 不得變更）

- `Reviewer.Run` 的行為，以及它對 GitLab 的呼叫次數與內容。
- `RunForEval` 的行為與 `EvalOutcome` 的既有欄位。
- findings 區塊的格式與大小上限；`ReviewNoteMarker`、`FormatState`、`ParseState`、`SelectPrior` 的行為。
- `SanitizeInput`、`cleanResponse`、`ValidateReviewContent` 的行為。
- `logger.New` 的預設輸出位置；`index` 與 `eval` 子指令的行為。
- GitLab client 既有錯誤的 `Error()` 字串；既有的重試次數與條件。
- 不帶子指令時 `mrinspect` 的行為。

`internal/testfake` 不在凍結範圍：可以新增可設定的回應（例如 `CurrentUser` 的回傳值與錯誤），既有測試的行為不得改變。

## Domain Language

| Term | Exact meaning | Do not use |
|---|---|---|
| 啟動專案 | `MRI_MCP_PROJECT_ID` 指定的那一個專案；沒設定就沒有啟動專案 | 主專案、預設專案 |
| bot 使用者 ID 集合 | `MRI_MCP_BOT_USER_IDS` 列出的數字 ID；沒設定時是啟動時查到的 token 本人使用者 ID 一個 | 信任清單 |
| bot 作者 | `author.id` 在 bot 使用者 ID 集合內的 note 作者 | bot、機器人帳號 |
| 審查 note | 第一行（去掉行尾 `\r` 後）是 `ReviewNoteMarker`，而且作者是 bot 作者的 note | bot note、review comment |
| review id | `review_mr` 成功時產生的識別字串，只在同一個 server process 內有效 | session id、handle |
| 工具錯誤 | MCP 工具結果的 `isError` 為 true，文字以 `<錯誤碼>: ` 開頭 | 例外、失敗回應 |

## REQ-01 `mrinspect mcp` 以 stdio 啟動，stdout 只放協定訊息

`mrinspect mcp` 啟動一個 stdio MCP server。stdout 只能出現 MCP 協定訊息。所有 log 寫到 stderr。`mcp` 子指令不寫 metrics 檔。log 的每一筆在寫出前，把 `GITLAB_TOKEN`、AI key 與 RAG embedding key 的值換成 `[redacted]`；原樣、JSON 跳脫、HTML 跳脫、`%q` 引號形式與兩層 JSON 跳脫形式都會被換掉。長度不到 6 個字元的值不遮蔽。沒有憑證出現時，log 的位元組與未遮蔽時相同。log 不含被審的 diff 或完整的模型回覆。CI 路徑（`review`、`eval`）的 log 套用同一套遮蔽。

`mcp` 子指令不讀 `.env`。

設定來自環境變數。既有變數（`GITLAB_TOKEN`、`GITLAB_API_BASE`、AI 相關、`MRI_SERVICE_NAME` 等）的意義不變。本 change 新增：

| 變數 | 意義 | 預設 | 合法值 |
|---|---|---|---|
| `MRI_MCP_PROJECT_ID` | 啟動專案 | 未設定（沒有啟動專案） | 非空，只含 ASCII 數字 |
| `MRI_MCP_RAG_REF` | 啟動專案的 RAG artifact 來源使用的 ref | `main` | 非空字串 |
| `MRI_MCP_ALLOWED_PROJECTS` | 允許的專案 ID，逗號分隔 | 未設定（不限制） | 每項非空，只含 ASCII 數字，至少一項 |
| `MRI_MCP_BOT_USER_IDS` | bot 使用者 ID，逗號分隔 | 未設定（用 token 本人的 ID） | 每項是正整數，至少一項 |

啟動規則：

- 任何一個變數的值不合法時，server 不啟動：stderr 寫出指出變數名稱的錯誤，exit code 非 0，stdout 沒有任何輸出。
- `MRI_MCP_BOT_USER_IDS` 沒設定時，啟動時向 GitLab 查一次 token 本人的使用者。查詢失敗，或查到的 ID 不是正整數時，server 不啟動，規則同上。有設定時不做這次查詢。查詢只在啟動時做這一次；工具呼叫期間不查 token 使用者。bot 使用者 ID 集合是空的，或含非正整數時，server 不建立。
- 設定了啟動專案時，RAG 來源以 `MRI_MCP_PROJECT_ID` 與 `MRI_MCP_RAG_REF` 註冊，不讀 `CI_PROJECT_ID`、`MRI_PROJECT_ID` 或任何 CI 的 branch 變數。沒有啟動專案時不註冊。註冊透過一個可以在測試中替換的函式進行。
- `MRI_REVIEW_ENRICHMENT=true`、`MRI_INCREMENTAL_REVIEW=true`、`MRI_REVIEW_DUMP_ENABLED=true`，或 `MRI_AI_LOG_DIR` 有設定時，啟動時各寫一則 Warn，說明該設定在 `mcp` 子指令下不生效。`mcp` 子指令不寫 AI 對話紀錄檔。

### S-01 真實子程序：stdout 每一行都是 JSON-RPC 訊息

- GIVEN 一個回應所有請求為 404 的假 GitLab HTTP server，`GITLAB_API_BASE` 指向它；`GITLAB_TOKEN` 與 AI key 設為測試用的假值；`MRI_MCP_BOT_USER_IDS=7`
- WHEN 以子程序執行 `mrinspect mcp`，依序送出 `initialize`、`notifications/initialized`、`tools/list`、一次 `review_mr` 的 `tools/call`，收到 `review_mr` 的回應之後才關閉 stdin
- THEN stdout 的每一行都能解析成含 `"jsonrpc":"2.0"` 的 JSON 物件；
  AND `review_mr` 的結果是工具錯誤，錯誤碼 `not_found`；
  AND stderr 至少有一行 log，而且不含 `GITLAB_TOKEN` 與 AI key 的假值；
  AND 子程序在 stdin 關閉後結束
- Test mapping: `cmd/mrinspect/mcp_stdio_test.go::TestMCP_StdoutCarriesOnlyProtocolFrames`
- Verification command: `go test ./cmd/mrinspect/ -run 'TestMCP_StdoutCarriesOnlyProtocolFrames' -count=1`

### S-02 成功的審查不寫 stdout，也不在工作目錄或 AI 紀錄目錄寫檔

- GIVEN in-memory transport 連上的 server，假 GitLab 與假 AI provider，`os.Stdout` 換成測試可讀的 pipe，工作目錄是空的暫存目錄，`MRI_AI_LOG_DIR` 指向另一個空的暫存目錄
- WHEN 呼叫一次成功的 `review_mr`
- THEN pipe 讀到 0 個位元組；
  AND 兩個暫存目錄內都沒有新檔案
- Test mapping: `internal/mcpserver/server_test.go::TestServer_SuccessfulReviewWritesNothingToStdout`
- Verification command: `go test ./internal/mcpserver/ -run 'TestServer_SuccessfulReviewWritesNothingToStdout' -count=1`

### S-03 設定不合法或查不到 token 使用者時不啟動

- GIVEN 下列每一種情況：`MRI_MCP_PROJECT_ID=abc`；`MRI_MCP_PROJECT_ID` 設為空字串；`MRI_MCP_RAG_REF` 設為空字串；`MRI_MCP_ALLOWED_PROJECTS=12,x`；`MRI_MCP_ALLOWED_PROJECTS` 設為空字串；`MRI_MCP_BOT_USER_IDS=0`；`MRI_MCP_BOT_USER_IDS=7,,8`；`MRI_MCP_BOT_USER_IDS` 沒設定而假 GitLab 查 token 使用者時回錯誤；`MRI_MCP_BOT_USER_IDS` 沒設定而假 GitLab 回傳的使用者 ID 為 0
- WHEN 建立 `mcp` 子指令的 server
- THEN 每一種都回傳錯誤；前七種的錯誤訊息含該變數的名稱；
  AND 每一種的錯誤訊息都不含 `GITLAB_TOKEN` 的值；
  AND `MRI_MCP_BOT_USER_IDS=7` 時建立成功，假 GitLab 查 token 使用者的呼叫數為 0；
  AND `MRI_REVIEW_ENRICHMENT=true`、`MRI_INCREMENTAL_REVIEW=true`、`MRI_REVIEW_DUMP_ENABLED=true`、`MRI_AI_LOG_DIR` 有值，加上其他合法設定時建立成功，並產生四則 Warn，各含其中一個變數的名稱
- Test mapping: `internal/mcpserver/config_test.go::TestConfig_InvalidStartupIsRejected`
- Verification command: `go test ./internal/mcpserver/ -run 'TestConfig_InvalidStartupIsRejected' -count=1`

### S-04 RAG 來源用 MCP 的設定註冊

- GIVEN `CI_PROJECT_ID=999`、`CI_MERGE_REQUEST_TARGET_BRANCH_NAME=develop`、`MRI_MCP_PROJECT_ID=100`、`MRI_MCP_RAG_REF=release`
- WHEN 建立 `mcp` 子指令的 server
- THEN 測試替換的註冊函式被呼叫一次，收到的專案 ID 是 `100`，artifact ref 是 `release`；
  AND 移除 `MRI_MCP_PROJECT_ID` 後另建一個 server，註冊函式沒有被呼叫
- Test mapping: `internal/mcpserver/config_test.go::TestConfig_RAGSourcesUseMCPSettings`
- Verification command: `go test ./internal/mcpserver/ -run 'TestConfig_RAGSourcesUseMCPSettings' -count=1`

## REQ-02 server 只提供三個唯讀工具

`tools/list` 回傳恰好三個工具：`review_mr`、`list_findings`、`review_history`。每個工具的 annotations 標示 `readOnlyHint=true`、`destructiveHint=false`。`review_mr` 標示 `openWorldHint=true`。每個工具的 description 都說明回傳內容是不受信任的資料。`review_mr` 的 description 另外說明它會呼叫 AI provider 並產生費用。

### S-05 工具清單

- GIVEN in-memory transport 連上的 server
- WHEN client 呼叫 `tools/list`
- THEN 工具名稱的集合恰等於 `review_mr`、`list_findings`、`review_history`；
  AND 三個工具的 `readOnlyHint` 都是 true，`destructiveHint` 都是 false；
  AND 三個 description 都含 `untrusted`；
  AND `review_mr` 的輸入 schema 把 `project_id` 與 `mr_iid` 列為必填，`mode` 不是必填
- Test mapping: `internal/mcpserver/server_test.go::TestServer_ListsThreeReadOnlyTools`
- Verification command: `go test ./internal/mcpserver/ -run 'TestServer_ListsThreeReadOnlyTools' -count=1`

## REQ-03 `review_mr` 審查一個 MR，但不寫 GitLab

輸入：

| 欄位 | 必填 | 規則 |
|---|---|---|
| `project_id` | 是 | 字串，非空，只含 ASCII 數字 |
| `mr_iid` | 是 | 正整數 |
| `mode` | 否 | `single`、`reflect`、`multi` 之一；省略時是 `single` |

輸入的型別不符合 schema（例如 `mr_iid` 給字串）時，由 MCP SDK 在進入工具之前拒絕；那種錯誤的文字不在本 spec 的錯誤碼範圍內。上表的規則由工具自己檢查，違反時回 `invalid_argument`。

審查流程與 CI 的跨 repo 路徑相同：diff 取自 GitLab API，照同一套規則縮減與驗證，以同一份 prompt 產生審查，審查文字照同一套規則清理。與 CI 不同的只有下列各點。

- **不做 CI 的啟動檢查。** 不檢查 CI 環境變數，也不做 GitLab 健康檢查。專案與 MR 來自工具的輸入。
- **不寫 GitLab。** 任何結果（成功或失敗）都不呼叫 `PostNote` 或 `UpdateNote`，包括 CI 路徑會貼錯誤 note 的情況。審查使用的 GitLab client 只提供讀取；寫入方法在型別上被換成回錯誤的實作。錯誤回報的貼文設定在 `mcp` 子指令下固定關閉。
- **一次只跑一個審查，最多 4 個等待。** 其他 `review_mr` 呼叫排隊等待。已有 1 個在跑、4 個在等時，再來的呼叫立刻回 `busy`，不排隊。等待中的呼叫被取消時，不開始審查，並寫一則 Info log。`list_findings` 與 `review_history` 不排隊。
- **時間上限 600 秒。** 從審查開始算起，等待時間不計入。超過時回 `timeout`。
- **取消與逾時優先。** 呼叫被取消或逾時之後，不論審查內部成功或回什麼錯誤，結果都是 `cancelled` 或 `timeout`，而且不留資料。client 取消的呼叫通常收不到回應；`cancelled` 是工具處理函式的回傳值。結果已存進記憶體之後才發現取消或逾時的，把該筆結果刪掉。
- **等審查實際停止才換下一個。** 逾時或取消後，要等這次審查的執行返回，下一個排隊的審查才開始。
- **RAG。** 被審專案等於啟動專案時使用 RAG；否則不使用。
- **enrichment、增量審查、審查內容 dump 與 AI 對話紀錄檔。** 一律不使用。審查期間不讀 MR 的 note。
- **`mode=multi`。** 只有被審專案等於啟動專案時接受；否則回 `invalid_argument`。
- **大小上限。** 最後要回傳的 `review_text`（清理之後）超過 900000 位元組時回 `review_failed`。讀 MR 資料或 diff 的單一回應超過 32 MiB（33554432 位元組）時回 `too_large`。
- **失敗不留資料。** 失敗的呼叫不產生 review id，也不占記憶體中的名額。
- **每次工具呼叫各自累積 log 統計。** 三個工具都一樣：一次呼叫的統計不含先前呼叫的事件，呼叫結束後不保留。每次 `review_mr` 結束時（不論成功或失敗）寫一則 Info log，帶這次呼叫自己的 `steps` 與 `apiCalls`。

成功時的輸出：

| 欄位 | 內容 |
|---|---|
| `review_id` | 新產生的 review id；不可預測，在 process 內不重複 |
| `project_id`、`mr_iid` | 輸入值 |
| `head_sha` | 審查開始時讀到的 MR head SHA |
| `mode` | 這次要求的模式 |
| `review_text` | 審查的 markdown。等於 `Reviewer.Run` 在非增量、跨 repo 設定下對同一份輸入會貼出的 note body，去掉 marker 行與 findings 區塊行 |
| `findings.available` | 這次審查有沒有取得 findings |
| `findings.partial`、`findings.count`、`findings.items` | 只在 `available` 為 true 時出現。`items` 每一項的欄位與 findings 區塊相同 |

`available` 為 false 時，輸出不得出現 `partial`、`count`、`items`。審查本身成功而 findings 不可用（例如模型沒有寫分隔行，或 multi 模式所有 lane 都失敗）不是錯誤。

回傳的字串都經過清理：

| 欄位 | 去掉的字元 |
|---|---|
| `review_text` | `\n`、`\t` 以外的控制字元；Unicode 格式字元（類別 Cf）；U+2028、U+2029 |
| `head_sha`、`items` 內的每個字串 | 上一列的全部，加上 `\n` 與 `\t` |

900000 位元組的上限在清理之後計算。`review_history` 回傳的字串規則同 `items`。

錯誤一律以工具錯誤回報。錯誤文字只含錯誤碼與 server 自己寫的說明，不含 GitLab 或 AI provider 的回應內容，不含 token。這條規則三個工具都適用。錯誤碼見 Decision tables「`review_mr` 的錯誤」。

### S-06 成功：回傳審查文字與 findings，GitLab 沒有被寫入

- GIVEN 假 GitLab 有一個 MR 與一份 diff，假 AI provider 回傳含一個 finding 的合法 single 回覆，沒有設定啟動專案
- WHEN 呼叫 `review_mr`，`mode` 省略
- THEN 結果不是工具錯誤；
  AND `review_id` 非空，`mode` 為 `single`，`head_sha` 等於假 GitLab 的 MR head SHA；
  AND `findings.available` 為 true，`findings.count` 為 1，`items[0]` 的 `title`、`severity`、`file` 等於模型回覆中的值；
  AND `review_text` 不含 `MRINSPECT-FINDINGS-JSON`，不含 `mrinspect:review`，不含 `mrinspect:findings`；
  AND 假 GitLab 記錄到的 `PostNote` 與 `UpdateNote` 呼叫數都是 0
- Test mapping: `internal/mcpserver/review_test.go::TestReviewMR_ReturnsTextAndFindingsWithoutPosting`
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewMR_ReturnsTextAndFindingsWithoutPosting' -count=1`

### S-07 失敗：依表格回錯誤碼，GitLab 沒有被寫入，不留資料

- GIVEN Decision tables「`review_mr` 的錯誤」中標示 S-07 的每一列所描述的情況；server 以測試用的短時間上限建立；`MRI_REVIEW_DUMP_ENABLED=true`；diff 與模型回覆各含一個獨特的標記字串（不放在 `#` 開頭的標題行）；記憶體中已有一份先前成功的審查
- WHEN 對每一列直接呼叫 `review_mr` 的工具處理函式
- THEN 回傳的是工具錯誤，文字以該列的錯誤碼加 `: ` 開頭；
  AND 文字不含 `GITLAB_TOKEN` 的值，不含假 GitLab 或假 AI provider 回應內容中的標記字串；
  AND 假 GitLab 記錄到的 `PostNote` 與 `UpdateNote` 呼叫數都是 0；
  AND 記憶體中的審查數仍是 1；
  AND 寫到 log 的內容不含 diff 與模型回覆的標記字串
- Test mapping: `internal/mcpserver/review_test.go::TestReviewMR_FailuresReturnCodesAndNeverPost`
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewMR_FailuresReturnCodesAndNeverPost' -count=1`

### S-08 findings 不可用時不回數量

- GIVEN 兩種情況：single 模式下假 AI provider 的回覆沒有分隔行；專案等於啟動專案、`mode=multi`，工作目錄有專案設定與至少一個啟用的 lane，模型有已知的 token 預算，每一個 lane 的 AI 呼叫都失敗
- WHEN 對每一種呼叫 `review_mr`，再以回傳的 review id 呼叫 `list_findings`
- THEN 兩次 `review_mr` 都不是工具錯誤，`findings.available` 為 false；
  AND `findings` 的 JSON 不含 `partial`、`count`、`items` 這三個 key；
  AND 兩次 `list_findings` 的 `status` 都是 `no_structured_data`，JSON 不含 `total_count` 與 `items`
- Test mapping: `internal/mcpserver/review_test.go::TestReviewMR_UnavailableFindingsCarryNoCount`
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewMR_UnavailableFindingsCarryNoCount' -count=1`

### S-09 一次只跑一個審查；等待中被取消的呼叫不開始

- GIVEN 一個測試用的 AI provider：第一次呼叫會停住，直到測試放行，而且不理會取消
- WHEN 直接呼叫 `review_mr` 的工具處理函式：第一個進行中時送出第二個與第三個；測試確認第二個與第三個都已在等待之後取消第二個；再取消第一個；然後放行 AI provider
- THEN 第二個的工具處理函式返回時，假 AI provider 沒有因為它而被呼叫，並有一則 Info log 記錄它在等待中被取消；
  AND 放行之前，第三個審查的 AI 呼叫數為 0；
  AND 放行之後，第一個的工具處理函式回 `cancelled`，第三個成功；
  AND 記憶體中只有第三個的結果；
  AND 第一個進行中時，`review_history` 的呼叫不用等它就回傳；
  AND 第 6 個同時到達的呼叫回 `busy`
- Test mapping: `internal/mcpserver/review_test.go::TestReviewMR_RunsOneAtATimeAndHonoursCancel`
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewMR_RunsOneAtATimeAndHonoursCancel' -count=1`

### S-10 RAG 只給啟動專案；enrichment 與增量審查不啟用

- GIVEN `MRI_MCP_PROJECT_ID=100`、`MRI_MCP_BOT_USER_IDS=7`、`MRI_REVIEW_ENRICHMENT=true`、`MRI_INCREMENTAL_REVIEW=true`，假的 RAG review path 會記錄被呼叫的次數，假 GitLab 的專案 100 與 200 各有一個 MR，專案 100 的 MR 上已有一則帶 state 行的審查 note
- WHEN 分別對專案 100 與專案 200 呼叫 `review_mr`，再對專案 200 以 `mode=multi` 呼叫一次
- THEN 審查專案 100 期間假 RAG review path 被呼叫至少一次；
  AND 審查專案 200 期間假 RAG review path 的呼叫數沒有增加；
  AND 前兩次審查中假 AI provider 的 `GenerateTurn` 呼叫數為 0；
  AND 審查專案 100 期間假 GitLab 列出 note 與查 token 使用者的呼叫數都是 0；
  AND 第三次呼叫回工具錯誤 `invalid_argument`，假 AI provider 沒有因為它而被呼叫
- Test mapping: `internal/mcpserver/review_test.go::TestReviewMR_RAGOnlyForStartupProjectAndNoEnrichment`
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewMR_RAGOnlyForStartupProjectAndNoEnrichment' -count=1`

### S-11 審查文字與 CI 貼出的相同

- GIVEN 同一組假 GitLab 與假 AI provider 輸入，其中模型有已知的 token 預算，diff 大到會觸發縮減，模型回覆含 `<script>` 字樣與一個 finding
- WHEN 一次以 `Reviewer.Run`（非增量、diff 取自 GitLab API）審查並取得貼出的 note body，另一次以 `review_mr` 審查
- THEN `review_mr` 的 `review_text` 等於 note body 去掉 marker 行與 findings 區塊行之後的內容；
  AND 兩次審查中假 AI provider 收到的 prompt 相同
- Test mapping: `internal/mcpserver/review_test.go::TestReviewMR_TextMatchesPostedNoteBody`
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewMR_TextMatchesPostedNoteBody' -count=1`

### S-21 每次呼叫的 log 統計互不累積

- GIVEN 同一個 server，使用真正的 GitLab client 連到假的 GitLab HTTP server，`MRI_MCP_BOT_USER_IDS=7`；假 HTTP server 與假 AI provider 對兩個 MR 給出相同數量的回應
- WHEN 依序呼叫 `review_mr`（第一個 MR）、`review_history`、`review_mr`（第二個 MR）
- THEN 第一次 `review_mr` 的完成 log 所記的 `apiCalls` 大於 0；
  AND 第二次 `review_mr` 的完成 log 所記的 `steps` 與 `apiCalls` 等於第一次的
- Test mapping: `internal/mcpserver/review_test.go::TestServer_LogStatisticsAreScopedPerCall`
- Verification command: `go test ./internal/mcpserver/ -run 'TestServer_LogStatisticsAreScopedPerCall' -count=1`

## REQ-04 審查結果留在記憶體，最多 32 份

每次成功的 `review_mr` 把結果存進記憶體。超過 32 份時丟掉最早存入的一份。以不存在或已被丟掉的 review id 查詢時回 `review_not_found`。

### S-12 第 33 份擠掉第 1 份

- GIVEN 連續存入 33 份審查結果
- WHEN 以第 1 份與第 2 份的 review id 查詢
- THEN 第 1 份查不到；
  AND 第 2 份查得到，內容等於存入時的內容；
  AND 33 個 review id 互不相同；
  AND 以第 1 份的 review id 呼叫 `list_findings` 回工具錯誤 `review_not_found`
- Test mapping: `internal/mcpserver/store_test.go::TestStore_KeepsNewest32`
- Verification command: `go test ./internal/mcpserver/ -run 'TestStore_KeepsNewest32' -count=1`

## REQ-05 `list_findings` 從記憶體或 MR 上最新的審查 note 取得 findings

輸入：

| 欄位 | 規則 |
|---|---|
| `review_id` | 與 `project_id`＋`mr_iid` 二擇一 |
| `project_id`、`mr_iid` | 規則同 REQ-03；兩個要一起給 |
| `severity` | 選填；`high`、`medium`、`low` 之一 |
| `file` | 選填；與 finding 的 `file` 完全相同才算符合 |

兩種來源都給、都沒給，或只給 `project_id` 與 `mr_iid` 其中一個時，回 `invalid_argument`。這項檢查先於允許清單。`severity` 不是三個值之一時回 `invalid_argument`。這個工具不呼叫 AI。

**來源是 review id：** 讀記憶體。找不到回 `review_not_found`。該次審查的 findings 不可用時，`status` 為 `no_structured_data`。

**來源是 MR：** 先檢查允許清單（REQ-07），再列出該 MR 的 note。GitLab client 讀到的 note 回應原始位元組累計超過 64 MiB 時停止讀取並回 `gitlab_error`；這需要在 GitLab client、它的介面與 `internal/testfake` 新增一個帶位元組上限的列 note 方法，既有的 `ListNotes` 不變。選出 note ID 最大的審查 note。沒有任何審查 note 時 `status` 為 `no_review_note`。有的話依下列順序讀 findings 區塊，第一個不符合的步驟決定 `reason`：

1. 把 body 切成行，每行去掉行尾的 `\r`，再去掉結尾的空白行，取最後一行。這一行不是 `<!-- mrinspect:findings v=<數字> <內容> -->` 的形式時，`reason` 為 `no_block`。
2. 這一行超過 findings 區塊的大小上限（262144 位元組）時，`reason` 為 `too_large`。
3. 版本不是 `1` 時，`reason` 為 `unsupported_version`。
4. 內容無法以 base64 解開時，`reason` 為 `bad_base64`。
5. 解開後不是合法的 JSON 時，`reason` 為 `invalid_json`。最外層不是物件、沒有 `findings` 陣列，或任何一個 finding 缺少非空字串的 `title` 或字串的 `severity` 時也一樣。

讀取成功後，字串的控制字元處理同 REQ-03，其餘內容照區塊原樣回傳。`severity` 不是 `high`、`medium`、`low` 的 finding 保留原值，只是不會符合任何 `severity` 篩選。

任何一步失敗時 `status` 為 `no_structured_data`，並寫一則 Warn，帶 `reason`。不解析 markdown。不用 `created_at == updated_at` 判斷任何事。

輸出：

| 欄位 | 內容 |
|---|---|
| `source` | `memory` 或 `note` |
| `status` | `ok`、`no_review_note`、`no_structured_data` |
| `note_id` | 來源是 note 且找到審查 note 時才有 |
| `partial`、`total_count`、`items` | 只在 `status` 為 `ok` 時出現。`total_count` 是篩選前的 finding 數；`items` 是篩選後的 findings，順序與來源相同 |

`status` 不是 `ok` 時，輸出不得出現 `partial`、`total_count`、`items`。

### S-13 讀 findings 區塊：依表格決定結果

- GIVEN Decision tables「findings 區塊的讀取」每一列所描述的 note body，作者是 bot 作者
- WHEN 以 `project_id`＋`mr_iid` 呼叫 `list_findings`
- THEN 每一列的 `status` 等於表格的值；
  AND `status` 為 `ok` 的列，`items` 等於表格「結果」欄描述的 findings；
  AND `status` 不是 `ok` 的列，結果的 JSON 不含 `partial`、`total_count`、`items` 這三個 key，並有一則 Warn 帶表格所列的 `reason`；
  AND 假 AI provider 沒有被呼叫
- Test mapping: `internal/mcpserver/findings_test.go::TestListFindings_DecodesBlockPerTable`
- Verification command: `go test ./internal/mcpserver/ -run 'TestListFindings_DecodesBlockPerTable' -count=1`

### S-14 只認 bot 作者貼的審查 note

- GIVEN bot 使用者 ID 集合是 7 與 8；MR 上依 note ID 由小到大有：作者 7 的審查 note（1 個 finding，貼出後被編輯過）、作者 8 的一般留言（第一行不是 marker）、作者 9 的偽造 note（第一行是 marker，區塊內有 3 個 finding）
- WHEN 以 `project_id`＋`mr_iid` 呼叫 `list_findings`
- THEN `status` 為 `ok`，`total_count` 為 1，`note_id` 是作者 7 那一則；
  AND bot 使用者 ID 集合是空的 server 對同一個 MR 讀 note 時，不採信任何一則 note，也不向 GitLab 查 token 使用者（`New` 不接受空的集合；這個 server 是測試直接組出來的）
- Test mapping: `internal/mcpserver/findings_test.go::TestListFindings_TrustsOnlyBotAuthors`
- Verification command: `go test ./internal/mcpserver/ -run 'TestListFindings_TrustsOnlyBotAuthors' -count=1`

### S-15 來源二擇一與篩選

- GIVEN 記憶體中有一份含 3 個 finding 的審查：`high`／`a.go`、`low`／`a.go`、`high`／`b.go`；`MRI_MCP_ALLOWED_PROJECTS=100`
- WHEN 分別以 `severity=high`、`file=a.go`、兩者同時、`severity=bogus`、同時給 `review_id` 與 `project_id=200`＋`mr_iid`、什麼來源都不給、只給 `project_id` 來呼叫 `list_findings`
- THEN 前三次的 `items` 數量依序是 2、2、1，`total_count` 都是 3，`source` 都是 `memory`；
  AND 後四次都回工具錯誤 `invalid_argument`
- Test mapping: `internal/mcpserver/findings_test.go::TestListFindings_SourceAndFilters`
- Verification command: `go test ./internal/mcpserver/ -run 'TestListFindings_SourceAndFilters' -count=1`

## REQ-06 `review_history` 列出一個 MR 的審查 note

輸入 `project_id` 與 `mr_iid`，規則同 REQ-03。先檢查允許清單（REQ-07）。這個工具不呼叫 AI。

輸出 `entries`，包含該 MR 的每一則審查 note，依 note ID 由大到小排列。每一筆：

| 欄位 | 內容 |
|---|---|
| `note_id`、`created_at`、`updated_at` | 來自 GitLab |
| `state` | body 的第 2 行去掉行尾 `\r` 後能被 `ParseState` 解析時，是 `sha`、`base`、`mode`、`round`；否則是 null。編輯過的 note 不排除 |
| `findings_status` | `ok` 或 `no_structured_data`，判斷規則同 REQ-05 |
| `findings_count`、`partial` | 只在 `findings_status` 為 `ok` 時出現 |

沒有任何審查 note 時 `entries` 是空陣列，不是錯誤。note 回應的大小上限同 REQ-05。

### S-16 增量與非增量 note 混合

- GIVEN bot 作者在一個 MR 上依 note ID 由小到大有三則審查 note：note A 帶 state 行（round 1）與 2 個 finding 的區塊；note B 帶 state 行（round 2）但沒有區塊；note C 沒有 state 行但有 0 個 finding 的區塊。另有一則非 bot 作者、第一行是 marker 的 note
- WHEN 呼叫 `review_history`
- THEN `entries` 有 3 筆，順序是 C、B、A；
  AND A 的 `state.round` 為 1，`findings_status` 為 `ok`，`findings_count` 為 2；
  AND B 的 `state.round` 為 2，`findings_status` 為 `no_structured_data`，該筆的 JSON 不含 `findings_count` 與 `partial`；
  AND C 的 `state` 為 null，`findings_status` 為 `ok`，`findings_count` 為 0
- Test mapping: `internal/mcpserver/history_test.go::TestReviewHistory_ListsBotReviewNotes`
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewHistory_ListsBotReviewNotes' -count=1`

### S-17 沒有 note，以及讀 note 失敗

- GIVEN 一個沒有任何 note 的 MR；另一個 MR 在假 GitLab 列出 note 時回錯誤（不帶 HTTP 狀態碼，訊息含一個獨特的標記字串）；第三個 MR 列出 note 時回 404，回應內容含同一個標記字串；第四個 MR 的 note 回應累計超過大小上限（測試以較小的上限建立 server）
- WHEN 分別呼叫 `review_history`，再對後三個 MR 以 `project_id`＋`mr_iid` 呼叫 `list_findings`
- THEN 第一個 MR 回傳空的 `entries`，結果不是工具錯誤；
  AND 第二個 MR 的兩個工具都回工具錯誤 `gitlab_error`；
  AND 第三個 MR 的兩個工具都回工具錯誤 `not_found`；
  AND 第四個 MR 的兩個工具都回工具錯誤 `gitlab_error`；
  AND 所有工具錯誤的文字都不含標記字串
- Test mapping: `internal/mcpserver/history_test.go::TestReviewHistory_EmptyAndGitLabFailures`
- Verification command: `go test ./internal/mcpserver/ -run 'TestReviewHistory_EmptyAndGitLabFailures' -count=1`

## REQ-07 允許清單管三個工具

設定了 `MRI_MCP_ALLOWED_PROJECTS` 時，三個工具只要輸入帶 `project_id`，而且它不在清單內，就回 `project_not_allowed`，而且不對 GitLab 或 AI provider 發出任何呼叫。只以 `review_id` 呼叫 `list_findings` 不受這條限制：那份結果產生時已經檢查過。沒有設定時不限制。

### S-18 清單外的專案被拒絕，而且沒有任何對外呼叫

- GIVEN `MRI_MCP_ALLOWED_PROJECTS=100,101`
- WHEN 以 `project_id=200` 分別呼叫 `review_mr`、`list_findings`、`review_history`，再以 `project_id=101` 呼叫 `review_history`
- THEN 前三次都回工具錯誤 `project_not_allowed`；
  AND 這三次期間假 GitLab 與假 AI provider 記錄到的呼叫數都是 0；
  AND 第四次不是工具錯誤
- Test mapping: `internal/mcpserver/server_test.go::TestServer_AllowlistGatesEveryTool`
- Verification command: `go test ./internal/mcpserver/ -run 'TestServer_AllowlistGatesEveryTool' -count=1`

## REQ-08 GitLab client 的錯誤帶 HTTP 狀態碼

GitLab client 因為 HTTP 狀態碼 400 以上的回應而回傳的錯誤，必須能讓呼叫端以 `errors.As` 取得 HTTP 狀態碼。這包括重試用盡的情況：取得的是最後一次回應的狀態碼。既有錯誤的 `Error()` 字串不變。重試次數與條件不變。沒有收到 HTTP 回應的錯誤（例如連線失敗、分頁上限）不帶狀態碼。

### S-19 取得狀態碼，訊息不變

- GIVEN 假 GitLab HTTP server 分別回 404、403、每次都回 500；client 以測試用的短重試間隔建立
- WHEN 分別呼叫 GitLab client 讀取 MR 與列出 note
- THEN 兩個呼叫的三種錯誤都能以 `errors.As` 取得對應的狀態碼 404、403、500；
  AND 讀取 MR 時 404 的 `Error()` 字串含 `gitlab API error 404: `；
  AND 每一種錯誤的 `Error()` 字串與本 change 之前對同一回應產生的字串相同
- Test mapping: `internal/gitlab/client_status_test.go::TestClient_ErrorsExposeHTTPStatus`
- Verification command: `go test ./internal/gitlab/ -run 'TestClient_ErrorsExposeHTTPStatus' -count=1`

## REQ-09 專案設定資料夾的讀取限制

專案設定資料夾的位置由 `PROJECTS_DIR` 決定，預設是工作目錄下的 `projects`。專案設定、lane 設定與範本、RAG 資源都從同一個資料夾讀。

- **不離開資料夾。** 每個要讀的路徑先解開 symlink，結果必須仍在資料夾內。相對路徑的 `PROJECTS_DIR` 解開後必須仍在工作目錄內；絕對路徑的 `PROJECTS_DIR` 由操作者指定，視為可信任。
- **`PROJECTS_DIR` 不是預設值時，宣告的路徑要以 `projects/` 開頭。** 這個前綴對應到 `PROJECTS_DIR`；其他寫法的路徑被拒絕。`PROJECTS_DIR` 是絕對路徑時，工作目錄下的設定檔、範本與資源都不會被讀。
- **檔名要與磁碟上的相同。** 路徑的每一段必須與所在目錄列出的名稱逐位元組相同。在不分大小寫的檔案系統上，`SECRETS.yaml` 或 `ſecrets.yaml` 不能用來讀 `secrets.yaml`。
- **隱藏檔與敏感檔不讀。** 路徑任何一段以 `.` 開頭，或檔名符合黑名單時拒絕。黑名單不分大小寫，與 RAG 匯入用的是同一份。
- **識別字限制字元。** lane ID 與資源集名稱必須符合 `^[a-z0-9][a-z0-9_-]{0,63}$`；系統名稱與 service type 不得含路徑分隔或 `..`。不符合時整份設定載入失敗。
- **失敗時的回傳內容是固定文字。** 被拒絕的路徑只以固定文字與數量出現在降級說明；檔名與原因寫在 stderr 的 log。lane 失敗的原因也是固定文字，不含 AI provider 的錯誤內容。
- **資料夾不可用時退回 single。** 資料夾不存在、離開了允許的範圍或無法讀取時，`mode=multi` 改用 single 審查，降級說明是 `lanes configuration could not be loaded`。

### S-22 工作目錄的檔案進不了 prompt

- GIVEN 一個工作目錄，其 `projects` 內的設定宣告了下列路徑：指到資料夾外的 symlink、`../` 路徑、`.env`、`.git/config`、`credentials.json`、以 `ſecrets.yaml` 讀 `secrets.yaml`，以及一個正常的文件
- WHEN 以 `mode=multi` 審查啟動專案
- THEN 送給 AI 的 prompt 含正常文件的內容；
  AND 不含其他任何一個檔案的內容；
  AND `review_text` 不含任何被拒絕的檔名，只含固定文字與數量
- Test mapping: `internal/ragwire/sensitive_test.go::TestFullLoaderSkipsSensitiveFiles`
- Verification command: `go test -race ./internal/pathconfine/ ./internal/ragwire/ ./internal/lane/ ./internal/rag/resources/`

### S-23 操作者指定絕對路徑時，工作目錄的設定不被讀

- GIVEN `PROJECTS_DIR` 是一個絕對路徑，該資料夾與工作目錄的 `projects` 各有一份 lane 設定、範本與資源，內容不同
- WHEN 組出 lane 的 prompt
- THEN prompt 只含 `PROJECTS_DIR` 那一份的內容；
  AND 不以 `projects/` 開頭的宣告路徑被拒絕
- Test mapping: `internal/ragwire/projects_dir_test.go::TestAbsoluteProjectsDirIsTheOnlyRoot`
- Verification command: `go test -race ./internal/ragwire/ ./internal/lane/ ./internal/rag/resources/`

### S-24 憑證不出現在 log

- GIVEN GitLab 與 AI provider 的錯誤回應內容含 `GITLAB_TOKEN` 與 AI key 的值
- WHEN `review_mr` 失敗並寫出 log
- THEN stderr 與 stdout 都不含這兩個值；
  AND 出現的位置是 `[redacted]`
- Test mapping: `internal/mcpserver/redaction_test.go::TestReviewMR_LogRedactsCredentials`
- Verification command: `go test -race ./internal/logger/ ./internal/mcpserver/ ./cmd/mrinspect/`

### S-25 重導向到其他主機時不帶 token

- GIVEN GitLab API 回一個指到不同 scheme、主機或 port 的重導向
- WHEN client 跟著重導向
- THEN 後續請求不帶 `PRIVATE-TOKEN` 標頭
- Test mapping: `internal/gitlab/redirect_test.go::TestClient_CrossHostRedirectDropsToken`
- Verification command: `go test -race ./internal/gitlab/`

## Decision tables

### `review_mr` 的錯誤

由上而下，第一個符合的列決定錯誤碼。

| 情況 | 錯誤碼 | Scenario |
|---|---|---|
| `project_id` 是空字串，或含 ASCII 數字以外的字元 | `invalid_argument` | S-07 |
| `mr_iid` 為 0 或負數 | `invalid_argument` | S-07 |
| `mode` 不是三個合法值之一 | `invalid_argument` | S-07 |
| `project_id` 不在允許清單 | `project_not_allowed` | S-18 |
| `mode=multi`，被審專案不是啟動專案 | `invalid_argument` | S-10 |
| 已有 1 個審查在跑、4 個在等 | `busy` | S-09 |
| 等待中，呼叫被取消 | `cancelled` | S-09 |
| 審查進行中，呼叫被取消 | `cancelled` | S-07 |
| 審查開始後超過時間上限 | `timeout` | S-07 |
| GitLab 回 404 | `not_found` | S-07 |
| GitLab 回 401 或 403 | `forbidden` | S-07 |
| GitLab 回其他 400 以上的狀態碼、沒有收到 HTTP 回應，或回應內容無法解析 | `gitlab_error` | S-07 |
| 讀 MR 資料或 diff 的單一回應超過 32 MiB | `too_large` | S-07 |
| MR 資料未通過既有的 MR 驗證 | `invalid_mr` | S-07 |
| diff 未通過既有的 diff 驗證（空的、太大、檔案太多、沒有支援的檔案），或縮減後仍放不進 prompt 預算 | `diff_rejected` | S-07 |
| AI provider 的所有嘗試都失敗，或審查內容在重試後仍未通過驗證 | `review_failed` | S-07 |
| 清理後的審查文字超過 900000 位元組 | `review_failed` | S-07 |
| 以上都不符合的其他失敗 | `internal_error` | S-07 |

`list_findings` 與 `review_history` 讀 GitLab 失敗時，用同一組 `not_found`、`forbidden`、`gitlab_error`。

### findings 區塊的讀取

| 審查 note 的 body | `status` | 結果或 `reason` | Scenario |
|---|---|---|---|
| 最後一行是合法區塊，2 個 finding | `ok` | 與寫入時相同的 2 個 finding | S-13 |
| 同上，每行結尾是 `\r\n` | `ok` | 與寫入時相同 | S-13 |
| 合法區塊之後還有兩個空白行 | `ok` | 與寫入時相同 | S-13 |
| 合法區塊，findings 是空陣列 | `ok` | 0 個 finding | S-13 |
| 合法區塊，120 個 finding | `ok` | 120 個 finding | S-13 |
| 合法區塊，一個 finding 的 `severity` 是 `urgent` | `ok` | `severity` 仍是 `urgent` | S-13 |
| body 每行結尾是 `\r\n`，合法區塊之後還有兩個空白行 | `ok` | 與寫入時相同 | S-13 |
| 沒有區塊行 | `no_structured_data` | `no_block` | S-13 |
| 區塊行不是最後一個非空白行 | `no_structured_data` | `no_block` | S-13 |
| 區塊行超過 262144 位元組 | `no_structured_data` | `too_large` | S-13 |
| 版本是 `v=2` | `no_structured_data` | `unsupported_version` | S-13 |
| base64 無法解開 | `no_structured_data` | `bad_base64` | S-13 |
| 解開後不是合法 JSON | `no_structured_data` | `invalid_json` | S-13 |
| 解開後是合法 JSON，但一個 finding 沒有 `title` | `no_structured_data` | `invalid_json` | S-13 |

## Manual verification

### S-20 掛進真實的 MCP client，對真實 MR 各呼叫一次

- GIVEN 本機有 `GITLAB_TOKEN` 與 AI key，一個至少有一則 CI 審查 note 的真實 MR，`MRI_MCP_BOT_USER_IDS` 設為 CI bot 的使用者 ID
- WHEN 把 `mrinspect mcp` 設定成一個 MCP client 的 stdio server，依序呼叫 `review_history`、`list_findings`（以 MR 為來源）、`review_mr`、`list_findings`（以剛拿到的 review id 為來源）
- THEN 人工確認：client 列出三個工具；
  AND `review_history` 的筆數與 MR 頁面上的審查 note 數相同；
  AND `list_findings` 的 findings 與最新一則審查 note 的可見表格一致；
  AND `review_mr` 回傳審查文字與 findings，MR 頁面上沒有出現新的 note，也沒有既有 note 被修改；
  AND client 沒有回報任何協定解析錯誤
- Test mapping: manual
- Verification command: `./bin/mrinspect mcp`

## D5 deferred（明列，不進 v1）

- `review_mr` 使用 enrichment（需要先確認工作目錄的 HEAD 等於 MR 的 head SHA）。
- 啟動專案以外的專案使用 RAG；依 MR 的 target branch 選 RAG ref；RAG store 開啟失敗後重試。
- 每個專案各自的 service 設定。
- 經 MCP 做增量審查。
- 可設定的時間上限；可設定的預設模式。
- findings 區塊綁定專案、MR 與 SHA，或加上簽章。
- 審查期間偵測 MR 被更新。
- HTTP transport。
- 本機儲存審查歷史；審查結果跨重啟保留。
- 從沒有區塊的舊 note 解析 markdown 表格。
- 以 `group/project` 路徑指定專案。
- 讀取超過 2000 則 note 或 note 回應超過 64 MiB 的 MR。
- 依檔案路徑前綴或 glob 篩選 findings；`review_history` 的筆數上限。
- 每個專案或每段時間的 `review_mr` 次數上限。
- stderr log 過濾 GitLab 與 AI provider 的回應內容。

## Requirements Checklist

- [ ] `mrinspect mcp` 以 stdio 啟動，stdout 只有協定訊息（REQ-01）
- [ ] 三個工具，全部唯讀（REQ-02）
- [ ] `review_mr` 只回傳、不貼 note，失敗路徑也不貼（REQ-03）
- [ ] `review_mr` 回傳結構化 findings 與 markdown 兩者（REQ-03）
- [ ] RAG 只給啟動專案；enrichment 第一版關掉（REQ-01、REQ-03）
- [ ] `list_findings` 支援兩種來源：本 server 剛審的結果，以及 MR 上既有的審查 note（REQ-05）
- [ ] 審查歷史只讀 GitLab notes，不加本機儲存（REQ-06）
- [ ] 以設定的 bot 使用者 ID 認定審查 note；沒設定時用 token 本人（REQ-01、REQ-05、REQ-06）
- [ ] 允許清單為選填，設定後管三個工具（REQ-07）
- [ ] findings 不可用或沒有區塊時回報「未知」，不回報零個 finding（REQ-03、REQ-05、REQ-06）
- [ ] 逾時、取消、AI 失敗、GitLab 404／403 各有明確錯誤碼（REQ-03、REQ-08）
- [x] 在不受信任的 checkout 裡啟動時，checkout 的檔案不會把憑證或任意文字帶給模型或呼叫端

## Rejected options

- **`review_mr` 貼 note。** 使用者決定只回傳。貼 note 是 CI 的工作；agent 觸發的寫入風險較高。
- **RAG 與 enrichment 全部關掉，或 server 只服務一個專案。** 使用者選擇「只給啟動專案」。
- **enrichment 在工作目錄 HEAD 等於 MR head 時啟用。** 多一段比對邏輯，而且工作目錄有未 commit 的修改時仍會讀到不一致的內容。延後。
- **只看 marker 認定審查 note。** 任何 MR 參與者都能偽造帶 findings 區塊的 note。
- **沒設定 bot 使用者 ID 就讓兩個工具報錯。** 使用者選擇退回 token 本人的 ID。
- **強制允許清單，或完全不限制。** 使用者選擇選填的允許清單。
- **從正式程式呼叫 `RunForEval`。** 它跳過 diff 抓取、縮減與清理，審查結果會與 CI 不同。
- **解析舊 note 的 markdown 表格。** 格式不是契約，解析結果不可靠。
- **本機儲存審查歷史。** 使用者決定只讀 GitLab notes。
- **允許多個審查同時進行。** reviewer 之外還有 process 層級的狀態；同時進行也讓費用難以預期。
- **`list_findings` 只支援 MR 來源。** 使用者決定兩種來源都支援。
- **省略 `mode` 時沿用 `MRI_REVIEW_MODE`。** CI 的 reflect 來自另一個變數，而且預設為 multi 時其他專案每次都會失敗。固定用 `single` 最容易預期。
- **讀回區塊時套用 `lane.Parse` 的上限，或另訂 finding 數量與字串長度上限。** `lane.Parse` 的上限是每個 lane 50 個，multi 模式的真實 note 會超過；另訂的上限只是把區塊既有的位元組上限換個單位再限一次。
- **可設定的時間上限；輸出加 `untrusted` 與 `rag_enabled` 欄位；`review_history` 最多 100 筆；獨立的 `mode_not_supported` 錯誤碼；區分 `ai_failed` 與 `review_failed`。** 抗辯後刪除：固定值帶不出資訊，或呼叫端的處理方式相同。

## Adjudications

抗辯三輪。席位：正確性（elf-archer）、安全與失效模式（orc-saboteur；第一、二輪由 Codex 執行，第三輪 Codex 額度用盡，改由 Claude 執行）、精簡（hobbit-gardener）。

| 輪次 | 正確性 | 安全 | 精簡 | 結果 |
|---|---|---|---|---|
| 1 | REFUTED（6 個 blocker） | REFUTED（4 個 blocker） | SURVIVED | 1/3，擋下 |
| 2 | REFUTED（1 個 blocker） | REFUTED（2 個 blocker） | SURVIVED | 1/3，擋下 |
| 3 | SURVIVED | SURVIVED | SURVIVED | 3/3，通過 |

- REQ-01：REFUTED → 修訂。新增啟動時查 token 使用者與查不到就不啟動；RAG 註冊改用 MCP 的設定；`MRI_REVIEW_DUMP_ENABLED` 與 `MRI_AI_LOG_DIR` 在 `mcp` 子指令下不生效；S-01 補上假 AI key、`notifications/initialized` 與關閉 stdin 的時機。
- REQ-02：SURVIVED。
- REQ-03：REFUTED → 修訂。不做 CI 啟動檢查；省略 `mode` 固定為 `single`；findings 不可用時不回數量；錯誤表補上 `invalid_mr`、`diff_rejected`、`internal_error` 並訂出順序；`ai_failed` 併入 `review_failed`；取消與逾時優先；審查文字上限 900000 位元組；每次呼叫各自累積 log 統計；刪除 `untrusted`、`rag_enabled` 與可設定的時間上限。
- REQ-04：SURVIVED。
- REQ-05：REFUTED → 修訂。不套用 `lane.Parse` 的上限，也不另訂數量與長度上限；訂出檢查順序與區塊的最低結構；note 回應上限 64 MiB。
- REQ-06：REFUTED → 修訂。state 行改為對第 2 行套用 `ParseState`；刪除 100 筆上限。
- REQ-07：SURVIVED。
- REQ-08：REFUTED → 修訂。重試用盡時也要帶狀態碼；測試涵蓋列 note 的路徑；不再要求錯誤字串以固定文字開頭。
- 安全審查（eagle 加三席抗辯）：0/3 SURVIVED → 新增 REQ-09，修訂 REQ-01、REQ-03 與已知限制。之後 eagle 重驗 6 輪，最後兩輪 CONFIRMED。

作者接受、未修的項目（都已寫進「已知限制」）：stderr 的 log 可能含上游錯誤回應；`head_sha` 可能與 diff 不一致；bot 作者名下的 note 內容一律採信；讀 MR 與 diff 的回應沒有位元組上限；`invalid_mr` 與 `diff_rejected` 維持兩個錯誤碼。 其中「讀 MR 與 diff 的回應沒有位元組上限」已在之後的安全審查修正，見 REQ-03 的大小上限。

未驗證：MCP Go SDK v1.9.1 的行為（同時處理多個工具呼叫、取消的傳遞、handler panic 的處理）只來自文件摘要，SDK 尚未加入本 repo。tasks 的第一個 `[INFRA]` 任務必須先以 in-memory transport 編譯並跑通一次 `tools/list`。
