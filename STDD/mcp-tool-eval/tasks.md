---
language: zh-TW
---

# tasks — mcp-tool-eval

依 test file 分組，一個 test file 一個 task。順序即執行順序，後一個 task 依賴前面的（見「Task 依賴」）。

所有測試指令全機同時只跑一個（go test、build、lint、docker 都算）。測試一律用假的 provider 與假的憑證，不送任何真實請求。非測試程式不得出現 `.ID == "`（`make lint-lane-ids` 會擋）。

## T1 `[x]` `S-03` [MODIFY] `OmitHint`：三個 provider 可以不加提示句

- 檔案：`internal/ai/turn.go`（`TurnRequest`）、`internal/ai/anthropic.go`（`GenerateTurn`）、`internal/ai/gemini.go`（`GenerateTurn`）、`internal/ai/openai.go`（`GenerateTurn`）、`internal/ai/turn_test.go`（加測試）
- RED：`TestTurn_OmitHint`（REQ-02 / S-03）：沿用同檔既有三個 provider 的測試伺服器寫法，各送兩個帶工具定義的第一輪請求。`OmitHint=true` 時請求內容不含 `HintSentence`；不設時 prompt 以 `HintSentence` 結尾。stub：`TurnRequest` 加上 `OmitHint bool` 欄位，provider 尚未讀它。
- GREEN：三個 provider 在 `OmitHint` 為 true 時跳過附加提示句。
- REFACTOR：SOLID＋DRY 檢查。三處的判斷寫法一致。
- Spec re-check：`/stdd-lint`；`go test ./internal/ai/ ./internal/enrich/ -count=1` 全綠。
- Verification command: `go test ./internal/ai/ -run 'TestTurn_OmitHint' -count=1 -v`

## T2 `[x]` `S-16` [MODIFY] 關閉重試後一次只有一個 HTTP 請求

- 檔案：`internal/config/config.go`（`APIConfig`）、`internal/ai/anthropic.go`（新選項 `WithAnthropicMaxRetries`）、`internal/ai/provider.go`（`newProvider`）、`internal/ai/single_attempt_test.go`（NEW），以及既有呼叫 `newProvider` 的測試檔
- RED：`TestProvider_SingleAttemptSendsOneRequest`（REQ-02 / S-16）：三個 provider 經同 package 的 `newProvider` 建立，以 `providerSeams` 傳入各自的 base URL 與 HTTP client 選項，各接一個每次都回 429 並計數的測試伺服器；設定 `RetryAttempts = 1`、`DisableSDKRetry = true` 時每個伺服器恰好收到 1 個請求；另測 Anthropic 在 `DisableSDKRetry = false`（其餘相同）時收到多於 1 個請求。重試的等待時間在測試內設成最小值。stub：`APIConfig` 加上 `DisableSDKRetry bool` 欄位；`newProvider` 改收 `providerSeams`（三組選項都會傳給對應的 provider）並改寫既有呼叫端；`newProvider` 尚未讀 `DisableSDKRetry`。
- GREEN：加上 `WithAnthropicMaxRetries`；`newProvider` 在 `cfg.API.DisableSDKRetry` 為 true 時對 Anthropic 傳入 `WithAnthropicMaxRetries(0)`。欄位不綁環境變數。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`；`go test ./internal/ai/ ./internal/config/ -count=1` 全綠。
- Verification command: `go test ./internal/ai/ -run 'TestProvider_SingleAttemptSendsOneRequest' -count=1 -v`

## T3 `[x]` `S-04` [NEW] `mcpserver.ToolDefinitions`

- 檔案：`internal/mcpserver/tooldefs.go`（NEW）、`internal/mcpserver/tooldefs_test.go`（NEW）
- RED：`TestToolDefinitions_NoExternalDeps`（REQ-02 / S-04）：不設任何環境變數，呼叫後得到三個工具，名稱依序是 `list_findings`、`review_history`、`review_mr`；說明非空；輸入 schema 是合法的 JSON 物件。stub：回傳 `nil, nil` 的 `ToolDefinitions` 與 `ToolDefinition` 型別。
- GREEN：依 design-be.md「`ToolDefinitions` 的步驟」實作。
- REFACTOR：SOLID＋DRY 檢查。函式結束前連線已關閉、goroutine 已結束。
- Spec re-check：`/stdd-lint`；`go test ./internal/mcpserver/ -count=1` 全綠。
- Verification command: `go test ./internal/mcpserver/ -run 'TestToolDefinitions_NoExternalDeps' -count=1 -v`

## T4 `[x]` `S-06` [NEW] 計分

- 檔案：`internal/toolselecteval/score.go`（NEW）、`internal/toolselecteval/score_test.go`（NEW）、`internal/toolselecteval/prompts.go`（NEW，只放 `Question` 型別）、`internal/toolselecteval/state.go`（NEW，只放 `Record` 型別與它的 json tag）
- RED：`TestScore_DecisionTable`（REQ-03 / S-06）：spec S-06 列出的十二種情況，表格式測試。stub：回傳零值的 `Score`。
- GREEN：依 design-be.md「計分」實作。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/toolselecteval/ -run 'TestScore_DecisionTable' -count=1 -v`

