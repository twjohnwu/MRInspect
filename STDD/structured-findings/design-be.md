---
language: zh-TW
---

# design-be — structured-findings

Implements `REQ-01`–`REQ-05`（spec.md，fingerprint `10a34a63252de6f1…`）。純 backend/CLI：design-fe.md 與 api.yml 均 N/A（本 change 不對外提供 API）。

## 模組配置

| 位置 | 內容 | 對應 REQ |
|---|---|---|
| `internal/reviewer/findings.go` [NEW] | 型別 `FindingsResult{Findings []lane.MergedFinding; Available, Partial bool}`；常數 `findingsSeparator`、`singleFindingsContract`；純函式 `splitSingleReply(raw string) (reviewText string, res FindingsResult, reason string)`，不碰 I/O、不記 log | REQ-01、REQ-02 |
| `internal/reviewer/findings_block.go` [NEW] | `blockFinding`（只含白名單欄位）、`encodeFindingsBlock(res FindingsResult) string`、`appendFindingsBlock(body string, res FindingsResult) (out string, omitReason string, blockBytes, bodyBytes int)`；純函式 | REQ-05 |
| `internal/reviewer/reviewer.go`（`generateReview` :474、`buildRetryPrompt` 呼叫點 :510、`selfReflect` :568、`selfReflectWithStatus` :573、`generationStatus` :94、`generateReviewForMode` :270、`generateReviewForExplicitModeWithStatus` :289、`Run` :190、`postReviewWithFooter` :609） [MODIFY] | 見下方「函式變更」 | REQ-01–REQ-05 |
| `internal/reviewer/multilane.go`（`generateMultiReview` :14、`generateSingleDegradation` :84、eviction-fail 分支 :73-79） [MODIFY] | `generateMultiReview` 多回傳一個 `FindingsResult`（唯一呼叫點 `reviewer.go:307`） | REQ-03、REQ-04 |
| `internal/reviewer/incremental.go`（`postIncrementalNote` :262） [MODIFY] | 多收一個 `FindingsResult` 參數（唯一呼叫點 `reviewer.go:257`），在 `SanitizeInput(content+footer)` 之後呼叫 `appendFindingsBlock` | REQ-05 |
| `internal/reviewer/eval.go`（`EvalOutcome` :28、`RunForEval` :39） [MODIFY] | `EvalOutcome` 加欄位 `Findings FindingsResult`，由 `generationStatus.findings` 填入 | REQ-04 |
| `internal/evalrun/evalrun.go`（`WriteReport` :174，成功段落 :203-219） [MODIFY] | 成功的 mode-run 段落在 `ReviewText` 與其後的空行之後，印 `Findings: available=<bool> partial=<bool> count=<n>` 加一個空行；位置在 reflection 註記與 prompt breakdown 之前。失敗段落 :195-202 不動 | REQ-04 |
| `internal/reviewer/reviewer_test.go`（`modeRoutingProvider` :457，`reviewPrompt == "reflection"` :498） [MODIFY] | 測試替身改為 `strings.HasPrefix(reviewPrompt, "reflection")`，讓既有測試在 prompt 加上契約後仍走到 `REVIEW VALIDATED` 分支。只改替身，不改任何既有斷言 | REQ-01 |
| `internal/reviewer/incremental_rules_test.go`（測試輔助函式 `sectionLines` :217） [MODIFY] | 目前它把 other-files 標題之後、直到 prompt 結尾的所有非空行都算進去；契約接在 prompt 尾端後會多算一行，`TestIncrementalRules_OtherFilesCap` 的兩個子測試（:243、:265）會失敗。改為：略過標題後的空行，收集到第一個空行為止（契約以兩個換行開頭，與該段之間必有空行）。只改輔助函式，不改任何斷言 | REQ-01 |
| `internal/evalrun/evalrun_test.go`（`TestWriteReport_OnePromptBreakdownOutputUnchanged` :631，`want` :639-654） [MODIFY] | `want` 在 `"review body\n\n"` 之後加一行 `"Findings: available=false partial=false count=0\n\n"`，其餘逐字不動 | REQ-04 |
| `docs/us/architecture.md`、`docs/tw/architecture.md`、`eval/README.md` [MODIFY] | note 最後一行的 findings 區塊格式與「沒有區塊＝未知」；eval 報告的 `Findings:` 行 | REQ-04、REQ-05 |

不動的檔案：`internal/prompt/`、`internal/lane/`、`internal/validator/`、`internal/reviewer/forensics.go`、`internal/reviewer/incremental_state.go`、`internal/reviewer/footer.go`（spec「凍結介面」）。

