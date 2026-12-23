---
status: approved
approved_date: 2026-12-23
approved_fingerprint: a911377962cbb40160735e1329eab5f1e0b2cdcc95e8eb6c48269b4eb5d1a855
design_ux_fingerprint: null
language: zh-TW
---

# mcp-quality-eval：審查輸出品質的 eval

## 背景與價值

`mcp-tool-eval` 量的是模型會不會選對工具。它沒有回答「`review_mr` 回傳的 findings 有沒有抓到真的問題」。這個 change 加一個本機指令：把已知有缺陷的 diff 經 `review_mr` 工具審查，對照標註算出抓到幾個，並用對照題量同一個位置在沒有缺陷時被報出來的比率。

## System context

```mermaid
flowchart LR
  U[使用者] --> C[mrinspect eval -quality]
  C --> Q[eval/quality-cases.yaml 與 diff 檔]
  C --> M[行程內的 MCP server 的 review_mr]
  M --> G[由題庫提供資料的 GitLab client]
  G --> Q
  M --> P[AI provider]
  C --> S[.mrinspect-eval/quality.jsonl]
  C --> O[eval/QUALITY.md]
```

指令不連真實的 GitLab。`review_mr` 需要的 MR 資料全部由題庫提供；模型是真的。

## 已知限制（本 change 接受）

- **標註只列已知的缺陷。** 模型多報的 finding 可能是誤報，也可能是沒人標的真問題。報告只列數量，不稱為誤報。
- **行號由模型自己填。** 模型可能填偏幾行，也可能不填。沒有行號的 finding 不算抓到。標註的行範圍要涵蓋整段有缺陷的程式，不是只標一行。缺陷是「少了一段程式」時，標註涵蓋那段程式原本該在的位置前後的行。
- **題庫很小。** 8 個有缺陷的題，一題的結果會讓 recall 變動超過 10 個百分點。這個數字用來比較「改 prompt 前後」，不是絕對的品質分數。
- **模型不知道行號的基準。** 審查的輸出格式只要求整數行號，沒有說是新檔還是舊檔的行。`reverted` 題的缺陷常是被拿掉的程式，模型可能填舊檔的行號而對不上。
- **程式內建的 prompt 範本不在識別鍵內。** 改了程式裡的範本之後，要刪掉狀態檔才會重送。專案設定目錄的內容有在識別鍵內。
- **不使用檢索（RAG），multi 的 lane 不帶資源文件。** 這個 eval 審查時不帶檢索到的內容；multi 模式用空的資源清單，lane 的 prompt 裡沒有資源文件。所以量到的是不含這些內容的審查，正式使用 `review_mr` 時結果可能不同。
- **reflect 需要讀得到專案設定。** 專案設定讀不到時，reflect 只送一個請求，每一次都是未完成。
- **reflect 的第二個回應沒通過檢查時仍算完成。** 這時程式沿用第一步的結果，兩個請求都成功，指令分不出來。
- **注定失敗的一輪仍會花請求。** 連續 3 次未完成才停，所以最多會花 3 個（single）、6 個（reflect）或 lane 數的 3 倍（multi）請求；multi 的 lane 設定讀不到時是 3 個。
- **不防兩個指令同時跑。** 狀態檔沒有鎖。
- **SDK 內建的重試只對 Anthropic 關閉。** 其他 provider 的 SDK 若自己重試，請求數會比預期多。

## 與既有 spec 的關係

- 做法沿用 `mcp-tool-eval`：狀態檔一行一筆、可接著跑、未完成的報告寫到另一個檔、連續未完成就停、分輪送出、每個要求的次都有結果。
- 兩個 eval 共用檔案層的小工具（附加一行到狀態檔、逐行讀狀態檔、寫報告與 `.incomplete.md`、限量讀檔）。這些從 `internal/toolselecteval` 搬到一個共用 package；`mcp-tool-eval` 的行為與既有測試不變。
- `eval` 子指令的旗標解析（目前在 `internal/toolselecteval`）要加上 `-quality`，並讓 `-interval` 也能搭配 `-quality`。`-tools` 既有的解析結果不變。
- 既有的 `mrinspect eval`、`mrinspect eval -retrieval`、`mrinspect eval -tools` 的行為不變。
- 不動 `review_mr` 工具對外的輸入與輸出，不動正式的審查流程。

## Domain Language

