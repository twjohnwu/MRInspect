---
language: zh-TW
---

# tasks — structured-findings

依 test file 分組。例外：`internal/reviewer/structured_findings_test.go` 承載 S-01 到 S-06，拆成 T1 到 T4 四個 task，原因是它們依序疊在同一條呼叫鏈上（契約 → 切開 → reflect → 三種模式），合成一個 task 會跨 6 個以上檔案，超過一次 dispatch 的範圍，且各組需各自的 RED/GREEN commit；後一個 task 只在前一個標 `[x]` 後才重開該檔。所有測試指令全機同時只跑一個。

## T1 `[x]` `S-01` [MODIFY] 契約接在 single 與 reflect 的 prompt 尾端

- 檔案：`internal/reviewer/findings.go`（NEW：`findingsSeparator`、`singleFindingsContract`，全文見 design-be.md「契約文字」）、`internal/reviewer/reviewer.go`（`generateReview` :474 的 prompt 組裝 :483-491 與重試 :510、`selfReflectWithStatus` :573 的 prompt :578）、`internal/reviewer/reviewer_test.go`（`modeRoutingProvider` :498，只改替身的比對方式）、`internal/reviewer/incremental_rules_test.go`（輔助函式 `sectionLines` :217，只改輔助函式）、`internal/reviewer/structured_findings_test.go`（NEW）
- RED：`TestStructuredFindings_ContractOnlyOnSinglePrompt`（REQ-01 / S-01）：single 第一次與重試的 prompt 都以 `singleFindingsContract` 結尾，且第一次以 `ComposeReviewPrompt` 的完整輸出開頭；reflect 的 reflection prompt 以契約結尾；multi 每個 lane 的 prompt 不含 `MRINSPECT-FINDINGS-JSON`。stub：先在 `findings.go` 定義兩個常數（契約先給空字串以外的佔位值會讓測試誤過，所以常數直接給全文），不接到任何 prompt，使 RED 以斷言失敗收場。
- GREEN：三個接點接上契約；`modeRoutingProvider` 的 `reviewPrompt == "reflection"` 改為 `strings.HasPrefix(reviewPrompt, "reflection")`；`sectionLines` 改為略過標題後的空行、收集到第一個空行為止，讓 `TestIncrementalRules_OtherFilesCap` 不改斷言即仍綠。reflection 的 prompt breakdown 收接契約之前的 prompt。
- REFACTOR：SOLID＋DRY 檢查，只在發現違規時改。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/reviewer/ ./internal/prompt/ -run 'TestStructuredFindings_ContractOnlyOnSinglePrompt|TestCompose_SingleModeUnchanged|TestGoldenFixtureDeterminism|TestIncrementalRules' -count=1 -v`

## T2 `[x]` `S-02,S-03,S-04` [MODIFY] 從 single 回覆切出 findings

- 檔案：`internal/reviewer/findings.go`（`FindingsResult`、`splitSingleReply`，判定順序見 design-be.md）、`internal/reviewer/reviewer.go`（NEW `generateReviewWithFindings`、`logFindingsUnavailable`；`generateReview` :474 改為包裝；`generationStatus` :94 加 `findings`；`generateReviewForExplicitModeWithStatus` :289 的 single 分支；`generateReviewForMode` :270 多回傳 `generationStatus`，`generateReviewForExplicitMode` :284 若無呼叫者則刪除；`Run` :245）、`internal/reviewer/structured_findings_test.go`
- RED：`TestStructuredFindings_SingleParsesAndStrips`（REQ-02 / S-02）、`TestStructuredFindings_SingleKeepsFullTextWhenNotSplit`（REQ-02 / S-03，表格驅動，列與 spec「single 回覆的處理」中 Scenario 為 S-03 的 7 列一一對應，每列回覆含該列獨有的記號字串）、`TestStructuredFindings_RetryUsesAdoptedAttempt`（REQ-02 / S-04）。findings 結果經 `generateReviewForExplicitModeWithStatus` 回傳的 `generationStatus.findings` 取得（`EvalOutcome` 的欄位到 T4 才有）；note body 經 `gl.lastNote(t)`；log 經 `installInfoLogRecorder`。stub：`FindingsResult` 型別、`generationStatus.findings` 欄位，與回傳零值的 `splitSingleReply`、`generateReviewWithFindings`，使 RED 以斷言失敗收場。
- GREEN：實作 `splitSingleReply`；`generateReviewWithFindings` 每次回覆先切開再清理與驗證；`generateReviewWithFindings` 自己不記 log；`generateReviewForExplicitModeWithStatus` 的 single 分支結尾呼叫 `logFindingsUnavailable`。送給模型的 prompt 接契約，但 `logSinglePromptBreakdown` 與 `logValidationFailure` 收到的是接上最後一份契約之前的 prompt（既有 `TestGenerateReview_FailedValidationForensics` 不需修改即仍綠）。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`；既有 `go test ./internal/reviewer/ -count=1` 全綠。
- Verification command: `go test ./internal/reviewer/ -run 'TestStructuredFindings_SingleParsesAndStrips|TestStructuredFindings_SingleKeepsFullTextWhenNotSplit|TestStructuredFindings_RetryUsesAdoptedAttempt' -count=1 -v`

