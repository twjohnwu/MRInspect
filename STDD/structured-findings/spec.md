---
status: approved
approved_date: 2026-12-19
approved_fingerprint: 4693781600e80f6bc5b79fff406d3ec3552f64c252fdca38c9fc52869eab6955
design_ux_fingerprint: null
language: zh-TW
---
# structured-findings — 每種審查模式都回傳結構化 findings，note 內附機器可讀區塊

## 背景與價值

審查結果目前只以 markdown 字串離開 reviewer：multi 模式在 `lane.Render` 之後就丟掉 `[]lane.MergedFinding`，single 模式從頭到尾只有文字。想用程式讀 findings 的消費者（後續的 MCP server、eval 的評分）拿不到資料。

本 change 讓 single、reflect、multi 三種模式都把 findings 以同一個型別交給呼叫端，並在貼出的 note 最後加一行隱藏註解，讓之後能從 GitLab note 讀回同一份 findings。

代價：single 與 reflect 模式的模型輸出會多一段 JSON，輸出 token 增加。

## 已知限制（本 change 接受）

- **模型開始寫 JSON 區塊後，分隔行之後的內容不貼。** 回覆恰有一行分隔行，且其後沒有內容或以 fence 開頭行起始時，note 只貼分隔行之前的文字，即使 JSON 寫壞或被輸出上限截斷在中途（見 REQ-02）。模型在 JSON 區塊之後多寫的文字因此不會出現在 note。被審 diff 若誘使模型提早寫分隔行與 fence 開頭行，其後的審查文字會被丟掉；剩下的文字未通過 `ValidateReviewContent` 時照既有規則重試。其他情況（沒有分隔行、多行分隔行、分隔行之後接的不是 fence 開頭行）整份回覆原樣貼出，人可能在 note 裡看到 JSON。發生率由 S-11 量測。
- **single 的 findings 不保證與可見審查說的是同一件事。** JSON 與 markdown 是同一次回覆的兩個部分，程式不比對兩者的內容。被審 diff 可以誘使模型讓兩者不同。因此 findings 一律視為不受信任的資料（見 Domain Language）。multi 模式沒有這個問題：note 與 findings 出自同一份資料。
- **分隔行寫在未關閉的 code fence 內時仍會切開。** 切開後審查文字一行不少，findings 照常取得，但 note 的顯示可能變差：外層 fence 若原本靠 JSON 區塊的結尾 fence 行關閉，切開後它就不再關閉，footer 會被顯示成 code block 裡的文字。為了不讓 findings 區塊那一行 base64 跟著露出，REQ-05 在貼出的內容 fence 行數為奇數時不寫區塊；這條規則只數以三個反引號開頭的行，`~~~` 或縮排的 fence 不在內，那些情況下 base64 仍可能被人看到。這不是注入：那一行只有固定前後綴與 base64。另外，切開後 JSON 不再計入驗證，所以原本會因 JSON 內容而驗證失敗的回覆可能改為通過。程式不追蹤 fence 的開與關。
- **diff 可以讓 findings 不可用。** 被審 diff 若誘使模型多寫一行分隔行，結果是 `available=false`，整份回覆（含 JSON）照貼。
- **區塊內是未經清理的原文。** 可見 note 上的模型文字經過 `SanitizeInput`：`<`、`>` 被跳脫，`javascript:`、`on…=`、`<script` 這類字樣被移除。findings 區塊解開後是沒有經過這些處理的原文。讀區塊的程式必須自己做跳脫與清理。
- **區塊內有兩種值不會出現在可見 note 上。** multi 模式的 note 不顯示 `endLine`；位置無法對應到 diff 的 finding，note 上顯示「location-unverifiable」而不顯示 `line`。區塊照樣帶這兩個值，它們同樣是不受信任的模型輸出。
- **沒有 findings 區塊不代表沒有 finding。** 區塊可能因解析失敗或大小上限而省略。消費者必須把「沒有區塊」當成「未知」。

## 與既有 spec 的關係

- **incremental-review「模型輸出一律經過 `SanitizeInput`」的例外。** findings 區塊含模型輸出，放在 `SanitizeInput` 之外。邊界見 REQ-05：區塊整行只由固定前後綴與 base64 字元組成，不可能帶出 HTML、markdown，或偽造 marker 行與 state 行。
- **incremental-review「footer、header、state comment 不含路徑、key、URL」的例外。** findings 區塊的內容是模型輸出，可能含路徑、URL，或模型引用的程式片段。這與可見審查內容屬同一類資訊；區塊不含程式自己的設定值或憑證。區塊只序列化 REQ-05 列出的欄位。
- incremental-review S-02（開關關閉時 note body 等於 golden 常數）維持成立：該測試的模型回覆沒有 findings JSON，所以不會寫區塊。
- multi-lane-review S-26（prompt golden 逐位元組相同）、S-28（self-reflection 只在 single 模式，`Generate` 呼叫次數）、S-42（未知 severity 轉為 `medium`）維持成立。
- review-quality-eval：`EvalOutcome` 只新增欄位；eval 報告中每個成功的 mode-run 段落多一行 findings 摘要（見 REQ-04），其餘內容不變；既有的整份報告比對測試要跟著加這一行。

## 凍結介面（本 change 不得變更）