| Term | Exact meaning | Do not use |
|---|---|---|
| 題 | 題庫裡的一個 diff 加上它的標註 | 案例、fixture |
| 區域 | 題的標註裡的一筆：檔案加行範圍 | 位置 |
| 缺陷 | `planted` 或 `reverted` 題的區域：那裡有已知的問題 | bug |
| 對照題 | `control` 題：它的區域是「另一題有缺陷的位置，在這一題是正確的」 | 乾淨題 |
| 一次 | 一個（模式、題、第幾次）的審查 | 回合 |
| 完成 | 這一次符合 REQ-02 的完成條件 | 成功 |
| 未完成 | 這次執行要求的一次，但狀態檔裡沒有它的完成結果 | 失敗 |
| 對上 | 一筆 finding 與一個區域同檔案且行範圍重疊 | 命中 |
| 抓到 | 一個缺陷在這一次裡至少被一筆 finding 對上 | 命中 |
| 警報 | 對照題的一個區域在這一次裡至少被一筆 finding 對上 | 誤報 |
| 未對上的 finding | 有行號、但沒有對上該題任何區域的 finding | 誤報 |

## REQ-01 `mrinspect eval -quality` 啟動品質 eval

| 旗標 | 意義 | 預設 |
|---|---|---|
| `-quality` | 跑品質 eval | 未設定 |
| `-modes` | 逗號分隔的審查模式：`single`、`reflect`、`multi` | `single` |
| `-interval` | 兩個 provider 請求之間最少間隔 | `13s` |
| `-report` | 報告路徑 | `eval/QUALITY.md` |

- `-quality` 不能與 `-tools` 或 `-retrieval` 同時給。
- `-modes` 的值不在三個模式內、重複或是空的時，不執行。
- `-interval` 為負值時不執行。`-interval` 可以搭配 `-tools` 或 `-quality`；兩者都沒給時不執行。
- `-report` 的路徑必須以 `.md` 結尾（不分大小寫），否則不執行。狀態檔、題庫檔與 diff 檔的副檔名都不是 `.md`，所以報告不會蓋掉它們。
- 參數有誤時，exit code 非 0，錯誤訊息含有問題的旗標名稱，不建立 provider，不送請求。
- `CI=true` 時沿用既有的擋法（`MRI_EVAL_ALLOW_CI=true` 才放行）。
- 固定值：題庫 `eval/quality-cases.yaml`；diff 檔在 `eval/quality-cases/`；狀態檔 `.mrinspect-eval/quality.jsonl`；每題 3 次；連續 3 次未完成就停。

### S-01 旗標檢查

- GIVEN 下列每一組參數：`-quality -tools`；`-quality -retrieval`；`-quality -modes fast`；`-quality -modes single,single`；`-quality -modes ""`；`-quality -interval -1s`；`-interval 5s`（沒有 `-tools` 也沒有 `-quality`）；`-quality -report .mrinspect-eval/quality.jsonl`；`-quality -report out/q.txt`
- WHEN 解析參數
- THEN 每一組都回錯誤，訊息含有問題的旗標名稱；
  AND `-quality` 單獨給時解析成功：模式是 `single`，間隔是 13 秒，報告路徑是 `eval/QUALITY.md`；
  AND `-quality -modes reflect,multi -interval 0 -report out/q.md` 解析成功，值如所給
- Test mapping: `internal/qualityeval/options_test.go::TestOptions_FlagRules`
- Verification command: `go test ./internal/qualityeval/ -run 'TestOptions_FlagRules' -count=1`

## REQ-02 一次審查：經 `review_mr`，GitLab 的資料來自題庫

- **走工具。** 每一次都呼叫行程內 MCP server 的 `review_mr` 一次，參數是固定的專案代號、固定的 MR 編號與這一次的模式。計分用的是工具回傳的 findings。
- **GitLab 的資料來自題庫。** MR 的標題、說明與改動內容由這一題的 `title`、`description` 與 diff 檔提供；MR 的其他欄位（作者、分支名、commit 編號）是固定的假值，每一題都相同。這個 MCP server 只認得那一個固定的專案，而且它就是 server 啟動時的專案。
- **不經過正式的啟動流程。** 指令自己組出 server 的設定與相依物件：GitLab client 只有由題庫提供資料的這一種；不查詢 GitLab 的使用者；不註冊任何檢索來源，檢索是關閉的；不呼叫 embedding 服務。沒有 GitLab 的 token 與位址時也能跑。不寫對話紀錄檔，不寫 metrics。
- **模型是真的。** provider 與模型跟著現有設定。
- **請求數固定。** 審查內容沒通過檢查時不重試，provider 回錯誤時不重試（兩者的嘗試次數都設成 1）；multi 的 lane 一個接一個送，不並行。所以一次審查應有的請求數是：`single` 1 個，`reflect` 2 個，`multi` 每個啟用的 lane 1 個（執行前依 lane 設定算出；lane 設定讀不到或沒有啟用的 lane 時記為 0，審查照常送出，結果必為未完成）。
- **multi 用空的資源清單。** lane 設定裡指定的資源一律視為不存在，lane 照常送出請求。
- **間隔算在請求上。** 這次執行送出的任兩個 provider 請求之間至少隔 `-interval`，不論它們屬不屬於同一次審查。單次審查的逾時是 600 秒加上「`-interval` 乘以該模式應有的請求數」。
- **完成的條件**（全部成立）：工具沒有回錯誤；回傳沒有標為部分結果；這一次送出的 provider 請求數等於該模式應有的數量；每一個請求都成功回來；工具回傳的審查內容沒有「因為 diff 大小上限而略過檔案」與「diff 無法取得」這兩種標記（只認審查流程自己加在尾端的這兩種標記，不認其他提到略過的文字）；模式是 `multi` 時，工具有回傳結構化的 findings，而且審查內容沒有標明退回單一審查。指令包住 provider 來數請求與看成敗。
- **沒有結構化結果。** `single` 或 `reflect` 符合完成的條件、但工具標明沒有結構化的 findings 時，這一次是完成，findings 是空的，報告另外計數。`multi` 沒有結構化的 findings 代表沒有任何 lane 產出可解析的結果，算未完成。
- **這一次的結果**：findings 的清單（每筆：檔案、開始行、結束行、嚴重度），以及有沒有結構化結果。