## T5 `[x]` `S-10,S-11,S-12` [NEW] 報告

- 檔案：`internal/toolselecteval/report.go`（NEW）、`internal/toolselecteval/report_test.go`（NEW）、`internal/toolselecteval/options.go`（NEW，只放 `Options` 型別）、`internal/toolselecteval/run.go`（NEW，只放 `Slot`、`Result` 型別與 `Incomplete`）；`Header` 型別放 `report.go`
- RED：`TestReport_Numbers`（REQ-05 / S-10）、`TestReport_IncompleteDoesNotOverwrite`（REQ-05 / S-11）、`TestReport_DiscriminationVerdicts`（REQ-06 / S-12）。測試直接建立 `Slot`，不經過 `Run`。S-10 另外確認表頭含產生時間（UTC）、provider、模型、每題次數、工具定義雜湊、題數。stub：回傳空字串的 `BuildReport` 與不做事的 `WriteReport`。
- GREEN：依 design-be.md「報告」實作。
- REFACTOR：SOLID＋DRY 檢查。整體、分組、逐題三處的命中率格式只留一個函式。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/toolselecteval/ -run 'TestReport_Numbers|TestReport_IncompleteDoesNotOverwrite|TestReport_DiscriminationVerdicts' -count=1 -v`

## T6 `[x]` `S-02,S-05` [NEW] `Run`：送請求、間隔、完成的定義、停止規則

- 檔案：`internal/toolselecteval/run.go`（加 `Run`、`Deps`）、`internal/toolselecteval/run_test.go`（NEW）、`internal/toolselecteval/state.go`（加 `requestHash`、`appendRecord`、匯出的 `ToolsHash`）
- RED：`TestRun_SendsServerToolDefinitions`（REQ-02 / S-02）、`TestRun_PacingNoRetryAndEmptyResponses`（REQ-02 / S-05）。假 provider 實作 `ai.TurnProvider` 並記錄每個請求；時鐘與 `Sleep` 用注入的假函式，`Sleep` 把假時鐘往前推。S-05 另外確認參數文字超過 8 KiB 時，狀態檔那一行的參數長度是 8 KiB。stub：回傳零值的 `Run`。
- GREEN：依 design-be.md「`Run` 的步驟」實作第 1、2、4、5 步，含停止規則與 8 KiB 截斷（這個 task 還不讀狀態檔）。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/toolselecteval/ -run 'TestRun_SendsServerToolDefinitions|TestRun_PacingNoRetryAndEmptyResponses' -count=1 -v`

## T7 `[x]` `S-07,S-08,S-09` [NEW] 狀態檔：接著跑、壞掉的行

- 檔案：`internal/toolselecteval/state.go`（加 `loadState`）、`internal/toolselecteval/run.go`（`Run` 加上讀狀態）、`internal/toolselecteval/state_test.go`（NEW）
- RED：`TestState_ResumeAndStopRule`（REQ-04 / S-07）、`TestState_WhatInvalidatesResults`（REQ-04 / S-08）、`TestState_CorruptLinesRawArgsAndNoKey`（REQ-04 / S-09）。S-09 的假憑證用不帶真實 provider 前綴的字串；log 用寫進 buffer 的 logger 加上既有的遮蔽 writer，報告用 `BuildReport` 的輸出。stub：回傳空結果的 `loadState`。
- GREEN：依 design-be.md「`Run` 的步驟」補上第 3 步；`appendRecord` 補上附加前補換行。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`；`go test ./internal/toolselecteval/ -count=1` 全綠。
- Verification command: `go test ./internal/toolselecteval/ -run 'TestState_ResumeAndStopRule|TestState_WhatInvalidatesResults|TestState_CorruptLinesRawArgsAndNoKey' -count=1 -v`

## T8 `[x]` `S-13,S-14` [NEW] 題庫與載入檢查

- 檔案：`internal/toolselecteval/prompts.go`（加 `LoadQuestions`）、`internal/toolselecteval/prompts_test.go`（NEW）、`eval/tool-prompts.yaml`（NEW）
- RED：`TestPrompts_ShippedSetComposition`（REQ-07 / S-13）、`TestPrompts_InvalidSetsAreRejected`（REQ-07 / S-14）。S-14 的「假 provider 沒有被呼叫」：測試用一個小的輔助函式依序呼叫 `LoadQuestions` 與 `Run`，確認載入失敗時假 provider 的呼叫次數是 0。stub：回傳 `nil, nil` 的 `LoadQuestions`；`eval/tool-prompts.yaml` 在 RED 階段只有一題，讓 S-13 因為題數不對而失敗。
- GREEN：實作載入檢查（大小上限、`KnownFields(true)` 拒絕未知欄位、REQ-03 的欄位規則、`args` 名稱與型別對照輸入 schema）；寫滿 24 題，符合 spec REQ-07 的組成規則。YAML 解析用 `gopkg.in/yaml.v3`，不加新的相依。題目的專案 ID 與 MR 編號用虛構的數字，不出現任何真實的專案、主機或人名。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/toolselecteval/ -run 'TestPrompts_ShippedSetComposition|TestPrompts_InvalidSetsAreRejected' -count=1 -v`