## T3 `[x]` `S-05` [MODIFY] reflect 的 findings 跟著採用的審查文字

- 檔案：`internal/reviewer/reviewer.go`（NEW `selfReflectWithFindings`；`selfReflectWithStatus` :573 改為包裝；`generateReviewForExplicitModeWithStatus` :289 的 reflect 分支，在 reflection 結束之後呼叫一次 `logFindingsUnavailable`）、`internal/reviewer/structured_findings_test.go`
- RED：`TestStructuredFindings_ReflectFollowsAdoptedText`（REQ-03 / S-05），表格驅動，列與 spec「reflect 的 findings 來源」8 列一一對應：採用的審查文字、findings 結果、`Generate` 次數；第一列另斷言 log 沒有 `structured findings unavailable`。
- GREEN：`selfReflectWithFindings`；`REVIEW VALIDATED` 的檢查改看切開後的審查文字。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/reviewer/ -run 'TestStructuredFindings_ReflectFollowsAdoptedText|TestRun_SelfReflectionOnlyInSingleMode|TestSelfReflect_InvalidReflectionKeepsOriginal' -count=1 -v`

## T4 `[x]` `S-06` [MODIFY] 三種模式都回傳 findings

- 檔案：`internal/reviewer/multilane.go`（`generateMultiReview` :14 多回傳 `FindingsResult`；eviction-fail 分支 :73-79；`generateSingleDegradation` :84，結尾呼叫 `logFindingsUnavailable`）、`internal/reviewer/reviewer.go`（`generateReviewForExplicitModeWithStatus` :289 的 multi 分支 :307）、`internal/reviewer/eval.go`（`EvalOutcome` :28、`RunForEval` :39）、`internal/reviewer/structured_findings_test.go`
- RED：`TestStructuredFindings_AllModesReturnFindings`（REQ-04 / S-06）：single、reflect 各 1 個 finding；multi 2 個且順序與 `ReviewText` 表格列相同；兩個 lane 都零 finding → `available=true`、長度 0 的非 nil slice；一個 lane 失敗 → `partial=true`、1 個 finding；兩個 lane 都失敗 → `available=false` 且 `RunForEval` 回 error；`RAGOnNormativeEviction=fail` 且有必要內容被擠掉 → `available=false`；lanes 設定無法載入而降級 → 等於 single 回覆的 findings。stub：`EvalOutcome.Findings` 欄位先加上、不填值。
- GREEN：multi 與降級路徑填入 findings；`RunForEval` 把 `generationStatus.findings` 寫進 `EvalOutcome`。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`；`go build ./... && go vet ./...` 綠。
- Verification command: `go test ./internal/reviewer/ -run 'TestStructuredFindings_AllModesReturnFindings' -count=1 -v`