- `ComposeReviewPrompt` 與 `ComposeLanePrompt` 的輸出文字；`internal/prompt/testdata/` 下的 golden 檔。
- `LaneOutputContract` 的文字；每個 lane prompt 的內容；`lane.Parse` 的行為。
- `ReviewNoteMarker`、`FormatState`、`ParseState`、`SelectPrior` 的行為；marker 在第一行、state 行緊接其後。
- `SanitizeInput`、`cleanResponse`、`ValidateReviewContent` 的行為，以及現有內容與 footer 經過它們的方式。
- `lane.Render` 的輸出；footer 文字。
- `postErrorComment` 貼出的錯誤 note。
- 增量模式判定「乾淨」的條件（`assessRun`）。
- GitLab 寫入呼叫的次數：本 change 不增加任何 `PostNote` 或 `UpdateNote` 呼叫，一次 `Run` 至多一次。

## Domain Language

| Term | Exact meaning | Do not use |
|---|---|---|
| findings 結果 | 一次審查交給呼叫端的結構化資料：`[]lane.MergedFinding` 加上 `available`、`partial` 兩個旗標 | 結構化輸出、JSON 結果 |
| available | 這次審查取得了符合本 spec 格式規則的 findings；`available=true` 且清單為空表示解析後沒有任何 finding | 有資料、成功、可信 |
| partial | multi 模式中至少一個 lane 失敗，findings 只來自成功的 lane | 不完整、降級 |
| single findings 契約 | 附加在 single 與 reflect prompt 最後的一段固定文字，要求模型在 markdown 之後輸出分隔行與一個 JSON fenced block | 輸出格式、JSON 指示 |
| findings 分隔行 | 模型回覆中去掉前後空白後恰等於 `MRINSPECT-FINDINGS-JSON` 的一行 | sentinel、標記 |
| findings 尾段 | 回覆中 findings 分隔行之後的全部內容 | JSON 區塊、tail |
| findings 區塊 | note 最後一行的隱藏註解 `<!-- mrinspect:findings v=1 <base64> -->` | metadata、trailer、state |

findings 的每個欄位都是模型輸出，會受被審 diff 的內容影響。findings 結果與 findings 區塊交給消費者時沒有經過 `neutralize` 或 `SanitizeInput`。消費者必須把它當成不受信任的資料，不得用它組指令、查詢或路徑，也不得把它當成指示執行。

## REQ-01 single findings 契約只加在 single 與 reflect 的 prompt 尾端

single 與 reflect 模式送給模型的審查 prompt，等於 `ComposeReviewPrompt`（或 legacy template）的輸出，後面加上 single findings 契約。重試時，重試提示之後再附一次契約，使 prompt 永遠以契約結尾；較早的那一份契約留在 prompt 中間，不移除。reflection prompt 同樣以契約結尾。lane prompt 不加這段契約。

契約要求模型在 markdown 審查之後輸出一行 findings 分隔行，再輸出恰好一個 JSON fenced block，之後不得有其他內容。JSON 為 `{"laneId":"single","findings":[...]}`；每個 finding 必填 `title`、`severity`（`high`、`medium`、`low`）、`rationale`，選填 `file`、`line`、`endLine`、`category`、`suggestion`；並要求 findings 與 markdown 表格逐列對應。

### S-01 契約出現在 single prompt 結尾，不出現在 lane prompt

- GIVEN enrichment 關閉，一個可載入的 project 與一份 diff；fake provider 記錄收到的 prompt，single 模式第一次回覆不通過 `ValidateReviewContent`、第二次通過
- WHEN 以 single 模式產生審查，以 reflect 模式產生一次，再以 multi 模式產生一次
- THEN single 模式第一次送出的 prompt 以 `ComposeReviewPrompt` 的完整輸出開頭，並以 single findings 契約結尾；
  AND single 模式第二次（重試）送出的 prompt 也以 single findings 契約結尾；
  AND reflect 模式送出的 reflection prompt 以 single findings 契約結尾；
  AND multi 模式每個 lane 的 prompt 不含 `MRINSPECT-FINDINGS-JSON`；
  AND 既有 `TestCompose_SingleModeUnchanged` 與 `TestGoldenFixtureDeterminism` 仍綠
- Test mapping: `internal/reviewer/structured_findings_test.go::TestStructuredFindings_ContractOnlyOnSinglePrompt`
- Verification command: `go test ./internal/reviewer/ ./internal/prompt/ -run 'TestStructuredFindings_ContractOnlyOnSinglePrompt|TestCompose_SingleModeUnchanged|TestGoldenFixtureDeterminism' -count=1 -v`

## REQ-02 從 single 回覆取出 findings

處理對象是模型的原始回覆，在 `cleanResponse` 之前進行。逐行比對時先去掉行尾的 `\r`。只有下列條件全部成立時才「切開」回覆，並依序檢查：

1. 回覆中恰好有一行 findings 分隔行；
2. findings 尾段去掉前後空白後，第一行去掉行尾空白後恰等於三個反引號或三個反引號接小寫 `json`，最後一行恰等於三個反引號，中間沒有任何以三個反引號或三個 `~` 開頭的行（先去掉前導空白再比對）；
3. 這兩行之間的內容去掉前後空白後，是單一個頂層 JSON 物件：以 `{` 開頭，且 Go 的 `json.Valid` 為真；
4. `lane.Parse` 以預設上限解析該內容成功，且 `laneId` 等於 `single`。