## T9 `[x]` `S-01` [NEW] 旗標解析與 `main.go` 接線

- 檔案：`internal/toolselecteval/options.go`（加 `ParseOptions`）、`internal/toolselecteval/options_test.go`（NEW）、`cmd/mrinspect/main.go`（eval 分支）、`.gitignore`
- RED：`TestOptions_FlagRules`（REQ-01 / S-01）。另外確認 `-tools -fixtures x -modes single -store y` 解析成功。stub：回傳零值的 `ParseOptions`。
- GREEN：實作 `ParseOptions`；依 design-be.md「`main.go` 的接線」接上；`.gitignore` 加 `.mrinspect-eval/` 與 `eval/*.incomplete.md`。
- REFACTOR：SOLID＋DRY 檢查。既有的 `mrinspect eval` 與 `mrinspect eval -retrieval` 的旗標解析不變。
- Spec re-check：`/stdd-lint`；`make build` 成功；`CI=true ./bin/mrinspect eval -tools` 以非 0 結束且沒有送出請求。接線後的 exit code、不寫對話紀錄檔兩點沒有自動測試（沒有可以把 provider 指向本機的設定），由 S-15 的手動執行確認。
- Verification command: `go test ./internal/toolselecteval/ -run 'TestOptions_FlagRules' -count=1 -v`

## T10 `[x]` [INFRA] 文件與全套 gate

- 原因：文件與整體檢查，沒有對應的 scenario。
- 檔案：`eval/README.md`（加一節說明 `mrinspect eval -tools`：三個旗標、狀態檔位置、未完成報告的檔名、免費額度下的跑法、怎麼讀 `signal`）、`README.md`（在現有提到 eval 的那一段之後加一行連到 `eval/README.md`）
- 內容：文件用英文，比照兩個檔案現有的寫法。不寫任何真實的專案、主機或人名。
- Verification command: `make build && make test && make lint-lane-ids && go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run --max-issues-per-linter=0 --max-same-issues=0 && make vuln`

## T11 `[ ]` `S-17` [MODIFY] 送出的順序與 degraded 的範圍

- 檔案：`internal/toolselecteval/run.go::Run`（送出的順序；degraded 只含被改工具的題）、`internal/toolselecteval/run_order_test.go`（NEW）、`internal/toolselecteval/state_test.go::TestState_WhatInvalidatesResults`（依修訂後的 S-08 補一個情況）、`eval/README.md`（請求數）
- RED：`TestRun_FailingQuestionDoesNotBlockOthers`（REQ-04、REQ-06 / S-17）；在 `TestState_WhatInvalidatesResults` 補「`-degrade` 指到別的工具時呼叫 0 次」（REQ-06 / S-08）。
- GREEN：改 `Run` 的送出順序；degraded 變體只含標註工具等於被改工具的題；`Result.Slots` 的排列不變。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`；`eval/README.md` 的請求數改成 72 與 90。
- Verification command: `go test ./internal/toolselecteval/ -run 'TestRun_FailingQuestionDoesNotBlockOthers|TestState_WhatInvalidatesResults' -count=1 -v`

## Manual verification checklist

- [ ] `S-15` [MANUAL] 用真實模型跑 `./bin/mrinspect eval -tools -degrade review_history` 直到 exit code 為 0，依 spec S-15 逐項確認，並把 `signal` 的值與兩個命中率記在這裡。
  - 原因：需要真實的 AI key 與多天的免費額度，不能自動化。

## Task 依賴

```mermaid
flowchart LR
  T1 --> T6
  T3 --> T6
  T4 --> T5
  T5 --> T6
  T6 --> T7
  T3 --> T8
  T7 --> T8
  T2 --> T9
  T7 --> T11
  T8 --> T9
  T9 --> T10
```

## Scenario 覆蓋

- [ ] S-01 → T9
- [ ] S-02、S-05 → T6
- [ ] S-03 → T1
- [ ] S-04 → T3
- [ ] S-06 → T4
- [ ] S-07、S-08、S-09 → T7
- [ ] S-10、S-11、S-12 → T5
- [ ] S-13、S-14 → T8
- [ ] S-15 → Manual verification checklist
- [ ] S-16 → T2
- [ ] 文件與全套 gate → T10