### S-02 經工具審查，資料來自題庫

- GIVEN 一個會記錄請求的假 provider，回傳含兩筆 findings 的合法審查內容；一題的 diff、標題、說明；環境裡沒有 GitLab 的 token 與位址；行程的 HTTP 連線全部導向一個會記錄並拒絕連線的假傳輸層
- WHEN 以 `single` 模式跑這一題的一次
- THEN 假 provider 被呼叫 1 次，請求內容含這一題 diff 裡新增的那幾行與標題；
  AND 結果是完成，有 2 筆 findings，檔案、行與嚴重度等於審查內容裡的值；
  AND 假傳輸層沒有收到任何連線
- Test mapping: `internal/qualityeval/run_test.go::TestRun_ReviewsThroughToolWithCaseData`
- Verification command: `go test ./internal/qualityeval/ -run 'TestRun_ReviewsThroughToolWithCaseData' -count=1`

### S-03 完成與未完成的判定

- GIVEN 一個讀得到的專案設定目錄；下列十種情況，各是單獨的一次審查（不是同一次執行）：(1) `single`，假 provider 回合法內容；(2) `single`，回通過檢查但沒有 findings 區塊的內容；(3) `single`，回錯誤；(4) `single`，回沒通過檢查的內容；(5) `reflect`，第二個請求回錯誤；(6) `multi`、兩個啟用的 lane，兩個請求都回錯誤；(7) `multi`、兩個啟用的 lane，其中一個回錯誤；(8) `multi`，但 lane 設定檔的格式錯誤，程式退回只送一個請求；(9) `multi`、兩個啟用的 lane，兩個請求都成功但內容都解析不了；(10) `multi`、只有一個啟用的 lane，但審查載入專案設定失敗而退回單一審查，送出的 1 個請求成功
- WHEN 各跑一次
- THEN (1) 完成；(2) 完成，findings 是空的，標為沒有結構化結果；(3) 到 (10) 都是未完成；
  AND 假 provider 在 (3) 與 (4) 各只被呼叫 1 次，在 (5)、(6)、(7)、(9) 各被呼叫 2 次，在 (8) 與 (10) 各被呼叫 1 次
- Test mapping: `internal/qualityeval/run_test.go::TestRun_CompletionRules`
- Verification command: `go test ./internal/qualityeval/ -run 'TestRun_CompletionRules' -count=1`

## REQ-03 計分

- **路徑比對。** finding 的檔案路徑先去掉一次開頭的 `./`，再去掉一次開頭的 `a/` 或 `b/`，與區域的檔案完全相同才算同檔案。
- **行範圍。** finding 的範圍是開始行到結束行；沒有結束行時是單一行。開始行是空的、小於 1，或結束行小於開始行時，這筆 finding 算「沒有行號」，不能對上任何區域。
- **對上。** 同檔案，且 finding 的範圍與區域的 `start_line` 到 `end_line`（含兩端）至少重疊一行。嚴重度不影響。
- **recall。** 分子是所有完成的次裡被抓到的缺陷數；分母是「每個缺陷 × 它的題完成的次數」的總和。另外依 `planted`、`reverted` 各算一個。沒有結構化結果的次照算（那一次抓到 0 個）。
- **警報率。** 算法與 recall 相同，但對象是對照題的區域。
- **配對題 recall。** 算法與 recall 相同，但對象只有被某個對照題以 `pairs_with` 指向的缺陷題的區域。
- **未對上的 finding。** 所有題上有行號、但沒有對上該題任何區域的 finding 數，依嚴重度分列。
- **沒有行號。** 所有題上沒有行號的 finding 數，單獨一個數字，不進上一項。