## Table schema

N/A：沒有資料庫。note 內的 findings 區塊格式以 spec REQ-05 為唯一來源，此處不重述。

## 函式變更

既有測試直接呼叫 `generateReview`（`reviewer_test.go:1059, 1087, 1108, 1516`）、`selfReflect`（:1137, 1156, 1171）、`selfReflectWithStatus`（:1227）、`postReview`（`TestPostReview_UpdatesExistingNote` :388）。這些簽章不改，改為在旁邊加一個帶 findings 的版本，舊名字變成薄包裝。

| 既有函式 | 做法 |
|---|---|
| `generateReview(ctx, codeDiff, mr) (string, error)` | 保留，改為呼叫新函式 `generateReviewWithFindings(ctx, codeDiff, mr) (string, FindingsResult, error)` 並丟掉 findings。新函式：送給模型的 prompt 是「既有的 prompt＋`singleFindingsContract`」；重試時以上一次實際送出的 prompt 呼叫 `buildRetryPrompt(...)`，結果後面再接一次契約（較早的契約因此留在中間）。`logSinglePromptBreakdown` 與 `logValidationFailure`（`forensics.go:45` 會對 prompt 取雜湊）收到的仍是「接上最後一份契約之前」的 prompt，所以第一次嘗試時與本 change 之前逐位元組相同，既有 `TestGenerateReview_FailedValidationForensics`（`reviewer_test.go:1069` 比對 prompt 雜湊）不受影響；每次回覆先 `splitSingleReply`，再對審查文字做既有的 `cleanResponse` 與 `ValidateReviewContent`；回傳被採用那一次的 findings。enrichment 路徑（`enrich.RunRound` :519）的回覆同樣先 `splitSingleReply` |
| `selfReflectWithStatus(ctx, review) (string, bool, bool)` | 保留，改為呼叫新函式 `selfReflectWithFindings(ctx, review string, first FindingsResult) (string, FindingsResult, bool, bool)`。新函式：reflection prompt 後面接上契約；回覆先 `splitSingleReply`；`REVIEW VALIDATED` 的子字串檢查改看切開後的審查文字；採用原審查時回傳 `first`，採用修正版時回傳修正版的 findings |
| `selfReflect(ctx, review) string` | 保留不動（仍是 `selfReflectWithStatus` 的包裝） |
| `generationStatus` | 加欄位 `findings FindingsResult` |
| `generateReviewForExplicitModeWithStatus` | single 與 reflect 分支改呼叫上面兩個新函式，multi 分支接 `generateMultiReview` 的新回傳值，都寫進 `generationStatus.findings` |
| `generateReviewForMode` | `Run` 需要 findings。它只有 `Run` :245 一個呼叫點、沒有測試直接呼叫，所以直接改簽章：多回傳一個 `generationStatus`，內部改呼叫 `generateReviewForExplicitModeWithStatus`。改完後 `generateReviewForExplicitMode`（:284，三個回傳值的包裝）若已無呼叫者就刪除，避免 `unused` lint 失敗 |
| `generateMultiReview` | 回傳值改為 `(string, footerAggregation, *lane.FanoutResult, FindingsResult, error)`。正常路徑：`Findings` 取 `renderInput.Findings`（nil 時換成長度 0 的非 nil slice），`Available = len(result.LaneResults) > 0`，`Partial` = 有 lane 失敗。eviction-fail 分支：`Available=false`。降級分支：回傳 `generateSingleDegradation` 取得的 single findings |
| `generateSingleDegradation` | 改呼叫 `generateReviewWithFindings` 與 `selfReflectWithFindings`，多回傳 `FindingsResult`；結束前呼叫 `logFindingsUnavailable`（見下） |
| `postReviewWithFooter(ctx, content, footer) error` | 保留，改為呼叫新函式 `postReviewWithFindings(ctx, content, footer string, res FindingsResult) error` 並傳零值。新函式在 `ReviewNoteMarker + "\n" + SanitizeInput(content+footer)` 之後呼叫 `appendFindingsBlock`；`Run` :259 改呼叫新函式 |
| `postIncrementalNote` | 加參數 `res FindingsResult`；body 組好後呼叫 `appendFindingsBlock` |
| `postErrorComment` | 不動，不寫區塊 |

Warn 一律由呼叫端記，純函式只回傳原因：

