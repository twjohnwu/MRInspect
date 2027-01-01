---
language: zh-TW
---

# mcp-quality-eval：任務

每個 TDD 任務的步驟：RED → Verify RED → GREEN → Verify GREEN → REFACTOR（含 SOLID 與 DRY 檢查）→ Spec re-check。

```mermaid
flowchart LR
  A[T1] --> B[S-01]
  B --> C[S-06]
  C --> D[S-05]
  D --> E[S-04]
  E --> F[S-02 S-03 S-10]
  F --> G[S-07 S-08 S-09]
  G --> H[S-11 S-12]
  H --> I[T9]
```

任務照這個順序一個接一個做。它們都在同一個套件裡，而且同一時間只允許一個寫入的 agent，所以不平行。

## 任務

- [x] `T1` [INFRA] 把共用的檔案工具搬到 `internal/evalfile`
  - 理由：純搬移，行為不變，由 `internal/toolselecteval` 既有的測試把關，沒有新的情境。
  - 內容：依 design-be.md「共用工具要搬的函式」那張表搬移；`toolselecteval` 改成呼叫 `evalfile`。
  - 驗證：`go test ./internal/toolselecteval/ ./internal/evalfile/ -count=1`

- [x] `S-01` [MODIFY] 旗標
  - 改 `internal/toolselecteval/options.go:ParseOptions`：加 `-quality`；`-interval` 可搭配 `-quality`；回傳的 `Options` 多帶 `Quality` 與 `Modes` 兩個欄位。新增 `internal/qualityeval/options.go:ParseOptions`，呼叫前者再檢查 `-modes` 與 `-report`。`cmd/mrinspect/main.go` 的分派留到 `T9`。
  - 測試：`internal/qualityeval/options_test.go::TestOptions_FlagRules`
  - 驗證：`go test ./internal/qualityeval/ -run 'TestOptions_FlagRules' -count=1`

- [x] `S-06` [NEW] 題庫載入與檢查
  - 新增 `internal/qualityeval/cases.go:LoadCases` 與 `difffile.go`。
  - 測試：`internal/qualityeval/cases_test.go::TestCases_InvalidSetsAreRejected`
  - 驗證：`go test ./internal/qualityeval/ -run 'TestCases_InvalidSetsAreRejected' -count=1`

- [x] `S-05` [NEW] 隨 repo 的 12 題
  - 與 `S-06` 同一個測試檔但分開做，理由：這個任務是寫評測資料（12 個 diff 與標註），不是寫程式，要單獨審。
  - 新增 `eval/quality-cases.yaml`、`eval/quality-cases/*.diff`、`eval/quality-cases/README.txt`。
  - 測試：`internal/qualityeval/cases_test.go::TestCases_ShippedSetComposition`
  - 驗證：`go test ./internal/qualityeval/ -run 'TestCases_ShippedSetComposition' -count=1`

- [x] `S-04` [NEW] 比對與計分
  - 新增 `internal/qualityeval/score.go`。
  - 測試：`internal/qualityeval/score_test.go::TestScore_MatchTable`
  - 驗證：`go test ./internal/qualityeval/ -run 'TestScore_MatchTable' -count=1`

- [x] `S-02,S-03,S-10` [NEW] 一次審查、完成的判定、間隔
  - 新增 `internal/qualityeval/review.go`，對外提供「跑一次審查」的函式；這三個測試直接呼叫它，不經過 `Run`。
  - 測試：`internal/qualityeval/run_test.go::TestRun_ReviewsThroughToolWithCaseData`、`::TestRun_CompletionRules`、`::TestRun_PacesEveryProviderRequest`
  - 驗證：`go test ./internal/qualityeval/ -run 'TestRun_ReviewsThroughToolWithCaseData|TestRun_CompletionRules|TestRun_PacesEveryProviderRequest' -count=1`

- [x] `S-07,S-08,S-09` [NEW] 存檔、接著跑、停止規則
  - 新增 `internal/qualityeval/run.go`、`state.go`。
  - 測試：`internal/qualityeval/state_test.go::TestState_ResumeRoundsAndStopRule`、`::TestState_WhatInvalidatesResults`、`::TestState_WriteFailureCancelUnreadable`
  - 驗證：`go test ./internal/qualityeval/ -run 'TestState_ResumeRoundsAndStopRule|TestState_WhatInvalidatesResults|TestState_WriteFailureCancelUnreadable' -count=1`

- [x] `S-11,S-12` [NEW] 報告與訊號
  - 新增 `internal/qualityeval/report.go`。
  - 測試：`internal/qualityeval/report_test.go::TestReport_Numbers`、`::TestReport_SignalAndFiles`
  - 驗證：`go test ./internal/qualityeval/ -run 'TestReport_Numbers|TestReport_SignalAndFiles' -count=1`

- [x] `T9` [INFRA] 接進 `eval` 子指令、文件、整體檢查
  - 理由：接線與文件；行為已由前面各任務的情境涵蓋，這裡只確認整體建置與檢查都過。
  - 內容：新增 `cmd/mrinspect/evalquality.go`，建 provider 之前先把 `API.RetryAttempts` 設成 1、關掉 SDK 重試、清空對話紀錄目錄（比照 `cmd/mrinspect/evaltools.go`），並有測試確認；在 `cmd/mrinspect/main.go` 的 `eval` 分支加上 `-quality`；`eval/README.md` 加一節；`README.md` 加一行；`.gitignore` 確認涵蓋 `.mrinspect-eval/` 與 `eval/*.incomplete.md`。
  - 驗證：`make build && env -u GEMINI_MODEL -u MRI_RAG_SOURCE -u MRI_RAG_STORE -u MRI_AI_LOG_DIR -u MRI_RAG_EMBEDDINGS -u MRI_EMBED_PROVIDER -u MRI_RAG_EMBED_KEY make test && make lint-lane-ids && go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run --max-issues-per-linter=0 --max-same-issues=0 && make vuln`

## Manual verification checklist

- [x] `S-13` [MANUAL] 真實模型跑一輪
  - 理由：需要真實的 API key 與多天的額度，只能由使用者在本機執行。
  - 指令：`./bin/mrinspect eval -quality`
  - 記錄：整體 recall、警報率、沒有行號的數量、`signal` 的值。
  - 結果（2027-01-01 跑完，single 模式，12 題各 3 次，36 次全部完成，`complete: true`）：
    - 整體 recall：21/24（88%）
    - 配對題 recall：9/12（75%）
    - 對照題警報率：5/12（42%）
    - 沒有行號的 finding：0 筆
    - `signal`：yes（配對題 recall 高於警報率）
  - 過程：provider 多次回 503、504，一次回 429，分 6 次執行才跑完；已完成的次由進度檔沿用，沒有重送。