## T5 `[x]` `S-07` [MODIFY] eval 報告的 Findings 行

- 檔案：`internal/evalrun/evalrun.go`（`WriteReport` :174，成功段落 :203-219）、`internal/evalrun/evalrun_test.go`（`TestWriteReport_OnePromptBreakdownOutputUnchanged` :631 的 `want`，只加一行）、`internal/evalrun/evalrun_findings_test.go`（NEW）
- RED：`TestEvalReport_ListsFindingsSummary`（REQ-04 / S-07）：兩個 fixture；第一個的 single 段落有 `Findings: available=true partial=false count=2`，reflect 段落有 `Findings: available=false partial=false count=0`；第二個 fixture 的兩個段落都沒有 `Findings:` 行。provider 以 `testfake.FakeProvider` 的 `ResponsesByPromptContains` 或佇列回覆依 fixture 區分；做不到時改為直接組 `Report` 字面值（`ModeResult.Err` 非 nil 的段落）。
- GREEN：`WriteReport` 在成功段落的 `ReviewText` 之後印 `Findings:` 行加一個空行；`TestWriteReport_OnePromptBreakdownOutputUnchanged` 的 `want` 在 `"review body\n\n"` 之後加 `"Findings: available=false partial=false count=0\n\n"`。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`。
- Verification command: `go test ./internal/evalrun/ -count=1 -v`

## T6 `[x]` `S-08,S-09,S-10` [MODIFY] note 最後一行的 findings 區塊

- 檔案：`internal/reviewer/findings_block.go`（NEW：`blockFinding`、`encodeFindingsBlock`、`appendFindingsBlock`，判定順序見 design-be.md）、`internal/reviewer/reviewer.go`（NEW `postReviewWithFindings`；`postReviewWithFooter` :609 改為包裝；`Run` :257、:259）、`internal/reviewer/incremental.go`（`postIncrementalNote` :262 加參數）、`internal/reviewer/findings_block_test.go`（NEW）
- RED：`TestFindingsBlock_AppendedOnUpsertPath`（REQ-05 / S-08）、`TestFindingsBlock_IncrementalLayout`（REQ-05 / S-09，第二次執行用全新的 fake）、`TestFindingsBlock_Omitted`（REQ-05 / S-10，表格驅動五列 (a)–(e)，每列獨立的 fake；列 (d) 要讓 `ShouldPost` 為真）。stub：`appendFindingsBlock` 先原樣回傳 body。
- GREEN：區塊編碼與四個省略條件；`findings block omitted` Warn 帶 `reason`、`block_bytes`、`body_bytes`；兩條貼文路徑接上。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`；既有 `TestPostReview_UpdatesExistingNote`、`TestIncremental_*`、`TestIncrementalRules_*` 不需修改即仍綠。
- Verification command: `go test ./internal/reviewer/ -run 'TestFindingsBlock|TestPostReview_UpdatesExistingNote|TestIncremental' -count=1 -v`

## T7 `[x]` [INFRA] 文件同步

- 原因：只改說明文件，沒有可測的行為。
- 檔案：`docs/us/architecture.md`、`docs/tw/architecture.md`（note 最後一行的 findings 區塊格式、白名單欄位、「沒有區塊＝未知」、區塊內是未經清理的原文）；`eval/README.md`（報告的 `Findings:` 行）。
- Verification command: `grep -c 'mrinspect:findings' docs/us/architecture.md docs/tw/architecture.md && grep -c 'Findings:' eval/README.md`

## T8 `[x]` [INFRA] 全套 gate

- 原因：跑既有的建置與檢查指令，不寫新行為。
- 逐一執行，全機同時只跑一個：`make build`、`make test`、`make lint-lane-ids`、`make lint`、`make vuln`。任何一個不過就停下回報。
- Verification command: `make build && make test && make lint-lane-ids && make lint && make vuln`