切開時，審查文字是分隔行之前的內容（去掉結尾空白），findings 取 `lane.Parse` 的結果原樣使用（未知 severity 轉為 `medium`、過長欄位截斷、缺 `title` 或 `rationale` 的 finding 被丟棄，都不算失敗），每個 finding 的 `ReportedBy` 為 `["single"]`，findings 結果為 `available=true`。沒有 finding 時清單是空清單，不是 null。

任一條件不成立時 findings 結果為 `available=false`，審查文字依下列規則決定：

- 條件 1 成立，且 findings 尾段去掉前後空白後是空的，或其第一行去掉行尾空白後恰等於三個反引號或三個反引號接小寫 `json`：審查文字是分隔行之前的內容（去掉結尾空白），findings 尾段不貼。回覆被輸出上限截斷在 JSON 中途屬於這一類。
- 其餘情況：審查文字是完整的原始回覆。

之後的 `cleanResponse` 與 `ValidateReviewContent` 作用在審查文字上。審查文字未通過驗證時照既有規則重試；切開後 JSON 不再計入驗證的長度，這是預期行為。findings 結果來自最後被採用的那一次回覆。不得為了 findings 多呼叫一次模型。

一次審查最後採用的那一份回覆為 `available=false` 時，記一筆訊息含 `structured findings unavailable` 的 Warn，帶 `reason` 欄位，值依第一個不成立的條件為 `no_separator`、`multiple_separators`、`bad_fence`、`invalid_json`、`parse_failed` 之一（兩個 fence 行之間的內容超過 `lane.Parse` 的大小上限時不做條件 3 的檢查，直接屬於 `parse_failed`；超過數量或深度上限也屬於 `parse_failed`，但巢狀深到 `json.Valid` 本身就失敗時屬於 `invalid_json`）。Warn 另帶布林欄位 `tail_dropped`：findings 尾段沒有貼出時為 true，審查文字是完整的原始回覆時為 false。除這兩個欄位外不帶其他欄位，不含回覆內容或解析錯誤的文字。其他回覆（重試中被捨棄的、reflect 模式中最後沒被採用的）不記這筆 Warn。

### S-02 合法回覆：取得 findings，貼出的文字不含 JSON

- GIVEN enrichment 關閉；fake provider 回覆一份合法的 markdown 審查，後接 findings 分隔行與一個 JSON fenced block，內含 2 個 finding：一個 `severity` 為 `high`，一個為 `critical`
- WHEN 以 single 模式執行 `Run`
- THEN 貼出的 note 不含 `MRINSPECT-FINDINGS-JSON`，也不含 `"laneId"`；
  AND findings 結果為 `available=true`、`partial=false`，2 個 finding 的 `title`、`file`、`line` 與回覆相同，severity 依序為 `high`、`medium`，`ReportedBy` 為 `["single"]`；
  AND log 沒有含 `structured findings unavailable` 的 Warn；
  AND `Generate` 被呼叫 1 次
- Test mapping: `internal/reviewer/structured_findings_test.go::TestStructuredFindings_SingleParsesAndStrips`
- Verification command: `go test ./internal/reviewer/ -run 'TestStructuredFindings_SingleParsesAndStrips' -count=1 -v`

### S-03 findings 不可用的情況：審查文字依表格決定

- GIVEN enrichment 關閉，`Incremental.Enabled=false`，沒有 RAG store；表格驅動的回覆，見 Decision tables「single 回覆的處理」中 Scenario 為 S-03 的各列，每一列分隔行之前的 markdown 部分都能通過 `ValidateReviewContent`；每一列的 markdown 部分含一個該列獨有的記號字串，分隔行之後有內容的列在該內容中另含第二個該列獨有的記號字串
- WHEN 以 single 模式執行 `Run`
- THEN 每一列貼出的 body 等於 `ReviewNoteMarker`、換行、`SanitizeInput(cleanResponse(審查文字)+footer)` 三者相接，其中審查文字依該表「審查文字」欄，是完整的原始回覆或分隔行之前的內容（去掉結尾空白）；
  AND 「審查文字」欄為「分隔行之前」的各列，貼出的 body 不含 `MRINSPECT-FINDINGS-JSON`，也不含該列的第二個記號字串；
  AND findings 結果為 `available=false`；
  AND log 有一筆含 `structured findings unavailable` 的 Warn，其 `reason` 與 `tail_dropped` 符合該表；所有 log 記錄都不含該列的任何記號字串；
  AND `Generate` 被呼叫 1 次
- Test mapping: `internal/reviewer/structured_findings_test.go::TestStructuredFindings_SingleKeepsFullTextWhenNotSplit`
- Verification command: `go test ./internal/reviewer/ -run 'TestStructuredFindings_SingleKeepsFullTextWhenNotSplit' -count=1 -v`

### S-04 重試時 findings 來自被採用的那一次

- GIVEN enrichment 關閉；fake provider 第一次回覆的 markdown 不通過 `ValidateReviewContent`，但帶合法 findings（標題 `first`）；第二次回覆合法，帶 findings（標題 `second`）
- WHEN 以 single 模式執行 `Run`
- THEN 貼出的審查文字來自第二次回覆；
  AND findings 結果為 `available=true`，只有標題 `second`；
  AND `Generate` 被呼叫 2 次
- Test mapping: `internal/reviewer/structured_findings_test.go::TestStructuredFindings_RetryUsesAdoptedAttempt`
- Verification command: `go test ./internal/reviewer/ -run 'TestStructuredFindings_RetryUsesAdoptedAttempt' -count=1 -v`

