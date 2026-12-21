---
status: approved
approved_date: 2026-12-21
approved_fingerprint: 03cd75980cfecfbf70cdcd32e9d88d3b4e279c4610a4cbddbe5e04712f455009
design_ux_fingerprint: null
language: zh-TW
---
# mcp-tool-eval — 量測模型會不會選對 MCP 工具

## 背景與價值

`mrinspect mcp` 提供三個工具。呼叫端的模型只看得到每個工具的名稱、說明與輸入 schema，選哪個工具、填什麼參數全靠這些文字。目前沒有任何量測：改了說明文字之後，模型選得更準還是更差，無從得知。

本 change 新增一個只在本機跑的指令：給模型三個工具的定義與一句使用者請求，記錄它呼叫了哪個工具、填了什麼參數，與題庫的標註比對，產出命中率報告。

## System context

```mermaid
flowchart LR
  Q[題庫 eval/tool-prompts.yaml] --> E[mrinspect eval -tools]
  S[in-process MCP server 的 tools/list] --> E
  E -->|每次一個請求，帶工具定義| P[AI provider]
  P -->|工具呼叫或純文字| E
  E <--> C[本機狀態檔]
  E --> R[報告 eval/TOOLS.md]
```

本指令不呼叫 GitLab，不執行任何工具，不審查任何 MR。

## 已知限制（本 change 接受）

- **只量第一步。** 一次只送一個請求，只看模型的第一個回應。模型拿到工具結果之後的行為不在範圍內。
- **一次只量一個模型。** 用 `AI_PROVIDER` 與對應的 `ANTHROPIC_MODEL`、`GEMINI_MODEL` 或 `OPENAI_MODEL` 指定的那一個。要比較模型就換設定再跑一次。
- **不能強制或禁止工具呼叫。** provider 層沒有這個設定，模型自行決定。
- **題庫小。** 24 題，每個工具 6 題、各 3 次。一次答錯，該工具的命中率變動約 5.6 個百分點（18 次中的 1 次）；一題 3 次全錯是 16.7 個百分點。數字是趨勢，不是精確值。
- **免費額度下要跨多天。** 一輪 72 個請求，加鑑別力檢查再 18 個。指令每 13 秒送一個請求，一輪至少 15 分鐘。
- **不看回應的結束原因。** provider 層沒有回報結束原因。被截斷但仍有文字的回應會被當成「沒有呼叫」。完全空白的回應算未完成（見 Domain Language）。
- **不分辨失敗原因。** 額度用完、網路錯誤、provider 拒絕 schema 都是未完成。每次都失敗的題會在每次執行時重送；報告列出未完成的題，由人判斷。題庫裡相鄰的三題都每次失敗時，停止規則會擋住後面的題。
- **不防兩個指令同時跑。** 狀態檔沒有鎖。同時跑兩個會重複送請求。
- **收到回應後、寫入狀態檔前當掉，** 下次會重送那一個請求。
- **狀態檔只增不減。** 換模型或改題目後，舊的行留在檔案裡，不影響結果。要清掉就刪檔。
- **`max tokens` 與溫度不在識別鍵內。** 改這兩個設定後會沿用舊結果。要重跑就刪狀態檔。
- **Gemini 收到的 schema 經過 provider 轉換。** 「原樣」只保證到送進 provider 層為止。
- **鑑別力檢查一次只改一個工具的說明。** 改爛的文字固定寫在程式裡。
- **照既有的 eval 行為讀 repo 根目錄的 `.env`。** 只有 `mrinspect mcp` 不讀。

## 與既有 spec 的關係

- `mcp-server`：工具定義取自 server 的 `tools/list`。本 change 不修改三個工具的名稱、說明或 schema，只新增一個取得工具定義的匯出函式。
- `review-quality-eval`、`retrieval-quality-eval`：沿用 `mrinspect eval` 子指令、`CI` 環境下拒絕執行的規則，以及報告表頭的寫法。兩者的行為不變。
- `review-enrichment-round`：沿用它的工具呼叫介面。本 change 在請求上加一個「不加提示句」的欄位，預設值維持現行行為。

## Domain Language