## Decision tables

| finding 的檔案 | finding 的行 | 區域 `internal/a.go` 10 到 20 | 結果 | Scenario |
|---|---|---|---|---|
| `internal/a.go` | 15 | 同檔、在範圍內 | 對上 | S-04 |
| `b/internal/a.go` | 20 到 30 | 去掉前綴後同檔、重疊一行 | 對上 | S-04 |
| `internal/a.go` | 21 | 同檔、不重疊 | 未對上 | S-04 |
| `internal/a.go` | 5 到 9 | 同檔、不重疊 | 未對上 | S-04 |
| `internal/b.go` | 15 | 不同檔 | 未對上 | S-04 |
| `internal/a.go` | 空 | 沒有行號 | 沒有行號 | S-04 |
| `internal/a.go` | 15 到 12 | 結束行小於開始行 | 沒有行號 | S-04 |
| `internal/a.go` | 0 | 開始行小於 1 | 沒有行號 | S-04 |

### S-04 比對表

- GIVEN Decision tables 的八列
- WHEN 逐列計分
- THEN 每一列的結果等於表中的值；
  AND 一個區域被兩筆 finding 對上時只算一次，兩筆都不算未對上
- Test mapping: `internal/qualityeval/score_test.go::TestScore_MatchTable`
- Verification command: `go test ./internal/qualityeval/ -run 'TestScore_MatchTable' -count=1`

## REQ-04 題庫

- 題庫是一個 YAML 清單。每題的欄位：`id`（小寫英數與 `-`，1 到 40 字，不重複）、`kind`（`planted`、`reverted`、`control`）、`diff`（`eval/quality-cases/` 下的檔名，不含路徑分隔，以 `.diff` 結尾）、`title`（不可空白）、`description`（可省略）、`pairs_with`（只有 `control` 題有，而且必填：它對應的那一個有缺陷的題的 `id`）、`regions`（至少一筆，每筆：`file`、`start_line`、`end_line`、`note`）。
- `start_line` 至少為 1，`end_line` 不小於 `start_line`。行號指的是套用 diff 之後的檔案。
- 區域的 `file` 必須是 diff 有改到的檔案，而且區域的行範圍必須與 diff 在那個檔案上某一段的新檔行範圍至少重疊一行。
- diff 裡每個檔案的路徑都以 `testdata/quality-fixture/` 開頭（新增或刪除檔案時的 `/dev/null` 除外）。本 repo 沒有這些檔案，所以改既有檔案的 diff 套用不上；就算新增檔案的 diff 被套用，Go 也不會編譯 `testdata` 之下的程式。
- 題庫至少要有 1 題。
- 被刪除的檔案上不能有區域；diff 裡每個檔案都要有內容不是空的改動，而且 diff 不能只有刪除檔案。
- diff 檔不可超過 64 KiB，而且必須通過正式審查對 diff 的同一套檢查（有支援的副檔名、檔案數與大小不超過目前設定的上限）。
- `pairs_with` 指向不存在的題或另一個 `control` 題時，載入失敗。
- 題裡有不認得的欄位、題庫超過 1 MiB、diff 檔不存在時，載入失敗。錯誤訊息指出是哪一條規則；問題出在某一題時也指出是哪一題。載入失敗時不建立 provider，不送請求。
- 隨 repo 的題庫：12 題，`planted`、`reverted`、`control` 各 4 題。`reverted` 題是把本 repo 過去的修正反過來套用（路徑改到 `testdata/quality-fixture/` 之下）；每個 `control` 題是 `pairs_with` 那一題的正確版本，區域標在同一段程式上；4 個 `control` 題對應 4 個不同的題。`eval/quality-cases/README.txt` 是說明檔，寫明這些 diff 是故意有缺陷的評測資料，不可套用。題庫與 diff 內不含真實的公司、人名或內部專案名稱。

### S-05 隨 repo 的題庫符合組成規則

- GIVEN repo 內的 `eval/quality-cases.yaml` 與 `eval/quality-cases/`
- WHEN 載入
- THEN 載入成功，共 12 題；
  AND 三個種類各 4 題；
  AND 4 個 `control` 題的 `pairs_with` 是 4 個不同的題，`planted` 與 `reverted` 各至少一個
- Test mapping: `internal/qualityeval/cases_test.go::TestCases_ShippedSetComposition`
- Verification command: `go test ./internal/qualityeval/ -run 'TestCases_ShippedSetComposition' -count=1`

### S-06 不合規則的題庫被拒絕