## REQ-03 reflect 模式的 findings 跟著最後採用的審查文字

reflection 回覆同樣依 REQ-02 處理。`REVIEW VALIDATED` 的判斷作用在 REQ-02 處理後的審查文字上，不看 findings 尾段。最後採用哪一份審查文字，findings 結果就來自那一份回覆。multi 降級為 single 且開啟 self-reflection 時，適用同一條規則。本 change 不改變 reflection 的模型呼叫次數。

### S-05 reflect 的各種結果

- GIVEN enrichment 關閉，reflect 模式；第一次回覆含合法 findings（1 個 finding，標題 `first`）；表格驅動，見 Decision tables「reflect 的 findings 來源」
- WHEN 執行 `Run`
- THEN 每一列貼出的審查文字、findings 結果、`Generate` 呼叫次數都符合該表；
  AND 第一列的 log 沒有含 `structured findings unavailable` 的 Warn；
  AND 既有 `TestRun_SelfReflectionOnlyInSingleMode` 與 `TestSelfReflect_InvalidReflectionKeepsOriginal` 仍綠
- Test mapping: `internal/reviewer/structured_findings_test.go::TestStructuredFindings_ReflectFollowsAdoptedText`
- Verification command: `go test ./internal/reviewer/ -run 'TestStructuredFindings_ReflectFollowsAdoptedText|TestRun_SelfReflectionOnlyInSingleMode|TestSelfReflect_InvalidReflectionKeepsOriginal' -count=1 -v`

## REQ-04 每種模式都把 findings 結果交給呼叫端

multi 模式的 findings 結果是送進 `lane.Render` 的同一份 `[]lane.MergedFinding`。`available=true` 的條件：至少一個 lane 成功，且這次輸出沒有因必要內容被擠掉而改為失敗訊息（`RAGOnNormativeEviction` 為 `fail` 的路徑）。有 lane 失敗時 `partial=true`。multi 降級為 single 時，採用 single 的 findings 結果。

`EvalOutcome` 新增 findings 結果欄位。eval 報告在每個成功的 mode-run 段落加一行：`Findings: available=<bool> partial=<bool> count=<n>`。失敗的 mode-run 段落不加。

### S-06 三種模式經 RunForEval 都回傳 findings

- GIVEN enrichment 關閉；fake provider：single 與 reflect 的回覆含 1 個 finding；multi 的兩個 lane 各回 1 個 finding，兩者的 `file` 與 `category` 都不同
- WHEN 分別以 `single`、`reflect`、`multi` 呼叫 `RunForEval`
- THEN 三次的 `EvalOutcome` 都帶 `available=true` 的 findings 結果；single 與 reflect 各 1 個，multi 2 個且順序與 `ReviewText` 中表格的列順序相同；
  AND multi 中兩個 lane 都回報零個 finding 時，結果為 `available=true`，清單是長度 0 的非 nil 清單；
  AND multi 中讓一個 lane 失敗時，結果為 `available=true`、`partial=true`、1 個 finding；
  AND multi 中兩個 lane 都失敗時，結果為 `available=false`，且 `RunForEval` 與本 change 之前一樣回傳 error；
  AND multi 中 `RAGOnNormativeEviction=fail` 且有必要內容被擠掉時，結果為 `available=false`；
  AND multi 因 lanes 設定無法載入而降級為 single 時，結果等於 single 回覆的 findings
- Test mapping: `internal/reviewer/structured_findings_test.go::TestStructuredFindings_AllModesReturnFindings`
- Verification command: `go test ./internal/reviewer/ -run 'TestStructuredFindings_AllModesReturnFindings' -count=1 -v`

### S-07 eval 報告列出每個 mode-run 的 findings 摘要

- GIVEN 兩個 fixture；fake provider 讓第一個 fixture 的 single 回覆含 2 個 finding、reflect 模式的兩次回覆都沒有分隔行；第二個 fixture 的 single 與 reflect 執行都收到 provider error 而失敗
- WHEN 以 `single,reflect` 兩個模式跑 eval 並產生報告
- THEN 報告中第一個 fixture 的 single 段落有一行 `Findings: available=true partial=false count=2`；
  AND 第一個 fixture 的 reflect 段落有一行 `Findings: available=false partial=false count=0`；
  AND 第二個 fixture 的兩個段落都沒有 `Findings:` 行，內容與本 change 之前相同；
  AND 既有 `TestWriteReport_OnePromptBreakdownOutputUnchanged` 的預期字串只多出這一行 `Findings:`，其餘逐字相同；`internal/evalrun` 的其他測試不需修改即仍綠
- Test mapping: `internal/evalrun/evalrun_findings_test.go::TestEvalReport_ListsFindingsSummary`
- Verification command: `go test ./internal/evalrun/ -count=1 -v`

## REQ-05 note 最後一行是 findings 區塊

findings 結果為 `available=true` 時，`postReviewWithFooter` 與 `postIncrementalNote` 貼出的 body 在最後加一個換行與一行 findings 區塊，位於 `SanitizeInput` 之外。格式：

`<!-- mrinspect:findings v=1 <payload> -->`

`<payload>` 是 compact JSON `{"partial":<bool>,"findings":[...]}` 的標準 base64（含 padding）。每個 finding 只序列化這些欄位：`title`、`severity`、`rationale`、`file`、`line`、`endLine`、`category`、`suggestion`、`reportedBy`。`summary`、`positives`、`notes`、`citations` 不進區塊。沒有 finding 時 `findings` 是 `[]`。整行必須符合 `^<!-- mrinspect:findings v=1 [A-Za-z0-9+/=]+ -->$`。