| Term | Exact meaning | Do not use |
|---|---|---|
| 題 | 題庫中的一筆：一句使用者請求加上標註 | case、樣本 |
| 次 | 同一題的一個請求與它的結果 | 回合 |
| 輪 | 同一個變體下，所有題的所有次 | 批 |
| 變體 | `normal`（工具說明原樣）或 `degraded:<工具名>`（該工具的說明被換成固定的模糊文字） | 模式 |
| 完成 | 這一次拿到了回應，而且回應至少有一個工具呼叫或非空白的文字 | 成功 |
| 未完成 | 這次執行要求的一次，但狀態檔裡沒有它的完成結果：provider 回錯誤、回應完全空白，或因為停止規則而沒送出 | 失敗 |
| 嚴格命中 | 工具與標註的關鍵參數都相符 | 正確 |
| 工具命中 | 只看工具是否相符 | — |

## REQ-01 `mrinspect eval -tools` 啟動工具選用 eval

`mrinspect eval` 新增三個旗標：

| 旗標 | 意義 | 預設 |
|---|---|---|
| `-tools` | 跑工具選用 eval，不跑審查 eval 或檢索 eval | 關 |
| `-degrade` | 另外跑一輪 `degraded:<工具名>`；值必須是三個工具名稱之一 | 未設定 |
| `-interval` | 兩個送出的請求之間至少間隔多久；`0` 表示不等 | `13s` |

固定值（不是旗標）：題庫 `eval/tool-prompts.yaml`；狀態檔 `.mrinspect-eval/tool-selection.jsonl`；每題 3 次。

規則：

- `-tools` 與 `-retrieval` 同時給時，指令不執行，錯誤訊息指出兩者互斥，exit code 非 0。
- `-tools` 沒給而 `-degrade` 或 `-interval` 有給時，同樣不執行。
- `-interval` 不得為負。
- `-tools` 時 `-report` 的預設值是 `eval/TOOLS.md`。`-fixtures`、`-modes`、`-store` 被忽略，與 `-retrieval` 的既有行為相同。
- `CI=true` 時照既有規則拒絕執行。
- 需要 `AI_PROVIDER_KEY`，不需要 `GITLAB_TOKEN`。
- `.mrinspect-eval/` 與 `eval/*.incomplete.md` 列入 `.gitignore`。

### S-01 旗標檢查

- GIVEN 下列每一組參數：`-tools -retrieval`；`-degrade review_mr`（沒有 `-tools`）；`-interval 5s`（沒有 `-tools`）；`-tools -degrade nope`；`-tools -interval -1s`
- WHEN 解析 eval 的參數
- THEN 每一組都回錯誤，錯誤訊息含有問題的旗標名稱；
  AND `-tools` 單獨給時解析成功：報告路徑是 `eval/TOOLS.md`，間隔是 13 秒，沒有 degraded 變體
- Test mapping: `internal/toolselecteval/options_test.go::TestOptions_FlagRules`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestOptions_FlagRules' -count=1`

## REQ-02 一次一個請求，工具定義取自 server，不執行工具

- **工具定義。** `internal/mcpserver` 提供一個匯出函式：在同一個 process 內建立 server，以記憶體內的連線呼叫 `tools/list`，回傳每個工具的名稱、說明與輸入 schema。這個函式不需要 GitLab 或 AI 的設定，不呼叫兩者，不寫任何檔案。本指令把回傳的內容原樣當成送給模型的工具定義。程式裡不另存一份工具說明。
- **請求內容。** 每個請求由三部分組成：固定的英文引言（說明可以使用下列工具，不需要工具時直接回答）、題目的請求文字、工具定義。引言是程式裡的常數。
- **不加審查用的提示句。** provider 目前會在第一輪 prompt 結尾加一句要模型完成審查的提示句。請求型別新增一個欄位 `OmitHint`；為 true 時三個 provider 都不加這一句。欄位的零值維持現行行為，enrichment 路徑不設它。本指令的每個請求都設為 true。
- **只送一次。** 拿到回應後不執行工具，不送第二個請求。
- **不重試。** 本指令把 provider 的嘗試次數設為 1，並關閉 Anthropic SDK 內建的重試：一次就是一個 HTTP 請求。其他指令的重試行為不變。
- **間隔。** 兩個送出的請求之間至少間隔 `-interval`。沿用狀態檔結果而沒送出的次不需要等。
- **結果的形式。** 回應含工具呼叫時，取第一個呼叫的工具名稱與參數，並記下呼叫的總數。回應沒有工具呼叫但有非空白文字時，結果是「沒有呼叫」。兩者都沒有時，這一次是未完成。
- **degraded 變體。** 只把指定工具的說明換成固定文字 `A tool.`；名稱、schema 與其他工具不變。
- **不留其他檔案。** 本指令不寫 AI 對話紀錄檔（即使設了 `MRI_AI_LOG_DIR`），不寫 metrics 檔。log 經過既有的遮蔽處理。