- `structured findings unavailable`（`reason`）：`generateReviewWithFindings` 與 `selfReflectWithFindings` 都不記 log，只把 `reason` 放在 `FindingsResult` 的未匯出欄位 `reason` 交回。記 log 的是一個小函式 `logFindingsUnavailable(res FindingsResult)`（`reason` 非空才記），只在「single 形狀的結果已經定案」的三個地方各呼叫一次：`generateReviewForExplicitModeWithStatus` 的 single 分支結尾、同函式的 reflect 分支在 reflection 結束之後、`generateSingleDegradation` 結尾。multi 的正常路徑與 eviction-fail 路徑不呼叫（它們的 `reason` 為空）。
- `findings block omitted`（`reason`、`block_bytes`、`body_bytes`）：由 `postReviewWithFindings` 與 `postIncrementalNote` 記。

## 契約文字（`singleFindingsContract`）

以下是常數的全文，前面帶兩個換行。分隔行的字樣只出現在句子中間，不獨立成行，避免模型照抄出第二行分隔行。

```text
After the complete markdown review above, append a machine-readable copy of the findings. Output one line containing only the token MRINSPECT-FINDINGS-JSON, then exactly one fenced code block opened with three backticks followed by json and closed with three backticks, and nothing after the closing fence. Write that token line exactly once in your whole reply and never inside a code block. The block must hold one JSON object of the form {"laneId":"single","findings":[...]}. Each finding has the required string fields "title", "severity" (one of "high", "medium", "low") and "rationale", and the optional fields "file" (string), "line" and "endLine" (integers), "category" and "suggestion" (strings). List the findings in the same order as the rows of the Findings table, one finding per row. If the review has no findings, use an empty array.
```

## `splitSingleReply` 的判定順序

輸入是原始回覆。逐行比對前去掉行尾的 `\r`。依序檢查，第一個不成立的條件決定 `reason`：

1. 去掉前後空白後等於 `MRINSPECT-FINDINGS-JSON` 的行數：0 → `no_separator`；2 以上 → `multiple_separators`。
2. 分隔行之後的內容去掉前後空白，切成行：第一行去掉行尾空白後須等於三個反引號或三個反引號接 `json`，最後一行須等於三個反引號，至少兩行，中間各行去掉前導空白後不得以三個反引號或三個 `~` 開頭；否則 `bad_fence`。
3. 中間內容去掉前後空白後：長度超過 `lane.DefaultMaxResponseBytes` → `parse_failed`；不以 `{` 開頭或 `json.Valid` 為假 → `invalid_json`。
4. 把同一段去掉前後空白的內容交給 `lane.Parse`，上限用 `lane.ParseLimits{lane.DefaultMaxResponseBytes, lane.DefaultMaxFindings, lane.DefaultMaxJSONDepth, lane.DefaultMaxFieldChars}`（以實際的匯出常數名為準）；回傳 error 或 `LaneID != "single"` → `parse_failed`。

全部成立時：審查文字是分隔行之前的內容去掉結尾空白；每個 `lane.Finding` 包成 `lane.MergedFinding{Finding: f, ReportedBy: []string{"single"}}`；`Findings` 是非 nil slice。任一不成立時 `Available=false`；審查文字的決定方式：分隔行恰一行，且其後的內容去掉前後空白後是空的、或第一行去掉行尾空白後等於三個反引號或三個反引號接 `json` 時，審查文字是分隔行之前的內容去掉結尾空白（尾段不貼）；其餘是完整的原始回覆。`FindingsResult` 以未匯出欄位 `tailDropped` 記錄尾段是否被丟棄，`logFindingsUnavailable` 把它記成 `tail_dropped` 欄位。

## `appendFindingsBlock` 的判定順序

1. `res.Available` 為假 → 原樣回傳 body，`omitReason` 為空，不記 Warn。
2. 區塊整行長度超過 262144 位元組 → 省略，`line_too_long`。
3. `len(body) + 1 + len(區塊行)` 超過 900000 位元組 → 省略，`body_too_long`。
4. body 中去掉前導空白後以三個反引號開頭的行數為奇數 → 省略，`open_fence`。
5. 否則回傳 `body + "\n" + 區塊行`。

`blockFinding` 的 JSON 欄位：`title`、`severity`、`rationale`、`file`（omitempty）、`line`（`*int`，omitempty）、`endLine`（`*int`，omitempty）、`category`（omitempty）、`suggestion`（omitempty）、`reportedBy`。payload 是 `{"partial":<bool>,"findings":[...]}`，`findings` 永遠是陣列。編碼用 `base64.StdEncoding`。