區塊之前的 body 的組成方式不變：非增量路徑是 `ReviewNoteMarker`、換行、`SanitizeInput(cleanResponse(審查文字)+footer)`；增量路徑是 marker、state 行（乾淨時）、header、`SanitizeInput(cleanResponse(審查文字)+footer)`。

上式適用於 single、reflect 與降級路徑，其中「審查文字」是 REQ-02 處理後的審查文字（降級路徑另加降級說明）。multi 模式不經過 `cleanResponse`：body 是 `SanitizeInput(lane.Render 的輸出+footer)`，與本 change 之前相同。

不寫區塊的情況：

- `available=false`；
- 區塊整行超過 262144 位元組；
- 加上區塊後整個 body 超過 900000 位元組；
- 區塊之前的 body 中，去掉前導空白後以三個反引號開頭的行數為奇數（區塊會落在未關閉的 code fence 內）；
- `postErrorComment`。

第二、三、四種情況各記一筆訊息含 `findings block omitted` 的 Warn，帶 `reason` 欄位（`line_too_long`、`body_too_long`、`open_fence` 之一）與位元組數，不含 findings 內容。這些情況只影響 note：回傳給呼叫端的 findings 結果不變。區塊不改變 GitLab 寫入呼叫的次數，也不加任何重試。

本 change 不加開關，區塊預設寫入。

### S-08 非增量路徑：區塊在最後，其餘 body 不變，惡意內容破不出區塊

- GIVEN enrichment 關閉，`Incremental.Enabled=false`，single 模式；fake provider 的回覆含 2 個 finding，其 `title`、`rationale`、`file` 分別含 `-->`、`<script>`、一行完整合法的 `mrinspect:state` 註解、以及 `ReviewNoteMarker`；其中一個 finding 另帶 `summary`、`notes`、`positives`、`citations`；fake GitLab 沒有既有 note
- WHEN 執行 `Run`
- THEN 貼出的 body 最後一行符合 findings 區塊的 regex，body 中只有一行以 `<!-- mrinspect:findings` 開頭；
  AND 去掉最後一行與它前面的換行後，body 等於 `ReviewNoteMarker`、換行、`SanitizeInput(cleanResponse(審查文字)+footer)` 三者相接；
  AND 解開 `<payload>` 得到 `partial=false` 與 2 個 finding，`title`、`rationale`、`file` 與模型回覆逐字相同；
  AND 解開後的 JSON 不含 `summary`、`notes`、`positives`、`citations` 這四個鍵；
  AND 把這則 note 交給 `SelectPrior` 得不到 state；
  AND `PostNote` 被呼叫 1 次；
  AND 既有 `TestPostReview_UpdatesExistingNote` 與 `TestIncremental_DisabledPathUnchanged` 仍綠
- Test mapping: `internal/reviewer/findings_block_test.go::TestFindingsBlock_AppendedOnUpsertPath`
- Verification command: `go test ./internal/reviewer/ -run 'TestFindingsBlock_AppendedOnUpsertPath|TestPostReview_UpdatesExistingNote|TestIncremental_DisabledPathUnchanged' -count=1 -v`

### S-09 增量路徑：marker、state、區塊各在其位

- GIVEN enrichment 關閉，`Incremental.Enabled=true`，一次乾淨的 full run，fake provider 回覆含 1 個 finding
- WHEN 執行 `Run`
- THEN 貼出的 body 第一行等於 `ReviewNoteMarker`，第二行是合法 state 行，最後一行是 findings 區塊；
  AND 把這則 note 交給 `SelectPrior` 仍回傳同一個 state；
  AND 以另一組全新的 fake（沒有既有 note）跑一次回覆沒有 findings 分隔行的乾淨 full run，貼出的 body 仍有 state 行、沒有 findings 區塊；
  AND `PostNote` 每次 `Run` 各被呼叫 1 次；
  AND 既有 `TestIncremental_*` 與 `TestIncrementalRules_*` 仍綠
- Test mapping: `internal/reviewer/findings_block_test.go::TestFindingsBlock_IncrementalLayout`
- Verification command: `go test ./internal/reviewer/ -run 'TestFindingsBlock_IncrementalLayout|TestIncremental' -count=1 -v`

### S-10 不寫區塊的情況

- GIVEN enrichment 關閉，`Incremental.Enabled=false`；表格驅動五列：(a) single 回覆沒有分隔行；(b) findings 編碼後整行超過 262144 位元組；(c) 區塊整行未超過 262144 位元組，但加上區塊後整個 body 超過 900000 位元組；(d) 審查失敗，走 `postErrorComment` 且錯誤 note 確實被貼出；(e) single 回覆的審查文字開了一個三個反引號的 fence 沒有關閉，分隔行與合法的 JSON fenced block 接在其後；每一列使用獨立的 fake
- WHEN 執行 `Run`
- THEN 五列貼出的 body 都不含 `mrinspect:findings`；
  AND 列 (b) 與列 (c) 的 body 等於 `ReviewNoteMarker`、換行、`SanitizeInput(cleanResponse(審查文字)+footer)` 三者相接；
  AND 列 (b) 與列 (c) 的 log 各有一筆含 `findings block omitted` 的 Warn；
  AND 列 (a)、(b)、(c) 的 GitLab 寫入呼叫（`PostNote` 或 `UpdateNote`）各 1 次
  AND 列 (e) 的 findings 結果為 `available=true`，貼出的 body 不含 `MRINSPECT-FINDINGS-JSON`，log 有一筆 `reason` 為 `open_fence` 的 `findings block omitted` Warn，GitLab 寫入呼叫 1 次