### S-02 工具定義等於 server 的 tools/list；degraded 只改一個說明

- GIVEN 一個會記錄收到的請求的假 provider
- WHEN 以 `normal` 變體跑一題的一次；再以 `degraded:review_history` 變體跑同一題的一次
- THEN `normal` 那一次：假 provider 收到的工具定義恰好三個，名稱是 `review_mr`、`list_findings`、`review_history`，每個工具的說明與輸入 schema 等於 mcpserver 匯出函式回傳的內容；
  AND 兩次的請求都帶 `OmitHint=true`；
  AND `degraded` 那一次：`review_history` 的說明是 `A tool.`，其餘內容與 `normal` 那一次相同；
  AND 假 provider 一共被呼叫 2 次
- Test mapping: `internal/toolselecteval/run_test.go::TestRun_SendsServerToolDefinitions`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestRun_SendsServerToolDefinitions' -count=1`

### S-03 OmitHint 在三個 provider 都生效，預設不變

- GIVEN 三個 provider 各接一個會記錄請求內容的測試伺服器
- WHEN 各送一個帶工具定義的第一輪請求，一次 `OmitHint=true`，一次不設
- THEN `OmitHint=true` 時，三個 provider 送出的請求內容都不含提示句；
  AND 不設時，三個 provider 送出的 prompt 都以提示句結尾
- Test mapping: `internal/ai/turn_test.go::TestTurn_OmitHint`
- Verification command: `go test ./internal/ai/ -run 'TestTurn_OmitHint' -count=1`

### S-04 取得工具定義不需要也不呼叫 GitLab 或 AI

- GIVEN 沒有設定任何環境變數
- WHEN 呼叫 mcpserver 的匯出函式
- THEN 回傳三個工具，名稱依序是 `list_findings`、`review_history`、`review_mr`（依名稱排序）；
  AND 每個工具的說明非空，輸入 schema 是合法的 JSON 物件
- Test mapping: `internal/mcpserver/tooldefs_test.go::TestToolDefinitions_NoExternalDeps`
- Verification command: `go test ./internal/mcpserver/ -run 'TestToolDefinitions_NoExternalDeps' -count=1`

### S-05 間隔、不重試、空白回應

- GIVEN 一個可控時鐘；假 provider 的第 1 個回應是工具呼叫，第 2 個回應沒有工具呼叫也沒有文字，第 3 個回應只有空白字元，第 4 個回文字，第 5 個回錯誤
- WHEN 以間隔 13 秒跑 5 次
- THEN 假 provider 被呼叫 5 次，沒有任何一次被重送；
  AND 相鄰兩個請求的送出時間至少相差 13 秒；
  AND 第 1 與第 4 次是完成，第 2、3、5 次是未完成；
  AND 狀態檔只有 2 行
- Test mapping: `internal/toolselecteval/run_test.go::TestRun_PacingNoRetryAndEmptyResponses`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestRun_PacingNoRetryAndEmptyResponses' -count=1`

### S-16 關閉重試後，一次只有一個 HTTP 請求

- GIVEN 三個 provider 各接一個每次都回 429 的測試伺服器；設定為「嘗試 1 次、關閉 SDK 重試」
- WHEN 各送一個請求
- THEN 三個 provider 都回錯誤；
  AND 每個測試伺服器恰好收到 1 個請求；
  AND 沒有這個設定時，Anthropic 的測試伺服器收到的請求數與本 change 之前相同（多於 1 個）
- Test mapping: `internal/ai/single_attempt_test.go::TestProvider_SingleAttemptSendsOneRequest`
- Verification command: `go test ./internal/ai/ -run 'TestProvider_SingleAttemptSendsOneRequest' -count=1`

## REQ-03 計分

題庫的每一題標註：