## T9 `[x]` `S-03` [MODIFY] 模型開始寫 JSON 區塊後不貼尾段

- 檔案：`internal/reviewer/findings.go`（`FindingsResult` 加未匯出欄位 `tailDropped`）、`internal/reviewer/reviewer.go`（`logFindingsUnavailable` 加 `tail_dropped` 欄位，與傳遞該值所需的最小改動）、`internal/reviewer/structured_findings_test.go`
- RED：改寫 `TestStructuredFindings_SingleKeepsFullTextWhenNotSplit`（REQ-02 / S-03），表格驅動，列與 spec「single 回覆的處理」中 Scenario 為 S-03 的 10 列一一對應；每列斷言貼出的 body、`reason`、`tail_dropped`，以及記號字串不出現在 log。同一檔另加切分邏輯的直接測試：CRLF 輸入、fenced block 內容超過 `lane.DefaultMaxResponseBytes`（`parse_failed`）、缺 `laneId`（`parse_failed`）。
- GREEN：`splitSingleReply` 依 spec REQ-02 決定審查文字；既有測試不需修改即仍綠（`TestStructuredFindings_SingleKeepsFullTextWhenNotSplit` 除外）。
- REFACTOR：SOLID＋DRY 檢查。
- Spec re-check：`/stdd-lint`；既有 `go test ./internal/reviewer/ -count=1` 全綠。
- Verification command: `go test ./internal/reviewer/ -run 'TestStructuredFindings' -count=1 -v`

## T10 `[x]` [INFRA] 補 findings 區塊在 multi 與更新路徑的測試

- 原因：只加測試、不改行為，沒有對應的新 scenario；審查指出 S-08 到 S-10 只涵蓋 single 模式新建 note。
- 檔案：`internal/reviewer/findings_block_test.go`
- 內容：新增 `TestFindingsBlock_MultiPartialOnUpdatePath`：multi 模式、一個 lane 失敗、fake GitLab 已有一則 bot note；斷言 `UpdateNote` 被呼叫 1 次、`PostNote` 0 次，更新後的 body 最後一行是 findings 區塊，解開得 `partial=true`，每個 finding 的 `reportedBy` 是非空陣列。測試若直接通過即完成；若失敗，停下回報，不改正式程式。
- Verification command: `go test ./internal/reviewer/ -run 'TestFindingsBlock' -count=1 -v`

## Manual verification checklist

- [x] `S-11` [MANUAL] 真實模型下的 JSON 產出率與一致性：本 change 之後跑一次 `./bin/mrinspect eval --fixtures eval/fixtures --modes single,reflect --report /tmp/sf-eval.md`，依 spec S-11 記錄 8 次執行的 `available`、`reason`、`count` 與表格列數是否相同。 結果（2026-12-19，`gemini-3.6-flash`）：8 次 `available=true`；`count` 為 0、0、1、1、0、0、0、0，與表格列數全部相同；章節結構 8 次都在，其中 04 的 reflect 在 Details 下沒有 High、Medium、Low 小標題。
  - 原因：需要 AI key 與真實模型，輸出不固定，本機測試無法自動化。

## Task 依賴

```mermaid
flowchart LR
    T1 --> T2
    T2 --> T3
    T3 --> T4
    T4 --> T5
    T4 --> T6
    T5 --> T7
    T6 --> T7
    T7 --> T8
    T8 --> T9
    T9 --> T10
```

## Requirements Checklist（引 spec 尾節，approval 時逐項對）

- [ ] S-01 → T1
- [ ] S-02、S-03、S-04 → T2；S-03 的核准後修訂 → T9
- [ ] S-05 → T3
- [ ] S-06 → T4
- [ ] S-07 → T5
- [ ] S-08、S-09、S-10 → T6
- [x] S-11 → Manual verification checklist
- [ ] 文件 → T7；全套 gate → T8