- Test mapping: `internal/reviewer/findings_block_test.go::TestFindingsBlock_Omitted`
- Verification command: `go test ./internal/reviewer/ -run 'TestFindingsBlock_Omitted' -count=1 -v`

## Decision tables

### single 回覆的處理

| 回覆內容 | 審查文字 | findings 結果 | Warn 的 `reason` | `tail_dropped` | Scenario |
|---|---|---|---|---|---|
| 合法 markdown＋一行分隔行＋一個內容為單一 JSON 物件的 fenced block | 分隔行之前 | `available=true` | 無 | 無 | S-02 |
| 沒有分隔行 | 完整回覆 | `available=false` | `no_separator` | false | S-03 |
| 兩行分隔行 | 完整回覆 | `available=false` | `multiple_separators` | false | S-03 |
| 分隔行之後接一段文字，沒有 fenced block | 完整回覆 | `available=false` | `bad_fence` | false | S-03 |
| 分隔行是回覆的最後一行 | 分隔行之前 | `available=false` | `bad_fence` | true | S-03 |
| 分隔行之後是 fence 開頭行與不完整的 JSON，沒有結尾 fence 行（輸出被截斷） | 分隔行之前 | `available=false` | `bad_fence` | true | S-03 |
| 分隔行之後的 fenced block 後面還有文字 | 分隔行之前 | `available=false` | `bad_fence` | true | S-03 |
| 分隔行之後有兩個 fenced block | 分隔行之前 | `available=false` | `bad_fence` | true | S-03 |
| fenced block 內是一個 JSON 物件，後面接一段文字 | 分隔行之前 | `available=false` | `invalid_json` | true | S-03 |
| fenced block 內是 JSON 陣列，其中一個元素是合法的 findings 物件 | 分隔行之前 | `available=false` | `invalid_json` | true | S-03 |
| JSON 合法，但 `laneId` 不是 `single` 或沒有 `laneId` | 分隔行之前 | `available=false` | `parse_failed` | true | S-03 |

### reflect 的 findings 來源

| 第二次呼叫的結果 | 採用的審查文字 | findings 結果 | `Generate` 次數 | Scenario |
|---|---|---|---|---|
| 審查文字含 `REVIEW VALIDATED`，沒有分隔行 | 第一次 | `available=true`，標題 `first` | 2 | S-05 |
| 審查文字含 `REVIEW VALIDATED`，後接合法的 findings 尾段（標題 `second`） | 第一次 | `available=true`，標題 `first` | 2 | S-05 |
| 合法的修正版，含合法 findings（標題 `second`） | 第二次 | `available=true`，標題 `second` | 2 | S-05 |
| 合法的修正版，沒有分隔行 | 第二次 | `available=false` | 2 | S-05 |
| 合法的修正版，其 findings 尾段的 `rationale` 含字串 `REVIEW VALIDATED` | 第二次 | `available=true`，標題 `second` | 2 | S-05 |
| 修正版未通過 `ValidateReviewContent` | 第一次 | `available=true`，標題 `first` | 2 | S-05 |
| 第二次呼叫回傳 error | 第一次 | `available=true`，標題 `first` | 2 | S-05 |
| project 載入失敗，不做 reflection | 第一次 | `available=true`，標題 `first` | 1 | S-05 |

## Manual verification

### S-11 真實模型下的 JSON 產出率與一致性

- GIVEN 本機有 AI key，`eval/fixtures` 的 4 個 review fixtures
- WHEN 在本 change 之前與之後各跑一次 `mrinspect eval`（single 與 reflect 模式）
- THEN 人工比對：之後的 `ReviewText` 章節結構與之前相同；
  AND 從報告的 `Findings:` 行記錄 8 次執行中 `available=true` 的次數；
  AND 對 `available=false` 的每一次，從 log 記下 `reason`，並記錄 `ReviewText` 中是否出現 JSON；
  AND 對 `available=true` 的每一次，記錄 `count` 與 `ReviewText` 中 findings 表格的資料列數是否相同
- Test mapping: manual
- Verification command: `./bin/mrinspect eval --fixtures eval/fixtures --modes single,reflect --report /tmp/sf-eval.md`

## D5 deferred（明列，不進 v1）

- 從 note body 讀回 findings 區塊的函式。移到 MCP server 的 change，與它唯一的呼叫端一起做。該 change 必須處理：以 bot 的數字 `author.id` 認定作者（不用 username）；非增量路徑會原地更新 note，所以不能用 `created_at == updated_at` 當信任依據；讀回後重新套用 `lane.Parse` 的上限；比對前去掉行尾的 `\r`；沒有區塊時回報「未知」，不回報零個 finding。
- 比對 JSON 與可見 markdown 的內容。先看 S-11 量到的不一致率，再決定要不要做。
- JSON 解析失敗時重試模型。
- 跨審查穩定的 finding ID（v1 以清單順序為準）。
- 從沒有區塊的舊 note 解析 markdown 表格。
- 關閉區塊的開關。
- enrichment 開啟時的自動化情境（enrichment 只替換模型呼叫，回覆仍走 REQ-02）。
- 區塊因非大小原因被 GitLab 拒絕時的處理（v1 與任何貼文失敗相同）。