| 欄位 | 必填 | 規則 |
|---|---|---|
| `id` | 是 | 符合 `^[a-z0-9-]{1,40}$`，題庫內不重複 |
| `lang` | 是 | `zh` 或 `en` |
| `prompt` | 是 | 使用者請求的文字，非空 |
| `tool` | 是 | 三個工具名稱之一，或 `none` |
| `args` | 否 | 關鍵參數：參數名稱對應預期值。`tool` 為 `none` 時不得出現 |

計分在產生報告時進行，依據狀態檔存的原始回應與目前的標註。改標註不需要重送請求。

## Decision tables

一次完成的結果依下表計分。

| 標註的 `tool` | 模型的回應 | 工具命中 | 嚴格命中 | Scenario |
|---|---|---|---|---|
| 某個工具 | 第一個呼叫是同一個工具，`args` 的每一項都相符 | 是 | 是 | S-06 |
| 某個工具 | 第一個呼叫是同一個工具，`args` 有任何一項不符或缺少 | 是 | 否 | S-06 |
| 某個工具 | 第一個呼叫是別的工具 | 否 | 否 | S-06 |
| 某個工具 | 沒有呼叫 | 否 | 否 | S-06 |
| `none` | 沒有呼叫 | 是 | 是 | S-06 |
| `none` | 有呼叫 | 否 | 否 | S-06 |

參數比對規則：標註的每個參數，都要與模型給的同名參數是相等的 JSON 值。數字以數值比較（`34` 等於 `34.0`）；字串與數字永不相等；字串要逐字元相同。模型多填的參數不影響結果。模型的參數不是合法的 JSON 物件時，視為沒有任何參數。

### S-06 計分表

- GIVEN 上表的六種情況，加上：標註 `mr_iid: 34` 而模型給字串 `"34"`；標註 `mr_iid: 34` 而模型給 `34.0`；標註 `project_id: "12"` 而模型給數字 `12`；模型多填一個參數；模型的參數不是 JSON 物件；模型一次回兩個工具呼叫而第一個相符
- WHEN 對每一種情況計分
- THEN 前六種的結果與上表相同；
  AND 給 `"34"` 與給數字 `12` 的兩種是工具命中、不是嚴格命中；
  AND 給 `34.0` 與多填參數的兩種是嚴格命中；
  AND 參數不是 JSON 物件的那一種，標註有 `args` 時不是嚴格命中；
  AND 回兩個呼叫的那一種是嚴格命中，記下的呼叫總數是 2
- Test mapping: `internal/toolselecteval/score_test.go::TestScore_DecisionTable`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestScore_DecisionTable' -count=1`

## REQ-04 結果存檔，可以接著跑

- **每一次完成的結果寫進狀態檔。** 一行一筆 JSON，完成後立刻寫入。未完成的不寫。
- **識別鍵。** provider 名稱、模型名稱、請求雜湊、第幾次。請求雜湊是下列內容的 SHA-256：引言、題目的 `prompt`、實際送出的工具定義（依名稱排序，每個工具的名稱、說明、輸入 schema，以固定的 JSON 序列化）。題目的 `id`、`tool`、`args` 不在鍵內。
- **一行的內容。** 識別鍵、變體、題目 `id`、模型呼叫的工具名稱、參數的原始文字（存成 JSON 字串，最多 8 KiB，超過就截斷）、呼叫總數、時間。不含 API key，不含錯誤訊息。
- **開始時先讀狀態檔。** 鍵相符的次直接沿用，不送請求。同一個鍵出現多行時以最後一行為準。讀不懂的行略過，各寫一則 Warn。
- **附加前補換行。** 狀態檔不是以換行結尾時，先寫一個換行再附加。
- **連續未完成就停。** 這次執行中實際送出的請求，連續 3 個未完成時，停止送出；剩下的次都是未完成。沿用的結果不影響這個計數。兩個變體共用同一個計數。
- **送出的順序。** 先 `normal`，再 `degraded`。每個變體內分輪送：先送每一題的第 1 次，再送每一題的第 2 次，再送第 3 次；每一輪依題庫的順序。這樣一題每次都失敗時，它的前後都隔著別的題，不會觸發停止規則。
- **exit code。** 這次要求的所有次都完成時是 0；有任何一次未完成時非 0。
- **只用這次要求的結果。** 報告與 exit code 只看鍵等於這次要求的某一次的行（目前的 provider、模型、題目、變體、第 1 到 3 次）。其他行不讀。