- GIVEN 下列各一份題庫：`id` 重複；`kind` 是 `other`；沒有區域；`end_line` 小於 `start_line`；區域的檔案不在 diff 裡；`diff` 是 `../x.diff`；diff 檔不存在；`title` 是空白；某一題多一個不認得的欄位；區域的行範圍不在 diff 任何一段的新檔行範圍內；diff 裡有一個路徑不以 `testdata/quality-fixture/` 開頭；題庫是空的清單；diff 只改到不支援的副檔名；`control` 題沒有 `pairs_with`；`pairs_with` 指向另一個 `control` 題
- WHEN 各載入一次
- THEN 每一份都回錯誤；除了「題庫是空的清單」以外，訊息含有問題的那一題的 `id`
- Test mapping: `internal/qualityeval/cases_test.go::TestCases_InvalidSetsAreRejected`
- Verification command: `go test ./internal/qualityeval/ -run 'TestCases_InvalidSetsAreRejected' -count=1`

## REQ-05 結果存檔，可以接著跑

- **每一次完成的結果寫進狀態檔。** 一行一筆 JSON，完成後立刻寫入。未完成的不寫。
- **識別鍵。** provider 名稱、模型名稱、模式、輸入雜湊、第幾次。輸入雜湊是下列內容的 SHA-256：這一題的 `id`、diff 內容、`title`、`description`；會改變 prompt 或輸出的審查設定的實際值（服務名稱、服務類型、輸出 token 上限、diff 佔 prompt 的比例、prompt 預算係數、模型上限表；後三項取設定的原始值）；以及專案設定目錄（審查實際讀取的那一個）下所有一般檔案的相對路徑與內容，依路徑排序。路徑裡任何一段以 `.` 開頭的檔案不算，不是一般檔案的也不算；專案設定目錄本身是 symlink 時先解析再走訪；目錄不存在時用一個固定的標記代替。題的 `kind`、`pairs_with`、`regions` 不在鍵內，所以改標註不會重送，報告依目前的標註重新計分。
- **一行的內容。** 識別鍵、題 `id`、findings（REQ-02 的欄位；檔案路徑超過 512 位元組時截斷）、有沒有結構化結果、時間。findings 一律寫成陣列，沒有時寫空陣列。不存審查的內文、finding 的標題與說明、API key 與錯誤訊息。
- **開始時先讀狀態檔。** 鍵相符的次直接沿用，不送請求。同一個鍵出現多行時以最後一行為準。讀不懂的行，或缺少 findings 與「有沒有結構化結果」欄位的行略過，各寫一則 Warn。狀態檔存在但打不開，或讀到一半出錯時，不執行並回錯誤，不建立 provider；這個檢查由品質 eval 自己做，共用的讀取工具對 `mcp-tool-eval` 的行為不變。專案設定目錄裡有讀不了的檔案時也一樣。
- **送出的順序。** 依 `-modes` 的順序；每個模式內分輪送：先送每一題的第 1 次，再第 2 次，再第 3 次；每一輪依題庫的順序。
- **連續未完成就停。** 這次執行中實際送出的審查，連續 3 次未完成時停止送出。沿用的結果不影響這個計數。
- **寫入失敗或被中斷就停。** 狀態檔寫入失敗，或指令被中斷時，停止送出；寫入失敗的那一次算未完成。中斷之前工具已經回來的那一次仍然寫進狀態檔。
- **每一個要求的次都有結果。** 停止之後，剩下的次裡有存檔的仍沿用，其他都是未完成；結果裡每個（模式、題、次）恰好一筆。
- **exit code。** 所有要求的次都完成時是 0；有任何一次未完成時非 0。

### S-07 接著跑、分輪、停止規則

- GIVEN 5 題、每題 2 次，模式 `single`，間隔 0；假 provider 從第 4 個請求起一律回錯誤
- WHEN 執行一次；再把假 provider 換成一律回合法內容的，以同一個狀態檔執行第二次
- THEN 第一次執行：假 provider 被呼叫 6 次，依序是第 1 到 5 題的第 1 次，再第 1 題的第 2 次；狀態檔有 3 行；結果共 10 次，完成 3 次、未完成 7 次；exit code 非 0；
  AND 第二次執行：假 provider 被呼叫 7 次，狀態檔有 10 行，exit code 為 0
- Test mapping: `internal/qualityeval/state_test.go::TestState_ResumeRoundsAndStopRule`
- Verification command: `go test ./internal/qualityeval/ -run 'TestState_ResumeRoundsAndStopRule' -count=1`

### S-08 什麼改動會重送、什麼不會

- GIVEN 一個已有 1 題 3 次 `single` 完成結果的狀態檔
- WHEN 分別在下列改動後各執行一次：diff 檔改一個字；題的 `id` 改名；模型名稱換成另一個；專案設定目錄下的一個檔案改一個字；輸出 token 上限改成另一個值
- THEN 這五種改動下，假 provider 各被呼叫 3 次；
  AND 只改一個區域的行範圍時，假 provider 被呼叫 0 次，而報告的數字依新的標註計算；
  AND 只在專案設定目錄下新增一個檔名以 `.` 開頭的檔案時，假 provider 被呼叫 0 次