## Requirements Checklist

- [ ] single 模式輸出結構化 findings（REQ-01、REQ-02）
- [ ] 模型未開始寫 JSON 區塊時不丟任何審查文字；開始寫之後只貼分隔行之前的文字（S-03）
- [ ] reflect 模式的 findings 與採用的回覆一致（REQ-03）
- [ ] 三種模式都把 findings 交給呼叫端（REQ-04）
- [ ] eval 報告看得到 findings 是否可用與數量（S-07）
- [ ] note 內有機器可讀區塊，預設開（REQ-05）
- [ ] 區塊只含白名單欄位（S-08）
- [ ] 既有 spec 的兩個例外明列（「與既有 spec 的關係」）
- [ ] 從 note 讀回區塊：延後到 MCP server 的 change（D5）

## Rejected options

- 解析 single 的 markdown 表格取得 findings：不改 prompt，但保真度低，模型格式飄移就失敗。使用者選了 prompt 加 JSON。
- single 內部改跑單一 `code-diff` lane：預設 CI 的 note 外觀與內容會整個改變。
- 區塊預設關、以 `MRI_*` 開關控制：沒開的專案讀不到 CI 結果。使用者選了預設開。
- 註解內放明文 JSON：內容含 `-->` 會提前結束註解。
- 可見的 fenced 區塊並經過 `SanitizeInput`：人會看到一長串資料，且 `SanitizeInput` 會破壞 JSON。
- 把契約加進 `ComposeReviewPrompt`：lane prompt 內部也呼叫它，會讓每個 lane 重複收到契約，並打破 prompt golden。
- 分隔行之後的內容一律移除：被審 diff 可誘使模型提早輸出分隔行，之後的真正審查會被靜默丟掉。（2026-12-19 修訂：使用者接受其中一部分。分隔行之後沒有內容或緊接 fence 開頭行時，尾段不貼；見 REQ-02 與已知限制。）
- 沒有分隔行時改用「最後一個 fenced block」當 JSON：模型沒輸出 JSON 時，最後一個 fenced block 是審查裡的程式碼建議，切掉會破壞 note。
- 只靠 `lane.Parse` 判斷尾段：它在內容不是單一物件時會退而取最後一個 `{...}`，fenced block 內夾帶的文字或其他陣列元素會被丟掉。所以先要求內容是單一個頂層 JSON 物件。
- JSON 不帶 `laneId`：`lane.Parse` 要求這個欄位，不帶就得另寫一套解析。
- payload 內再放 `v` 與 `mode`：`v` 已在前綴；`mode` 沒有消費者。
- 比對 JSON 與 markdown 表格的 severity 數量：只約束三個整數，擋不住內容不同的假審查；可被故意弄失敗來關掉 findings；與 `lane.Parse` 的正規化互相矛盾；還要解析模型寫的表格，而兩個 prompt 範本的表格欄數不同。
- 追蹤 code fence 的開與關，分隔行在未關閉的 fence 內就不切：連改三輪（偶數計數、加回、逐行追蹤），每一版都有繞法或誤判。其餘條件已保證被切掉的只有分隔行與一個 JSON 物件，所以它擋的只是「藏在 fence 內的 JSON 變成可用的 findings」，而 findings 本來就視為不受信任。
- 帶區塊的貼文失敗時去掉區塊重貼：`PostNote` 不是冪等的，逾時後重貼會產生兩則 note，還會遮蔽真正的錯誤。改為貼之前檢查長度。

## Adjudications

第一次抗辯（初稿，三個視角各一份）與 council 第 1 輪（修訂稿，安全席以 Codex 執行）。

- REQ-01: 初稿 REFUTED → 修訂（`laneId:"single"` 外層、重試時契約仍在結尾、指名實際存在的 golden 測試）。council 第 1 輪 3/3 SURVIVED。
- REQ-02: 初稿 REFUTED → 改為條件全成立才切。council 第 1 輪 0/3 → 再修訂：拿掉 severity 數量檢查與偶數 fence 條件；新增「fenced block 內容整體為合法 JSON」；Warn 帶 `reason`；明訂驗證作用在審查文字上。
- REQ-03: 初稿 REFUTED → 表格補為 7 列，`REVIEW VALIDATED` 只看審查文字。council 第 1 輪 2/3 SURVIVED；安全席的駁回理由（可見文字與 findings 可以說不同的事）無法以便宜的檢查解決，列為已知限制。
- REQ-04: 初稿 REFUTED → 必要內容被擠掉的路徑改為 `available=false`。council 第 1 輪 3/3 SURVIVED；另加 eval 報告的 findings 摘要行，否則 S-11 無法執行。
- REQ-05: 初稿修訂後，council 第 1 輪 0/3 → 再修訂：區塊只序列化白名單欄位；拿掉失敗重貼，改為貼之前檢查整個 body 的長度；路徑例外改寫為「模型輸出，與可見審查同類」。
- 原 REQ-06（讀回函式）: REFUTED → 移到 D5。

council 第 2 輪（安全席以 Codex 執行）：REQ-01 3/3、REQ-02 1/3、REQ-03 3/3、REQ-04 2/3、REQ-05 2/3。修訂如下。