### S-07 第二次執行不重送已完成的次；停止規則

- GIVEN 3 題、每題 3 次，間隔 0；假 provider 從第 4 個請求起一律回錯誤
- WHEN 執行一次；再把假 provider 換成一律回工具呼叫的，以同一個狀態檔執行第二次
- THEN 第一次執行：假 provider 被呼叫 6 次，狀態檔有 3 行，結果是完成 3 次、未完成 6 次，exit code 非 0；
  AND 第二次執行：假 provider 被呼叫 6 次，狀態檔有 9 行，exit code 為 0
- Test mapping: `internal/toolselecteval/state_test.go::TestState_ResumeAndStopRule`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestState_ResumeAndStopRule' -count=1`

### S-08 什麼改動會重送、什麼不會

- GIVEN 一個已有 1 題 3 次完成結果的狀態檔，這一題的標註工具是 `review_mr`
- WHEN 分別在下列改動後各執行一次：題目的 `prompt` 改一個字；某個工具的說明改一個字；模型名稱換成另一個；加上 `-degrade review_mr`
- THEN 前三種改動下，假 provider 各被呼叫 3 次；
  AND 加上 `-degrade review_mr` 時，假 provider 被呼叫 3 次（只送 degraded 那一輪）；
  AND 改成加上 `-degrade list_findings` 時，假 provider 被呼叫 0 次（這一題不在 degraded 那一輪）；
  AND 分別只改題目的 `id`、`tool` 或 `args` 的一個值時，假 provider 被呼叫 0 次，而報告的命中數依新的標註計算；
  AND 什麼都不改時，假 provider 被呼叫 0 次
- Test mapping: `internal/toolselecteval/state_test.go::TestState_WhatInvalidatesResults`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestState_WhatInvalidatesResults' -count=1`

### S-17 送出的順序；degraded 只送被改工具的題

- GIVEN 3 題、每題 2 次，間隔 0；假 provider 對第 2 題一律回錯誤，其他題回工具呼叫
- WHEN 執行一次
- THEN 假 provider 被呼叫 6 次，依序是第 1、2、3 題的第 1 次，再第 1、2、3 題的第 2 次；
  AND 結果是完成 4 次、未完成 2 次，停止規則沒有觸發；
  AND 另一次執行：3 題各標註 `review_mr`、`list_findings`、`review_history`，每題 1 次，加上 `-degrade review_mr`，假 provider 一律回工具呼叫時，假 provider 被呼叫 4 次（`normal` 3 次，`degraded` 只有標註 `review_mr` 的那一題 1 次），結果共 4 次
- Test mapping: `internal/toolselecteval/run_order_test.go::TestRun_FailingQuestionDoesNotBlockOthers`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestRun_FailingQuestionDoesNotBlockOthers' -count=1`

### S-09 壞掉的狀態行；不合法的參數；檔案不含 key

- GIVEN 狀態檔依序有：一行合法結果、一行不是 JSON、最後一行被截斷在中途且沒有換行；`AI_PROVIDER_KEY` 是一個假值；假 provider 的下一個回應是工具呼叫，參數文字是 `{not json`；再下一個回錯誤，錯誤訊息含那個假值
- WHEN 執行一次；再以同一個狀態檔執行第二次
- THEN 第一次執行：合法的那一行被沿用，另外兩行被略過，各有一則 Warn；
  AND 參數是 `{not json` 的那一次算完成，寫進狀態檔，而且自成一行；
  AND 第二次執行沿用那一行，不重送；
  AND 狀態檔、報告與 log 輸出都不含那個假值
- Test mapping: `internal/toolselecteval/state_test.go::TestState_CorruptLinesRawArgsAndNoKey`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestState_CorruptLinesRawArgsAndNoKey' -count=1`

## REQ-05 報告

報告是 markdown，內容依序為：