- Test mapping: `internal/qualityeval/state_test.go::TestState_WhatInvalidatesResults`
- Verification command: `go test ./internal/qualityeval/ -run 'TestState_WhatInvalidatesResults' -count=1`

### S-09 寫入失敗、中斷、狀態檔讀不了

- GIVEN 3 題、每題 1 次
- WHEN 以一個已存在、讀得到但寫不進去（唯讀）的空狀態檔執行一次；另以一個已經取消的 context 執行一次；另以一個其實是目錄的狀態檔路徑執行一次
- THEN 第一次：假 provider 被呼叫 1 次，結果共 3 次且都是未完成，回傳錯誤，產生的是未完成的報告；
  AND 第二次：假 provider 被呼叫 0 次，結果共 3 次且都是未完成；
  AND 第三次：回傳錯誤，假 provider 被呼叫 0 次，沒有產生報告
- Test mapping: `internal/qualityeval/state_test.go::TestState_WriteFailureCancelUnreadable`
- Verification command: `go test ./internal/qualityeval/ -run 'TestState_WriteFailureCancelUnreadable' -count=1`

### S-10 間隔算在每個請求上

- GIVEN 一個可控時鐘，間隔 13 秒；2 題、每題 1 次，模式 `reflect`；第 1 題沒有存檔，第 2 題沒有存檔
- WHEN 執行一次
- THEN 假 provider 被呼叫 4 次；
  AND 第一個請求之前沒有等待，之後每兩個相鄰的請求之間都等了 13 秒，包含同一次審查內的兩個請求；
  AND 改以 `multi` 模式、兩個啟用的 lane 跑 1 題 1 次時，假 provider 被呼叫 2 次，第二個請求在第一個回來之後才送出，兩者之間等了 13 秒
- Test mapping: `internal/qualityeval/run_test.go::TestRun_PacesEveryProviderRequest`
- Verification command: `go test ./internal/qualityeval/ -run 'TestRun_PacesEveryProviderRequest' -count=1`

## REQ-06 報告

報告依序有下列各節；`-modes` 有多個模式時，第 2 到 6 節每個模式各一組：

1. **表頭。** 時間、provider、模型、模式、題數、每題次數、識別鍵裡那幾項審查設定的實際值；一行說明程式內建的 prompt 範本不在識別鍵內。
2. **完成狀況。** 要求的次數、完成的次數、未完成的次數、沒有結構化結果的次數。有未完成時這一行以 `INCOMPLETE` 開頭。
3. **recall 與警報率。** 整體 recall，`planted` 與 `reverted` 各一個，配對題 recall，以及警報率；格式是「分子/分母（百分比）」，分母是 0 時寫 `n/a`。
4. **未對上的 finding。** 依嚴重度分列的數量，以及沒有行號的數量。
5. **逐題表。** 每題一列：`id`、種類、區域數、每一次對上的區域數（未完成寫 `-`，沒有結構化結果寫 `none`）、未對上的數量。
6. **訊號。** 一行結論，依下列順序判定：有未完成的次，或配對題 recall 與警報率任一個的分母是 0，或所有完成的次裡沒有任何一筆有行號的 finding，或對照題與它們以 `pairs_with` 指向的題裡有任何一次完成但沒有結構化結果：`signal: unknown`；配對題 recall 小於或等於警報率：`signal: none`，寫明這個量測分不出有缺陷與沒缺陷的程式；其他：`signal: yes`。整體 recall 不參與判定。

- 模型回傳的文字不進報告。
- 所有要求的次都完成時，寫到 `-report` 的路徑，並刪除同名的 `.incomplete.md`（若存在）。有未完成時，寫到把副檔名換成 `.incomplete.md` 的路徑，不動 `-report` 路徑上既有的檔案。
- `signal` 的值不影響 exit code。

### S-11 報告的數字

- GIVEN 3 題、每題 3 次、模式 `single` 的結果：一題 `planted` 有 2 個缺陷，三次分別抓到 2、1、0 個，另有 3 筆未對上的 finding（2 筆 `high`、1 筆 `low`）與 1 筆沒有行號的；一題 `reverted` 有 1 個缺陷，兩次抓到、一次未完成；一題 `control`（`pairs_with` 是那一題 `planted`）有 1 個區域，三次裡一次被對上，另有 2 筆未對上的 `medium`
- WHEN 產生報告
- THEN 完成狀況那一行以 `INCOMPLETE` 開頭，寫出要求 9 次、完成 8 次、未完成 1 次；
  AND 整體 recall 是 `5/8`，`planted` 是 `3/6`，`reverted` 是 `2/2`，配對題 recall 是 `3/6`，警報率是 `1/3`；
  AND 未對上的 finding 列出 `high` 2、`medium` 2、`low` 1，沒有行號 1；
  AND 逐題表有 3 列，`reverted` 那一題有一格是 `-`；
  AND 訊號是 `signal: unknown`