- REQ-02: 加回「分隔行不在未關閉的 code fence 內」的條件（第 1 輪拿掉是錯的：未關閉的 fence 內寫分隔行與 JSON，其餘條件都會成立）；JSON 內容改為必須是單一個頂層物件（`json.Valid` 擋不住陣列）；S-03 改用記號字串驗證 log 不洩漏回覆；Warn 只記最後採用的那一份回覆；逐行比對去掉 `\r`。
- REQ-04: 正確性席駁回 → eval 報告的 `Findings:` 行只加在成功的 mode-run；明訂既有整份比對測試的預期字串要加這一行。
- REQ-05: 安全席駁回 → 「區塊內是未跳脫的原文」列為已知限制，不再宣稱區塊與可見 note 揭露相同；凍結介面改為「至多一次」寫入呼叫。安全席另兩個理由（重複 note、可見 body 超過 GitLab 上限）是既有行為，列在下方。

council 第 3 輪（最後一輪，安全席以 Codex 執行）：REQ-01 3/3、REQ-02 2/3、REQ-03 2/3、REQ-04 2/3、REQ-05 2/3，五個 REQ 都過半。駁回理由已修訂如下；這些修訂沒有再經過一輪抗辯。

- REQ-02（安全席）: 只數「三個反引號開頭的行」擋不住 `~~~`、縮排 1 到 3 格、四個反引號的 fence → 條件 2 改為逐行追蹤 fence 的開與關；條件 3 的 fence 行寫成精確比對；表格補兩列。
- REQ-03（安全席）: 只因沿用 REQ-02 的條件而被駁回，隨 REQ-02 一併修正。
- REQ-04（正確性席）: S-07 的前提湊不出失敗的 mode-run → 改為兩個 fixture，第二個的 single 執行失敗。
- REQ-05（安全席）: 區塊帶有 note 上看不到的 `endLine` 與未通過位置檢查的 `line`；`SanitizeInput` 除了跳脫還會移除字樣 → 兩者都寫進已知限制。
- 另：note body 的寫法統一為 `SanitizeInput(cleanResponse(審查文字)+footer)`。

plan 階段要定的細節：`Findings:` 行在 eval 報告段落內的確切位置；契約文字本身不得讓分隔行獨立成行出現在模型可能照抄的位置。

council 第 4 輪：REQ-01、03、04、05 為 3/3，REQ-02 為 2/3。安全席這一輪的 Codex 因用量上限沒有產出，由該席自行審查。

- REQ-02（精簡席駁回）: 拿掉 fence 追蹤（原條件 2）與 `open_fence`。安全席同一輪確認：每一種繞法的實際損害都只是「原本就破版的 note 少顯示一行分隔行與一個 JSON 物件」，而追蹤本身會誤判正常回覆。改列為已知限制。這推翻了第 2、3 輪的修訂。
- 其餘為措辭修訂：大小上限檢查的對象寫明；S-07 第二個 fixture 的兩個模式都失敗；note body 公式中「審查文字」在各模式的意思寫明；多寫一行分隔行可讓 findings 不可用，列為已知限制。

council 第 5 輪（最後一輪，安全席以 Codex 執行）：REQ-01 3/3、REQ-02 2/3、REQ-03 2/3、REQ-04 3/3、REQ-05 1/3。REQ-05 未過半。以下修訂沒有再經過抗辯。

- REQ-05（正確性席）: 第 4 輪補的 body 公式把 `cleanResponse` 套到 multi 模式，與現行程式不符 → 改為只適用 single、reflect 與降級路徑。
- REQ-02、03、05（安全席）: 第 4 輪寫的已知限制「note 原本就已破版」不成立。外層 fence 可能原本靠 JSON 區塊的結尾 fence 行關閉，是切開才讓 footer 與 findings 區塊落進 code block → 已知限制改寫為事實。使用者裁決：貼出的內容 fence 行數為奇數時不寫 findings 區塊（照樣切開、照樣回傳 findings），已寫進 REQ-05 與 S-10 列 (e)。這條規則沒有經過抗辯。
- 上方第 2、3 輪紀錄中提到的 fence 條件與條件編號是當時的版本，fence 條件已於第 4 輪移除。

核准後修訂（2026-12-19，使用者裁決，沒有經過抗辯）：整體審查指出，回覆被輸出上限截斷在 JSON 中途時，整份回覆照貼會讓 note 留下分隔行與未關閉的 fence，footer 被顯示成 code。REQ-02 改為：恰有一行分隔行，且其後沒有內容或以 fence 開頭行起始時，尾段一律不貼；Warn 加 `tail_dropped`。代價寫進已知限制第一條。

900000 位元組的 body 上限是保守值；GitLab 實際的 note 長度上限未在本 repo 內查證，plan 階段要查官方文件確認。

審查指出、但不屬於本 change 的既有問題：`REVIEW VALIDATED` 以子字串比對（非整份回覆相等）；非增量路徑的「列出再更新」沒有版本檢查，兩條 pipeline 同時跑會互相覆寫；驗證失敗時的 log 會帶出模型的標題文字；重試 prompt 會逐次累加；`ListNotes` 或 `CurrentUser` 失敗時會退而 `PostNote`，可能產生第二則 note；GitLab client 會自動重試 `PostNote` 的 5xx 與連線錯誤，回應遺失時可能重複貼出；可見的審查內容本身超過 GitLab note 上限時整則貼不出去。