1. **表頭。** 產生時間（UTC）、provider、模型、每題次數、`normal` 變體的工具定義雜湊、題數。
2. **完成狀況。** 要求的次數、完成的次數、未完成的次數；有 `-degrade` 時兩個變體合計。有未完成時，這一行以 `INCOMPLETE` 開頭，並在下一行列出有未完成次的題目 `id`。
3. **整體命中率。** 嚴格命中率與工具命中率，各寫成「命中次數/完成次數（百分比，四捨五入到整數）」。分母只含完成的次。完成次數為 0 時寫 `n/a`。
4. **依標註工具分組的表。** 四列（三個工具加 `none`），欄位：題數、完成次數、嚴格命中率、工具命中率。
5. **逐題表。** 每題一列：`id`、語言、標註的工具、每一次的結果、嚴格命中次數、是否不一致。
6. **鑑別力檢查。** 只在有 `-degrade` 時出現，見 REQ-06。

規則：

- 第 3 到 5 項只含 `normal` 變體。
- 逐題表「每一次的結果」只會是下列之一：三個工具名稱、`none`（沒有呼叫）、`other`（模型呼叫了不在三個工具內的名稱）、`-`（未完成）。模型回傳的其他文字不進報告。
- 「不一致」：同一題完成的次當中，結果不完全相同時是 `yes`。`none` 也算一種結果。
- **寫到哪裡。** 所有要求的次都完成時，寫到 `-report` 的路徑，並刪除同名的 `.incomplete.md`（若存在）。有未完成時，寫到把副檔名換成 `.incomplete.md` 的路徑（預設是 `eval/TOOLS.incomplete.md`），不動 `-report` 路徑上既有的檔案。

### S-10 報告的數字

- GIVEN 4 題、每題 3 次的結果：第一題 3 次嚴格命中；第二題 2 次嚴格命中、1 次呼叫別的工具；第三題 3 次工具命中但參數不符；第四題（標註 `none`）1 次沒有呼叫、1 次呼叫了名稱為 `x|y` 的工具、1 次未完成
- WHEN 產生報告
- THEN 完成狀況那一行以 `INCOMPLETE` 開頭，寫出要求 12 次、完成 11 次、未完成 1 次，下一行列出第四題的 `id`；
  AND 嚴格命中率是 `6/11（55%）`，工具命中率是 `9/11（82%）`；
  AND 逐題表有 4 列；第四題的三次結果是 `none`、`other`、`-`；
  AND 「不一致」欄在第二題與第四題是 `yes`，其餘是 `no`；
  AND 報告不含字串 `x|y`
- Test mapping: `internal/toolselecteval/report_test.go::TestReport_Numbers`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestReport_Numbers' -count=1`

### S-11 未完成的報告不覆蓋完整的報告

- GIVEN 報告路徑上已有一份內容為 `OLD` 的檔案
- WHEN 以全部未完成的結果寫報告；再以全部完成的結果寫報告
- THEN 第一次：報告路徑上的檔案內容仍是 `OLD`；同目錄出現 `.incomplete.md` 檔，內容的命中率都是 `n/a`，完成狀況那一行以 `INCOMPLETE` 開頭；
  AND 第二次：報告路徑上的檔案是新的報告，不含 `INCOMPLETE`；`.incomplete.md` 檔已不存在
- Test mapping: `internal/toolselecteval/report_test.go::TestReport_IncompleteDoesNotOverwrite`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestReport_IncompleteDoesNotOverwrite' -count=1`

## REQ-06 鑑別力檢查

給 `-degrade <工具名>` 時，指令跑兩輪：`normal` 送全部的題；`degraded:<工具名>` 只送「標註工具等於被改的那個工具」的題（6 題、18 次）。兩輪各自依 REQ-04 沿用已有的結果。報告多一節，列出這些題在兩輪的嚴格命中率，並依下列順序判定結論：

1. 任何一輪的這些題有未完成的次：`signal: unknown`，寫明還缺幾次。
2. `normal` 的嚴格命中次數少於 3：`signal: none`，寫明原本的命中率太低，無法比較。
3. `degraded` 的嚴格命中次數小於或等於 `normal` 減 3：`signal: yes`。
4. 其他：`signal: none`，寫明這個量測分不出說明的好壞。

門檻 3 次（約 17 個百分點）是為了不把同一題多次之間的變異當成訊號。`signal: none` 與 `signal: unknown` 時，這一節不得出現「說明有效」之類的結論。`signal` 的值不影響 exit code。

### S-12 鑑別力的結論