- Test mapping: `internal/qualityeval/report_test.go::TestReport_Numbers`
- Verification command: `go test ./internal/qualityeval/ -run 'TestReport_Numbers' -count=1`

### S-12 訊號的結論與報告檔

- GIVEN 七組全部完成的結果（配對題 recall 對警報率）：`6/8` 對 `1/4`；`2/8` 對 `1/4`；`1/8` 對 `2/4`；沒有任何對照題（整體 recall `6/8`）；`0/8` 對 `0/4` 而且所有的次都沒有任何有行號的 finding；`3/6` 對 `3/6` 而整體 recall 是 `9/12`；`6/8` 對 `1/4` 而且一題對照題有一次沒有結構化結果
- WHEN 各產生並寫出一份報告；再以一組有未完成的結果寫一次
- THEN 訊號依序是 `signal: yes`、`signal: none`、`signal: none`、`signal: unknown`、`signal: unknown`、`signal: none`、`signal: unknown`；
  AND 前七份寫到 `-report` 的路徑；
  AND 第八份寫到 `.incomplete.md`，`-report` 路徑上的檔案內容不變
- Test mapping: `internal/qualityeval/report_test.go::TestReport_SignalAndFiles`
- Verification command: `go test ./internal/qualityeval/ -run 'TestReport_SignalAndFiles' -count=1`

## Manual verification

### S-13 真實模型跑一輪

- GIVEN 本機有 `AI_PROVIDER_KEY`
- WHEN 執行 `mrinspect eval -quality`；額度用完就隔天以同一個指令接著跑，直到 exit code 為 0。同一批題連續兩天都未完成時停下，把那些題的 `id` 記在 tasks.md
- THEN 人工確認：`eval/QUALITY.md` 沒有 `INCOMPLETE`；
  AND 逐題表有 12 列；
  AND 把整體 recall、配對題 recall、警報率、沒有行號的數量與 `signal` 的值記在 tasks.md
- Test mapping: manual
- Verification command: `./bin/mrinspect eval -quality`

## D5 deferred（明列，不進 v1）

- 行號容許誤差（例如前後 3 行也算對上）。
- 用另一個模型判斷「未對上的 finding」是不是真的問題。
- 題庫擴大與依語言、缺陷類別分組的數字。
- 把程式內建的 prompt 範本納入識別鍵。
- 防止兩個指令同時跑的鎖。

## Requirements Checklist

- [ ] 一個本機指令，量審查抓到已知缺陷的比率
- [ ] 標註有兩種來源：植入的缺陷與還原過去的修正
- [ ] 比對規則：同檔案且行範圍重疊
- [ ] 對照題上的警報率；未對上的 finding 不稱為誤報
- [ ] 12 題、每題 3 次；預設 single，可用旗標選模式
- [ ] 可接著跑，結果有存檔
- [ ] findings 取自 `review_mr` 工具，GitLab 的資料由題庫提供
- [ ] 量測分不出好壞時，報告寫 `signal: none`

## Rejected options

- **審查時帶檢索（RAG）。** 預設的檢索來源會用真實的 GitLab 設定下載資料；本機索引也可能收進題庫的標註，把答案餵給模型。
- **狀態檔與目錄限擁有者讀寫。** 狀態檔不存模型的文字與 key，沒有要保護的內容，而且會迫使共用的工具改行為。
- **拒絕輸入相同的兩題。** 把題的 `id` 放進識別鍵就不會衝突。
- **把 `-report` 解析成絕對路徑後與狀態檔、題庫比對。** 大小寫不敏感的檔案系統與 symlink 都繞得過；改成只接受 `.md` 結尾。
- **第一版不做 multi。** 使用者決定三種模式都做。
- **直接審查加上每次重播經 `review_mr` 比對。** 兩條路送給模型的 prompt 本來就不同（MR 編號、diff 的組法、縮減、日期、lane 順序），要先改正式流程才比得出「完全相同」，狀態檔還要存每次的原始回應。
- **只走直接審查，另寫一個固定的測試比對兩條路。** eval 量的不含 diff 縮減，與工具實際的行為有已知差距。
- **未對上的 finding 一律算誤報（嚴格 precision）。** 標註不完整時會低估，而且看不出來。
- **以「對照題出現 high 的 finding」當警報。** 與 recall 不是同一種比率；一個對每段程式都報 medium 的審查會得到 recall 很高、警報是 0。
- **只報 recall，不加對照題。** 沒辦法檢查量測分不分得出好壞。
- **20 題、每題 1 次。** 看不出同一題多次之間的變異。