900000 的依據：GitLab 現行版本的 note 上限以位元組計，預設 1048576，管理員可調（Settings API 的 `description_and_note_max_size`）；舊版為約 1000000 字元。900000 低於兩者。

## 服務關係

```mermaid
graph TD
    Run["reviewer.Run"] --> Gen["generateReviewForMode"]
    Eval["RunForEval"] --> Explicit["generateReviewForExplicitModeWithStatus"]
    Gen --> Explicit
    Explicit -->|"single / reflect"| Single["generateReviewWithFindings"]
    Explicit -->|"reflect"| Reflect["selfReflectWithFindings"]
    Explicit -->|"multi"| Multi["generateMultiReview"]
    Multi -->|"降級"| Single
    Single --> Split["findings.go：splitSingleReply"]
    Reflect --> Split
    Split --> Parse["lane.Parse（不改）"]
    Multi --> Merge["lane.Merge / lane.Render（不改）"]
    Run -->|"Incremental.Enabled=false"| Upsert["postReviewWithFindings"]
    Run -->|"Incremental.Enabled=true"| Incr["postIncrementalNote"]
    Upsert --> Block["findings_block.go：appendFindingsBlock"]
    Incr --> Block
    Eval --> Outcome["EvalOutcome.Findings"]
    Outcome --> Report["evalrun.WriteReport：Findings 行"]
```

## 執行序（single 模式，非增量）

```mermaid
sequenceDiagram
    participant Run as reviewer.Run
    participant Gen as generateReviewWithFindings
    participant AI as AI provider
    participant Split as splitSingleReply
    participant Post as postReviewWithFindings
    participant GL as GitLab
    Run->>Gen: diff, MR
    Gen->>AI: review prompt + contract
    AI-->>Gen: raw reply
    Gen->>Split: raw reply
    Split-->>Gen: review text, FindingsResult, reason
    Gen->>Gen: cleanResponse + ValidateReviewContent on review text
    Gen-->>Run: review text, FindingsResult
    Run->>Post: review text, footer, FindingsResult
    Post->>Post: marker + SanitizeInput(text+footer), then appendFindingsBlock
    Post->>GL: UpdateNote or PostNote (one call)
```

## 關鍵設計決定

- **舊簽章保留、旁邊加新函式。** 既有測試直接呼叫 8 處內部函式；改簽章就得改既有測試，而 spec 要求它們仍綠。
- **prompt breakdown 與鑑識 log 都看接契約之前的 prompt。** single 與 reflection 的 breakdown（`logSinglePromptBreakdown`、`logSelfReflectPromptBreakdown`）都收接契約之前的 prompt，所以 breakdown 的 token 數比實際送出的少一份契約的大小；這是為了讓既有 log 與測試不變而接受的落差。
- **切開與組區塊都是純函式。** 判定條件多、且是安全相關的邊界，純函式可以用表格測試窮舉；I/O 與 log 留在呼叫端。
- **不改 `internal/lane`。** `lane.Parse` 的上限用匯出的常數組出，不新增匯出函式，凍結介面不動。
- **沒有引入設計模式。** 這個 change 沒有重複結構或可預期的變化點；兩個純函式加參數傳遞就夠。

## 實作順序的硬性依賴

1. `findings.go` 的型別與 `splitSingleReply` 先於所有呼叫端。
2. single 路徑（REQ-01、REQ-02）先於 reflect（REQ-03），reflect 先於 multi 與 `EvalOutcome`（REQ-04）：降級路徑用到前兩者。
3. `EvalOutcome.Findings`（REQ-04）先於 eval 報告的 `Findings:` 行。
4. findings 一路傳到 `Run`（REQ-04）先於 note 區塊（REQ-05）。

## Requirements Checklist

- [ ] single 模式輸出結構化 findings（REQ-01、REQ-02）
- [ ] 不因 findings 丟掉任何審查文字
- [ ] reflect 模式的 findings 與採用的回覆一致（REQ-03）
- [ ] 三種模式都把 findings 交給呼叫端（REQ-04）
- [ ] eval 報告看得到 findings 是否可用與數量
- [ ] note 內有機器可讀區塊，預設開（REQ-05）
- [ ] 區塊只含白名單欄位
- [ ] 既有測試不需修改即仍綠（例外三處已列在模組配置：一個測試替身、一個測試輔助函式、一個報告 golden）
- [ ] 驗證失敗的鑑識 log 與 prompt breakdown 在第一次嘗試時與本 change 之前相同