- GIVEN 六組結果（degraded 對 normal 的嚴格命中次數，除註明外各 18 次都完成）：9 對 16；13 對 16；15 對 16；16 對 16；1 對 2；degraded 有 2 次未完成
- WHEN 各產生一份報告
- THEN 鑑別力一節的結論依序是 `signal: yes`、`signal: yes`、`signal: none`、`signal: none`、`signal: none`、`signal: unknown`；
  AND 第一份列出 `9/18` 與 `16/18`；
  AND 第五份寫明原本的命中率太低；
  AND 第六份寫出還缺 2 次
- Test mapping: `internal/toolselecteval/report_test.go::TestReport_DiscriminationVerdicts`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestReport_DiscriminationVerdicts' -count=1`

## REQ-07 題庫

題庫 `eval/tool-prompts.yaml` 隨 repo 提供，共 24 題：三個工具各 6 題，`none` 6 題；每一組 6 題中 3 題 `zh`、3 題 `en`。

- 題目的專案 ID 與 MR 編號是虛構的數字。題目文字不含任何真實的專案名稱、主機名稱或人名。
- `args` 的值要與工具輸入 schema 的型別一致。`project_id` 在 schema 裡是字串，題庫要寫成加引號的字串。
- 每個工具的 6 題要涵蓋不同的說法，其中至少 1 題不直接出現工具名稱裡的字。
- `none` 的 6 題是與 MR 有關、但三個工具都做不到的請求（例如合併 MR、在 MR 留言、問 CI 為什麼失敗）。
- `list_findings` 的 6 題中，至少 2 題以 review id 為來源，至少 2 題以專案加 MR 為來源。
- 載入時檢查：檔案不超過 1 MiB；不得有 REQ-03 表以外的欄位；每一題符合 REQ-03 的欄位規則。任何一項不合時指令不執行，不送任何請求，錯誤訊息指出該題的 `id`（或它是第幾題）。

### S-13 隨 repo 的題庫符合組成規則

- GIVEN repo 內的 `eval/tool-prompts.yaml` 與 mcpserver 匯出函式回傳的工具定義
- WHEN 載入題庫
- THEN 載入成功，共 24 題；
  AND 每個工具各 6 題、`none` 6 題，每一組 `zh` 與 `en` 各 3 題；
  AND 每一題 `args` 的參數名稱都存在於該工具的輸入 schema，值的 JSON 型別與 schema 宣告的型別相同
- Test mapping: `internal/toolselecteval/prompts_test.go::TestPrompts_ShippedSetComposition`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestPrompts_ShippedSetComposition' -count=1`

### S-14 不合規則的題庫被拒絕

- GIVEN 下列每一種題庫：兩題的 `id` 相同；`id` 是 `Bad_ID`；`tool` 是不存在的工具名稱；`tool: none` 卻有 `args`；`lang` 是 `jp`；缺 `prompt`；多一個未知欄位 `note`；檔案超過 1 MiB
- WHEN 載入
- THEN 每一種都回錯誤；前七種的錯誤訊息指出有問題的那一題；
  AND 假 provider 沒有被呼叫
- Test mapping: `internal/toolselecteval/prompts_test.go::TestPrompts_InvalidSetsAreRejected`
- Verification command: `go test ./internal/toolselecteval/ -run 'TestPrompts_InvalidSetsAreRejected' -count=1`

## Manual verification

### S-15 真實模型跑一輪

- GIVEN 本機有 `AI_PROVIDER_KEY`
- WHEN 執行 `mrinspect eval -tools -degrade review_history`；額度用完就隔天以同一個指令接著跑，直到 exit code 為 0。同一批題連續兩天都未完成時停下，把那些題的 `id` 與 log 裡的錯誤記在 tasks.md
- THEN 人工確認：`eval/TOOLS.md` 沒有 `INCOMPLETE`；
  AND 逐題表有 24 列；
  AND 鑑別力一節的 `signal` 是 `yes` 或 `none`，把這個值與兩個命中率記在 tasks.md
- Test mapping: manual
- Verification command: `./bin/mrinspect eval -tools -degrade review_history`

## D5 deferred（明列，不進 v1）

- 一次跑多個模型並列比較。
- 多步的工具使用（模型拿到工具結果之後的行為）。
- 強制或禁止工具呼叫的 provider 設定；回報回應的結束原因。
- 依 provider 回應的 `Retry-After` 等待；記住每題的失敗次數並停止重送。
- 狀態檔的鎖與清理。
- 對三個工具輪流做鑑別力檢查並彙整成一張表。
- 輸出品質 eval（另一個 change：`mcp-quality-eval`）。