## Adjudications

- 第一輪（三方）：0/3 成立，草稿退回重寫。
- REQ-01：SURVIVED。`-interval` 的意義改成算在每個 provider 請求上。
- REQ-02：REFUTED → 修訂。改成每一次都經 `review_mr`、GitLab 的資料來自題庫；兩種重試都設成 1 次；lane 不並行；間隔算在每個請求上；部分結果與 reflect 少一個請求都算未完成；不呼叫遠端 embedding。
- REQ-03：REFUTED → 修訂。警報改成與 recall 同一種算法（區域被對上）；沒有行號的 finding 單獨計數；寫明分母；刪除沒有任何報告段落使用的穩定度。
- REQ-04：REFUTED → 修訂。`title` 必填；diff 上限 256 KiB；拒絕輸入相同的兩題；對照題也有區域；加說明檔。
- REQ-05：REFUTED → 修訂。識別鍵加入 `projects/` 的內容；寫入失敗與中斷就停；狀態檔不存模型文字；檔案權限限擁有者。
- 原 REQ-06（重播比對）：REFUTED → 刪除，改由 REQ-02 取代。
- REQ-06（報告）：REFUTED → 修訂。八節減為六節；分母是 0 時 `signal: unknown`。
- 第二輪（三方）：0/3 成立，範圍縮小到下列各點。
- REQ-01（第二輪）：REFUTED → 修訂。拒絕會蓋掉狀態檔或題庫的 `-report` 路徑；寫明要改旗標解析。
- REQ-02（第二輪）：REFUTED → 修訂。完成的條件改成「請求數等於應有的數量，而且每個請求都成功」；不經過正式的啟動流程；檢索關閉；MR 的其他欄位用固定的假值。
- REQ-03（第二輪）：SURVIVED。
- REQ-04（第二輪）：REFUTED → 修訂。區域要落在 diff 改到的行上；加 `pairs_with`；路徑放在固定的前綴之下；載入時就跑正式的 diff 檢查；上限降為 64 KiB。
- REQ-05（第二輪）：REFUTED → 修訂。識別鍵加入題的 `id`、改用審查實際讀取的專案設定目錄並略過以 `.` 開頭的檔案；狀態檔讀不了就不執行；拿掉檔案權限的規則。
- REQ-06（第二輪）：REFUTED → 修訂。沒有任何有行號的 finding 時 `signal: unknown`。
- 第三輪（三方）：0/3 成立，剩下的集中在 multi 模式與少數邊界。這是最後一輪；下列修訂之後沒有再送審。
- REQ-01（第三輪）：REFUTED → 修訂。`-report` 改成只接受 `.md` 結尾。
- REQ-02（第三輪）：REFUTED → 修訂。multi 用空的資源清單；multi 沒有結構化結果算未完成；lane 設定讀不到時應有的請求數記為 0；逾時依間隔與請求數算出。
- REQ-03（第三輪）：SURVIVED。
- REQ-04（第三輪）：REFUTED → 修訂。路徑前綴改到 `testdata` 之下；題庫至少 1 題；撤回「拒絕輸入相同的兩題」。
- REQ-05（第三輪）：REFUTED → 修訂。識別鍵加入會改變 prompt 的審查設定；缺欄位的狀態行不沿用；中斷時已完成的結果仍寫入；刪掉 S-08 重複的一條。
- REQ-06（第三輪）：SURVIVED。表頭加印審查設定的實際值。
- 第四輪（三方）：2/3 成立（正確性、簡化成立；失敗模式不成立）。採納：multi 退回單一審查算未完成（S-03 第 10 種情況）；識別鍵補上 prompt 預算係數；專案設定目錄是 symlink 時先解析；findings 一律寫成陣列；寫明兩種略過標記；被刪除的檔案不能有區域。未採納並列為風險：`-report` 指到別的 `.md` 檔會蓋掉它（要打錯旗標才會發生）；回應被輸出上限截斷時 single 與 reflect 仍算完成、記為沒有結構化結果；手動驗證只跑預設的 single，multi 沒有用真實模型跑過。
- 第三輪未採納的建議：finding 行範圍的寬度上限；S-02 的連線檢查擴到 reflect 與 multi；`-quality` 搭配 `-fixtures` 或 `-store` 時拒絕。
- 整體審查之後（使用者核准的修訂）：REQ-03、REQ-06 修訂。訊號改用配對題 recall 對警報率判定；對照題或配對的缺陷題有任何一次沒有結構化結果時 `signal: unknown`。未採納：最小差距的門檻（12 題的樣本撐不起一個有依據的門檻值）。