## Requirements Checklist

- [ ] 一個本機指令，量模型選工具與填參數的命中率
- [ ] 工具定義取自 server 自己的 `tools/list`，不另存一份
- [ ] 計分：工具加關鍵參數都對才算嚴格命中；另列只看工具的命中率；不該呼叫的題，沒呼叫才算對
- [ ] 24 題乘 3 次；三個工具各 6 題加 6 題不該呼叫；中英文各半
- [ ] 結果存本機，額度用完就停，下次接著跑
- [ ] 未完成的次不進命中率的分母
- [ ] 鑑別力檢查由旗標觸發；命中率沒下降時報告寫明量測無訊號
- [ ] 報告呈現同一題多次結果不一致的情況
- [ ] 不進 CI

## Rejected options

- **一次跑多個模型並列。** 請求數乘以模型數，需要多組 key；換設定重跑就能比。
- **只比工具名稱。** 量不到參數填錯。
- **每次都跑鑑別力檢查。** 請求數固定加倍。
- **假設用付費 key、不做續跑。** 免費額度下報告會不完整。
- **壓到一天跑得完的題數。** 每個工具只剩 3 題，一題答錯命中率就掉 33%。
- **兩個 eval 放同一個 change。** 標註資料沒準備好之前整個 change 不能結案。
- **另存一份工具說明給 eval 用。** 會與 server 的說明各自漂移。
- **把標註放進識別鍵。** 改一題的標註就要重送 3 個請求；標註不影響模型收到的內容。
- **題庫路徑、狀態檔路徑、每題次數做成旗標。** 沒有人要求；多三條檢查規則。
- **依語言分組的表。** 每組只有 3 題，數字沒有意義；逐題表已有語言欄。
- **任何差距都算有訊號。** 15/18 對 16/18 在同一題多次之間的變異範圍內。
- **未完成時照樣覆蓋報告。** 會把 repo 裡完整的報告換成不完整的。

## Adjudications

一輪三席抗辯（正確性、失敗模式、精簡），三席都判 REFUTED，本稿為修訂後的版本。修訂未再送審。計畫階段的獨立審查另外找出兩點並已修正：S-05 的回應順序與停止規則衝突；Anthropic SDK 自己會重試。

- REQ-01：REFUTED → 修訂。五個旗標減為三個；刪除「provider 不支援工具呼叫」的規則（不可能觸發）；修正不存在的 `AI_MODEL`。
- REQ-02：REFUTED → 修訂。指名 `OmitHint` 欄位並在三個 provider 的真實請求上驗證（S-03）；加上不重試（含 Anthropic SDK 內建的重試，S-16）、請求間隔、空白回應算未完成（S-05）；取得工具定義的函式不得依賴 GitLab 或 AI（S-04）；不寫對話紀錄與 metrics。
- REQ-03：REFUTED → 修訂。數字以數值比較；計分移到產生報告時。
- REQ-04：REFUTED → 修訂。識別鍵只含模型實際收到的內容；定義雜湊的算法；參數存原始文字；附加前補換行；重複的鍵以最後一行為準；未完成包含沒送出的次；S-07 改成 3 題才測得出停止規則。
- REQ-05：REFUTED → 修訂。未完成的報告寫到另一個檔；模型回傳的工具名稱只以固定詞彙呈現；刪除語言分組表；「不一致」併入逐題表；指明各節涵蓋的變體。
- REQ-06：REFUTED → 修訂。加上 3 次的門檻與「原本命中率太低」的情況。
- REQ-07：REFUTED → 修訂。檢查 `args` 的型別；檔案大小與未知欄位的限制。
- 未採納：狀態檔加鎖、記住每題失敗次數、限制 `-report` 的路徑、拒絕 YAML alias、eval 不讀 `.env`、把 `max tokens` 放進識別鍵。前五項列入已知限制或 D5；理由是這是使用者在自己機器上跑的本機工具，輸入檔由使用者自己維護。
- 2026-12-21 修訂（實作後的整體審查）：REQ-04 加送出的順序；REQ-06 的 `degraded` 一輪只送被改工具的題；S-08 補一個情況；新增 S-17。
