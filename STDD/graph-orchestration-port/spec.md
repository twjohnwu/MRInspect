---
status: approved
approved_date: 2026-12-25
approved_fingerprint: b2a3056cdbb9310756a7f4d3c186f80a4b728f36434fc62a050565d74de8ddcb
design_ux_fingerprint: null
language: zh-TW
---

# graph-orchestration-port：用 LangGraph 重做 `multi` 審查的編排

## 背景與價值

`multi` 審查的編排是手寫的 Go：展開 lane、收集失敗、合併、存檔、接著跑。這個 change 用 LangGraph 把同一段編排再寫一次，另加一個有人工中斷的延伸圖，用來親手比較兩種寫法。

Python 只寫編排。組 prompt、解析回應、合併 finding、計分都由一個小的 Go 輔助程式呼叫現有的 Go 函式完成，所以兩個版本的差別只在編排與呼叫模型的那一層。

v1 能說明的事只有兩件：

- 給同樣的 lane 回應，兩個版本得到同樣的結果（S-05）。
- 兩種編排寫起來與跑起來的第一手差異（S-12、S-13，由使用者自己寫下）。

v1 **不能**說明哪個版本的審查品質比較好。每題只跑 3 次，看不出品質差異。兩邊分數不同時，原因可能是抽樣雜訊、移植的錯誤，或執行條件不同（例如日期、當時的服務狀況）。

## System context

```mermaid
flowchart LR
  Q[eval/quality-cases.yaml 與 projects/] --> H[Go 輔助程式 gohelper]
  H -->|dump| P[prompt 目錄與 manifest.json]
  P --> G[graph_port run]
  G -->|parse、merge| H
  G --> M[AI provider]
  G --> C[runs/checkpoints.sqlite]
  G --> R[runs/graph.jsonl 與 runs/usage.jsonl]
  E[mrinspect eval -quality -modes multi] --> S[.mrinspect-eval/quality.jsonl]
  R -->|score| H
  S -->|score| H
  H --> O[兩份格式相同的品質報告]
```

## 位置與執行目錄

- Python 專案在 `experiments/graph-port/`，模組名稱是 `graph_port`。Go 輔助程式在 `experiments/graph-port/gohelper/`，是這個 Go module 裡的一個 `package main`。
- 執行檔建在 `experiments/graph-port/bin/gohelper`：`go build -o experiments/graph-port/bin/gohelper ./experiments/graph-port/gohelper`。`bin/` 已在 repo 的 `.gitignore`。
- `experiments/graph-port/.gitignore` 排除 `runs/` 與虛擬環境。
- Go 輔助程式在 `./...` 之內，所以現有的 build、test、lint 都會檢查它。Python 不進 CI。
- `go`、`make` 與 `gohelper` 的指令在 repo 根目錄執行，因為審查從目前目錄讀 `projects/`（`internal/qualityeval/review.go:30`）。`pytest` 與 `python -m graph_port` 在 `experiments/graph-port/` 執行。`pytest` 會自己建置一份 `gohelper`，所以需要 Go 工具鏈。

## 已知限制（本 change 接受）

- **prompt 裡有日期。** 組 prompt 時會寫入當天的本地日期（`internal/prompt/composer.go:260`），輸入雜湊不含它（`internal/qualityeval/state.go:96-102`）。Go 版在不同日期送出的 prompt 與 dump 出來的只差日期行。
- **程式內建的 prompt 範本不在輸入雜湊內。** 改過範本之後，要刪掉 `runs/prompts/`、`runs/graph.jsonl`、`runs/graph-attempts-*.jsonl`、`runs/extended.jsonl`、`runs/usage.jsonl`、`runs/checkpoints.sqlite`（連同同名的 `-wal`、`-shm` 檔）與 `.mrinspect-eval/quality.jsonl`，再重新 dump、重跑兩個版本。工具查不出這種不一致。
- **可能重送一個 lane。** lane 的結果是在背景寫進 checkpoint，行程剛好在這時被中斷，下次會重送這個 lane。
- **用量可能少算。** 行程在請求途中被中斷時，那個請求沒有用量紀錄。
- **Go 的 token 與延遲是「未記錄」。** `LogAIAPICall` 只把數字留在記憶體（`internal/logger/logger.go:169-193`），狀態檔沒有這兩種欄位（`internal/qualityeval/state.go:27-37`）。
- **不防兩個指令同時跑。** 結果檔與 checkpoint 沒有鎖。
- **`runs/` 含模型寫的文字。** checkpoint 與延伸圖的結果有 finding 的標題與說明，不進版控。
- **不移植審查文字的大小上限。** Go 排版後的審查文字超過 900000 位元組時，這次審查失敗（`internal/mcpserver/review.go:32,93`）。`replay` 走同一條路，工具回錯誤時讀不到任何 finding（`internal/qualityeval/review.go:263-267`），所以這種回應下 Go 沒有結果行、`findings` 是空的；移植圖不排版文字，仍算完成。兩邊在這裡不相同。

## 與既有程式的關係

`mrinspect` 不加旗標，行為不變。輔助程式需要的函式有些沒有匯出，正式程式只做下列匯出、搬移，以及 P5 那一個組合既有函式的新函式，不改既有邏輯：

| 編號 | 現在的位置 | 改法 | 誰需要 |
|---|---|---|---|
| P1 | `qualitySettings` 與它讀的環境變數名稱（`cmd/mrinspect/evalquality.go:32,225-234`） | 搬到 `internal/qualityeval` 並匯出；常數 `promptBudgetFactorEnv` 一起搬，用到它的 `cmd/mrinspect/evalquality_test.go:42,404` 跟著改 | `dump`、`replay`、`score` |
| P2 | `qualityHeader`（`cmd/mrinspect/evalquality.go:238-249`） | 搬到 `internal/qualityeval` 並匯出 | `score` |
| P3 | `Run` 裡算每一題輸入雜湊的幾行（`internal/qualityeval/run.go:108-115`） | 抽成一個匯出的函式，`Run` 改為呼叫它 | `dump` |
| P4 | `toItems`（`internal/mcpserver/items.go:42-64`） | 匯出 | `merge`，經由 P5 |
| P5 | `cutPath` 與 `toolItem.finding`（`internal/qualityeval/review.go:208-222`） | 新增一個匯出的函式（不是單純匯出），把 `lane.Merge` 的結果轉成狀態檔的 finding：依序經過已匯出的 `reviewer.BlockFindings`（`internal/reviewer/findings_block.go:48`）、P4 與這兩個函式，順序與 `internal/mcpserver/review.go:201` 相同 | `merge` |
| P6 | OpenAI HTTP client 的 60 秒時限（`internal/ai/openai.go:49`） | 改成匯出的常數 | `dump` |

需要其他正式程式的修改時，停下來回報，不自行擴大。

## Domain Language

| Term | Exact meaning | Do not use |
|---|---|---|
| Go 版 | `mrinspect eval -quality -modes multi` 跑的手寫編排 | 舊版 |
| 移植圖 | REQ-03 的 LangGraph 圖，與 Go 版比較 | 新版 |
| 延伸圖 | REQ-07 的 LangGraph 圖，多了人工中斷，不計分 | 進階版 |
| 輔助程式 | `gohelper` | 橋接器 |
| 一次 | 一個（題、第幾次）的審查 | 回合 |
| 完成 | 這一次每個啟用的 lane 都成功 | 成功 |
| lane 失敗 | 一個 lane 用完嘗試次數仍沒有可用的結果；種類是 `generate`（REQ-04 判定的請求失敗，含逾時）或 `parse`（回應不能用，含 `anthropic` 的 `text` 區塊是空字串） | lane 錯誤 |
| 結果行 | 與 Go 狀態檔同格式的一行，代表一次完成的審查 | 紀錄 |
| prompt 目錄 | `dump` 寫出的目錄 | 快照 |

## REQ-01 輔助程式 `dump`：寫出 lane prompt

`gohelper dump [-cases <file>] [-diffs <dir>] <dir>`。`-cases` 與 `-diffs` 預設是 `eval/quality-cases.yaml` 與 `eval/quality-cases`（`cmd/mrinspect/evalquality.go:25-27`），`replay` 與 `score` 也有這兩個選項。

- **prompt 從真正的路徑取得。** 對每一題呼叫一次 `qualityeval.ReviewOnce`（`internal/qualityeval/review.go:60`），模式 `multi`，間隔 0，provider 是一個只記下 prompt 與模型名稱、然後回傳錯誤的假 provider。
- **prompt 與 lane 的對應。** 假 provider 收不到 lane id。品質 eval 一次只跑一個 lane、每個 lane 只試一次（`internal/qualityeval/review.go:116,120`），lane 依宣告順序啟動（`internal/lane/fanout.go:80-95`），所以第 n 個請求屬於第 n 個啟用的 lane。請求數不等於啟用的 lane 數時，對應不可靠，`dump` 失敗。
- **輸出。** `<dir>/<case id>/<lane id>.txt` 是 prompt 的原始位元組。`<dir>/manifest.json` 的欄位如下：

| 欄位 | 內容 |
|---|---|
| `format` | 整數 `1` |
| `generated_at`、`prompt_date` | 產生時間（RFC 3339，含本地時區）與本地日期 |
| `provider`、`model` | 目前設定的 provider 與模型 |
| `lane_order`、`enabled_lanes` | 全部宣告的與啟用的 lane id，依宣告順序 |
| `settings` | 這個 provider 的請求設定：`max_output_tokens`、`temperature`、`timeout_ms`、`store`，依 REQ-04 的表；這個 provider 不送的欄位是 `null` |
| `cases[]` | 依題庫順序：`id`、`input`（與狀態檔的 `input` 相同）、`prompts[]` |
| `cases[].prompts[]` | `lane`、`model`、`file`（相對路徑）、`sha256` |

  `model` 在 lane 設定有指定模型時是那個值，否則是整體的模型（`internal/lane/fanout.go:131-134`）。
- **整個目錄一次出現。** `<dir>` 的上層目錄不存在時先建立。再寫到同一層的暫存目錄，全部成功才改名成 `<dir>`。失敗時刪掉暫存目錄。`<dir>` 已存在時不執行，不論內容。
- **下列情況失敗，exit code 非 0，沒有 `<dir>`。** 請求數不對；審查的 `Reason` 指出有檔案因為大小上限被略過或取不到 diff（`internal/qualityeval/completion.go:56-57`）；prompt 不是合法的 UTF-8；lane id 含英數字、`-`、`_` 以外的字元；執行中跨過午夜。
- **輔助程式碰不到憑證，也送不出東西（全部子指令）。** 它不讀 `.env`，不建立真的 provider。設定載入要求 `AI_PROVIDER_KEY` 有值（`internal/config/config.go:148-151`），所以它一開始就把自己行程裡的這個變數換成固定的假值。
- **設定要在 shell 裡。** `mrinspect eval` 會讀 `.env`（`cmd/mrinspect/main.go:42`），輔助程式不會。只寫在 `.env` 的 provider、模型或服務名稱，會讓兩邊的輸入雜湊不同。執行前要把這些變數匯出到 shell；shell 的值優先於 `.env`（`internal/config/dotenv.go:76-88`）。

### S-01 dump 的 prompt 與品質 eval 送出的相同

- GIVEN 兩題、三個宣告的 lane（一個停用、一個指定自己的模型）；shell 沒有設 `AI_PROVIDER`、`MRI_SERVICE_NAME` 與任何模型變數（provider 因此是 `openai`，`internal/config/config.go:157`）；這三個 lane 屬於 `projects/` 的預設系統，沒有登記的服務名稱會用它（`internal/project/loader.go:58-64`）；目前目錄有一個 `.env`，設了 `MRI_SERVICE_NAME` 與 `OPENAI_MODEL`，值都與程式預設不同；`AI_PROVIDER_KEY` 是一個測試字串，`HTTPS_PROXY`、`HTTP_PROXY` 指向一個計算連線數的本機伺服器；`<dir>` 的上層目錄不存在
- WHEN 以建好的執行檔在子行程執行 `dump`；再以會記錄 prompt 並回傳合法回應的假 provider 直接呼叫 `qualityeval.Run`，模式 `multi`，設定不讀 `.env`；兩者跨過午夜時整組重做；另外分別以已存在的 `<dir>`、一個啟用的 lane 缺範本檔各執行一次 `dump`；最後拿掉 `AI_PROVIDER_KEY`，對新的 `<dir>` 再執行一次
- THEN 第一次 exit code 是 0，有 4 個 prompt 檔與 1 個 `manifest.json`，每個 prompt 檔與假 provider 收到的對應 prompt 逐位元組相同，`sha256` 相符；
  AND `lane_order` 有 3 個 id，`enabled_lanes` 有 2 個，manifest 的 `model` 是程式預設值（`internal/config/config.go:209`），不是 `.env` 的值，指定模型的 lane 列出自己的模型；
  AND 每題的 `input` 等於 `Run` 寫進狀態檔的 `input`（服務名稱是預設的 `unknown`，`internal/config/config.go:226`）；
  AND 缺範本與 `<dir>` 已存在的兩次 exit code 非 0，已存在的 `<dir>` 內容不變，沒有留下暫存目錄；沒有 key 的那次 exit code 是 0；
  AND 計數伺服器收到 0 個連線，測試字串不出現在任何輸出與檔案
- Test mapping: `experiments/graph-port/gohelper/dump_test.go::TestDump_PromptsMatchEvalRequests`
- Verification command: `go test ./experiments/graph-port/gohelper/ -run 'TestDump_PromptsMatchEvalRequests' -count=1`（repo 根目錄）

## REQ-02 輔助程式 `parse`、`merge`、`replay`、`score`

`parse` 與 `merge` 從 stdin 讀一個 JSON 物件，在 stdout 寫一個 JSON 物件。輸入不合格式時 exit code 是 2，stdout 是空的。

- **`parse`。** 輸入 `{"lane","reply"}`。用 `lane.Parse` 與預設上限（`internal/lane/parse.go:18-22,141`），再檢查回應的 lane id 與 `lane` 相同；這個檢查在 Go 版屬於 lane 的執行，不在 `lane.Parse` 裡（`internal/lane/parse.go:259-266`）。輸出 `{"ok":true,"findings":[…]}` 或 `{"ok":false,"reason":…}`，兩者的 exit code 都是 0。
- **`merge`。** 輸入 `{"lane_order","results":[{"lane","findings"}]}`，只含成功的 lane。先依 `lane_order` 排好 `results`，再呼叫 `lane.Merge`（`internal/lane/merge.go:18`），所以輸入的先後不影響輸出。輸出 `merged`（`lane.Merge` 的結果）與 `findings`（同一份結果的狀態檔格式：`file`、`line`、`end_line`、`severity`，見 `internal/qualityeval/score.go:7-12`）。
- **`replay <case> <replies-dir>`。** 每個啟用的 lane 要有一個 `<lane>.txt`（回應的文字）或 `<lane>.error`（provider 回傳錯誤），少了任何一個就不執行。用回放這些內容的假 provider 跑 `qualityeval.Run`，每題 1 次，狀態檔在暫存目錄。stdout 是一行 JSON：`complete`、`reason`、`line`、`findings`。`line` 是 Go 寫進狀態檔的那一行；未完成時 Go 不寫狀態行（`internal/qualityeval/run.go:209-221`），所以是 `null`，`findings` 仍是其他 lane 合併的結果。`qualityeval.Run` 會丟掉未完成那次的 findings（`internal/qualityeval/run.go:92`），所以輔助程式要在自己傳給 `Run` 的審查函式裡把它們留下來。stdout 只有這一行 JSON，日誌只寫到 stderr；`mrinspect eval` 的 logger 寫在 stdout（`cmd/mrinspect/evalquality.go:83`），不能照抄。
- **`score <state.jsonl> <report.md>`。** 以現有的 `Run`、`BuildReport`、`WriteReport` 對全部的題、模式 `multi`、每題 3 次產生品質報告。沒有存檔的次不送出，在報告裡列為未完成。報告完整時 exit code 是 0；不完整時寫到 `<report>.incomplete.md`，exit code 是 1（`internal/evalfile/report.go:27-41`）。狀態檔不存在時不執行。狀態檔的內容不會改變。

### S-02 四個子指令的輸入與輸出

- GIVEN 一份合法的 lane 回應、一份 lane id 不符的、一份沒有 JSON 的；兩個 lane 的 findings，其中一筆的路徑含控制字元、一筆的路徑超過 512 位元組且切點落在多位元組字元中間；一份每題 3 次都齊全的狀態檔，與少一行的複本；`replay` 的三組回應：全部合法、一個 lane 是 `.error`、缺一個檔；`AI_PROVIDER_KEY` 是一個測試字串，`HTTPS_PROXY`、`HTTP_PROXY` 指向一個計算連線數的本機伺服器
- WHEN 以建好的執行檔在子行程對每一項執行對應的子指令；`merge` 另以相反的 `results` 順序再執行一次；`parse` 另以不是 JSON 的 stdin 執行一次
- THEN `parse` 依序是 `ok` 為 true、false、false，exit code 都是 0；不是 JSON 的 stdin 使 exit code 是 2；
  AND `merge` 兩次的輸出相同，`findings` 的路徑沒有控制字元，不超過 512 位元組，是合法的 UTF-8；
  AND `score` 對齊全的狀態檔 exit code 是 0，報告與 Go 的 `BuildReport` 對同一份結果產生的內容相同（時間除外）；對少一行的 exit code 是 1，只有 `.incomplete.md`；兩個狀態檔的內容都沒變；
  AND `replay` 第一組的 `line` 有狀態檔的 9 個欄位；第二組 `complete` 是 false、`line` 是 `null`、`findings` 有其他 lane 的結果；第三組 exit code 非 0；前兩組的 stdout 恰好是一行 JSON；
  AND 全部執行完，計數伺服器收到 0 個連線，測試字串不出現在任何輸出與檔案
- Test mapping: `experiments/graph-port/gohelper/commands_test.go::TestCommands_InputAndOutput`
- Verification command: `go test ./experiments/graph-port/gohelper/ -run 'TestCommands_InputAndOutput' -count=1`（repo 根目錄）

## REQ-03 移植圖

- **環境。** Python 3.11 以上。`pyproject.toml` 固定 `langgraph==1.3.6`、`langgraph-checkpoint-sqlite==3.2.0`、`openai==3.76.1`、`anthropic==2.25.0`、`google-genai==3.12.0`、`pytest==9.2.0`、`pytest-asyncio==1.5.0`（2026-12-25 在 PyPI 上的版本）。`requirements.lock` 進版控，列出全部間接依賴的版本與 sha256，安裝時驗證雜湊。第一次產生時逐一確認不認得的間接依賴的來源；`langgraph-checkpoint-sqlite` 3.2.0 依賴的 `meteorjson` 是其中之一。
- **圖的形狀。** 非同步的 `StateGraph`，用 `Send` 對每個啟用的 lane 各開一次 lane 節點，全部結束後進合併節點。
- **lane 節點。** 讀 prompt 檔的位元組，核對 `sha256`，呼叫模型，把文字交給 `gohelper parse`。
- **lane 失敗是資料。** 圖的 state 記下 lane id 與種類，其他 lane 照跑。與 Go 版相同：失敗的 lane 是一個結果，不是中斷（`internal/lane/fanout.go:160-173`）。
- **合併節點。** 把成功的 lane 交給 `gohelper merge`。Python 不解析、不排序、不合併 finding。
- **state 的內容。** 只放一般的 JSON 值：題、次、provider、模型、`input`、各 lane 的結果與合併結果。不放 prompt、模型的原始回應、錯誤文字或 key。
- **輔助程式自己失敗時整個指令停止。** exit code 2、當掉或沒有回應不是 lane 失敗，因為 Go 版沒有對應的情況。

### S-03 LangGraph 的行為與本文件依賴的相同

- GIVEN 依 `requirements.lock` 裝好的環境；幾個不連網路的小圖，checkpoint 存在暫存的 SQLite 檔
- WHEN 逐項試驗下表的每一列
- THEN 每一列都有一個測試，結果與「依賴的行為」相同；任何一列不同時測試失敗，訊息指出是哪一列，實作停下來回報，不改行為要求
- Test mapping: `experiments/graph-port/tests/test_probe.py`
- Verification command: `pytest tests/test_probe.py`（在 `experiments/graph-port/`）

「來源」是寫這份 spec 時在套件原始碼裡讀到的位置，**只讀過，沒有執行過**。

| 依賴的行為 | 來源 | 用在 |
|---|---|---|
| 一個 lane 完成後、下一個 lane 執行中行程被強制結束，重開檔案時完成的 lane 的結果還在；以 `None` 為輸入再呼叫，只跑沒完成的 lane | `langgraph/pregel/_loop.py:542-567` 在節點完成時送出寫入，不等它寫完 | S-08 |
| 先用 `aget_state` 就能分辨沒跑過、跑到一半、停在中斷點與已結束；對已結束的 `thread_id` 以 `None` 再呼叫，不會執行任何節點 | 未在文件找到明確說明 | S-09 |
| `adelete_thread` 刪掉一個 `thread_id` 的全部 checkpoint | `langgraph/checkpoint/sqlite/aio.py:625-643` | S-09 |
| 續跑時，呼叫 `interrupt()` 的節點從頭執行 | `langgraph/types.py:991` | S-10 |
| 節點逾時的例外是 `langgraph.errors.NodeTimeoutError`，不是內建 `TimeoutError` 的子類別 | `langgraph/errors.py:232-241` | S-09 |
| `max_concurrency` 設成 1 時，同時只有一個 lane 節點在執行，而且依 `Send` 的順序 | `langgraph/pregel/_executor.py:143-145`；順序沒有找到說明 | S-07 |
| 用量欄位：OpenAI 與 Anthropic 是 `input_tokens`、`output_tokens`；Gemini 是 `prompt_token_count`、`candidates_token_count`、`thoughts_token_count` | 三個 SDK 的型別定義 | S-11 |

## REQ-04 三個 provider 的轉接函式

- **登錄表。** 一張表把名稱 `openai`、`anthropic`、`gemini` 對應到轉接函式。manifest 的 `provider` 不在表裡時不送請求，exit code 非 0，訊息含那個名稱。每個轉接函式直接使用該 provider 自己的 SDK。
- **請求設定與 Go 相同。** Go 的品質 eval 對每個 lane 只指定模型（`internal/lane/fanout.go:111`），其他設定來自 provider：

| provider | 輸出 token 上限 | temperature | 其他欄位 | 單次時限 | Go 的依據 |
|---|---|---|---|---|---|
| `openai` | 有 | 不送 | `store: false` | 60 秒與設定值取小的 | `internal/ai/openai.go:49,255-260` |
| `anthropic` | 有 | 不送 | 無 | 設定值 | `internal/ai/anthropic.go:174-180` |
| `gemini` | 有 | 有 | 無 | 設定值 | `internal/ai/gemini.go:242-245` |

  時限的設定值是 `AI_PER_CALL_TIMEOUT_MS`，預設 120000（`internal/config/config.go:245`、`internal/ai/retry.go:113-116`）。manifest 的 `settings.timeout_ms` 是算好的值：`openai` 是 60000 與設定值取小的（`internal/ai/openai.go:49`），另外兩者是設定值。轉接函式以它當單次時限，逾時算請求失敗。`settings` 裡是 `null` 的欄位不送。`gemini` 的 `temperature` 是 0.1（`internal/config/config.go:206`），Go 轉成 float32 才送（`internal/ai/gemini.go:244`），所以比較時兩邊都轉成 float32。prompt 是唯一的一則使用者訊息，沒有系統訊息、工具或結構化輸出。
- **取出文字的規則與 Go 相同。**

| provider | 規則 | Go 的依據 |
|---|---|---|
| `anthropic` | 只看第一個內容區塊。它的類型是 `text` 就用它的文字；沒有區塊或第一個是其他類型時算請求失敗。`text` 區塊的文字是空字串時不算請求失敗，空字串交給解析，結果是 `parse`（`internal/lane/parse.go:325-335`）。後面的區塊都不看 | `internal/ai/anthropic.go:197-204` |
| `openai` | 對 `output` 裡類型是 `message` 或沒有類型的每個項目，依序串接每個內容的 `text`，不看內容的類型；結果是空的就算請求失敗。SDK 的 `output_text` 會略過其他類型的內容，不能用 | `internal/ai/openai.go:285-288,321-341` |
| `gemini` | 只看第一個候選，串接不是思考內容（`thought`）的文字；結果是空的就算請求失敗 | `internal/ai/gemini.go:265-268`，`google.golang.org/genai@v1.8.0/types.go:1895-1943` |

- **單獨的 surrogate。** 回應裡不成對的 `\ud800` 這類跳脫，Go 會解成 U+FFFD（標準庫 `encoding/json` 的行為，由 S-05 第 7 組驗證）。Python 的字串會原樣保留，直接編成 UTF-8 會出錯。交給 `gohelper` 的 JSON 一律只用 ASCII 跳脫，由 Go 解碼。SDK 自己解不開這種回應時，改從 SDK 提供的原始回應取文字。
- **一次呼叫一個 HTTP 請求。** SDK 的重試都要關掉。`google-genai` 沒有給重試設定時，連線錯誤可能自動再送一次（`google/genai/_api_client.py:2302`，只讀過，沒有執行過），所以要明確設成 1 次。
- **不受環境變數影響。** 程式一開始讀出 `AI_PROVIDER_KEY`，再從自己的行程刪掉它，並刪掉 `OPENAI_`、`ANTHROPIC_`、`GOOGLE_`、`GEMINI_`、`LANGSMITH_`、`LANGCHAIN_` 開頭的變數，然後把 `LANGSMITH_TRACING` 設成 `false`。這些都在載入 LangGraph 與 SDK 之前。
- **base URL。** 一律明確給 SDK，預設是官方網址，`--base-url` 可以改。只接受 `https`，主機是本機位址時也接受 `http`。
- **錯誤。** SDK 的任何例外都轉成同一種錯誤。訊息先把 key 換掉，再取第一行，最多 200 個位元組，不切斷字元；Go 版也是這個上限（`cmd/mrinspect/evalquality.go:33-36,189-221`）。原本的例外不附在後面。訊息只寫到 stderr。
- **key。** 不寫進任何檔案、checkpoint、stdout 或 stderr。缺少時不送請求，exit code 非 0。
- **模型的輸出不可信。** 它只經過解析與計分，不執行、不拿來組路徑或指令。

### S-04 取出文字的規則與 Go 相同

- GIVEN `tests/fixtures/provider-replies/<provider>/` 的一組檔案，每個案例有一份完整的 HTTP 回應內容與一份預期結果（文字，或請求失敗）。每個 provider 都有：單一文字；沒有內容；文字裡有不成對的 surrogate 跳脫。另有 `anthropic` 的思考區塊在文字之前、文字之後另有第二個文字區塊、第一個區塊是 `text` 但文字是空字串；`openai` 的 `reasoning` 項目加兩個 `message`、內容類型不是 `output_text` 但有 `text`；`gemini` 的思考內容夾在兩段文字之間、兩個候選
- WHEN Go 測試把每份回應經本機測試伺服器交給 `internal/ai` 的真實 provider；Python 測試把同一份回應經假伺服器交給轉接函式
- THEN 兩邊的每一個案例都等於同一份預期結果；
  AND 兩邊執行的案例數都等於目錄裡的案例數；
  AND 空字串案例的預期結果是空字串，不是請求失敗，Go 測試另對它執行 `parse`，`ok` 是 false
- Test mapping: `experiments/graph-port/gohelper/provider_replies_test.go::TestProviderReplies_ExpectedMatchesGo`、`experiments/graph-port/tests/test_providers.py::test_reply_text_matches_go`
- Verification command: `go test ./experiments/graph-port/gohelper/ -run 'TestProviderReplies_ExpectedMatchesGo' -count=1`（repo 根目錄），再 `pytest tests/test_providers.py::test_reply_text_matches_go`（在 `experiments/graph-port/`）

真實的 provider 只在 Go 的測試裡建立，用假的 key 連本機測試伺服器。輔助程式的執行檔不建立它。

### S-05 同樣的 lane 回應得到同樣的結果

- GIVEN 一題、三個啟用的 lane；每一組都加 `--runs 1`，用新的 `--runs-dir`。下列每一組都有給假伺服器的 HTTP 回應，與給 `replay` 的文字或 `.error`；兩者依 S-04 的預期結果對應：
  1. 三個 lane 都合法，有同檔案、同類別、行距 3 以內的重複 finding，一筆沒有行號，一筆的路徑含控制字元且超過 512 位元組
  2. 三個 lane 都合法，沒有任何 finding
  3. 一個 lane 回 HTTP 500
  4. 一個 lane 的回應 lane id 不符
  5. `anthropic` 的一個 lane 第一個區塊不是文字
  6. `openai` 的一個 lane 把回應分在兩個 `message`
  7. 一個 lane 的 finding 標題與檔案路徑有不成對的 surrogate 跳脫：跳脫寫在 HTTP 回應本文的文字欄位，所以 Python 解出的字串含單獨的 surrogate；`replay` 的文字在同樣位置是 U+FFFD
- WHEN 每一組各以移植圖跑一次，並執行一次 `gohelper replay`
- THEN 兩邊的 `complete` 相同；第 3、4、5 組是 false，其他是 true；
  AND 完成的組，`runs/graph.jsonl` 的那一行除了 `time` 之外與 `replay` 的 `line` 相同；
  AND 未完成的組，`runs/graph.jsonl` 沒有新的行，`replay` 的 `line` 是 `null`，stdout 的 `findings` 與 `replay` 的 `findings` 相同，`failed_lanes` 指出那個 lane 與種類（`generate`、`parse`、`generate`）；
  AND 第 7 組結果行的檔案路徑含 U+FFFD
- Test mapping: `experiments/graph-port/tests/test_parity.py::test_same_replies_same_result`
- Verification command: `pytest tests/test_parity.py::test_same_replies_same_result`（在 `experiments/graph-port/`）

### S-06 請求設定、錯誤與 key

- GIVEN 三個 provider；一題，每次 `run` 都加 `--runs 1`；`dump` 對每個 provider 以輸出 token 上限 1234、單次時限 90000 毫秒產生的 manifest；一個記錄每個請求的假伺服器；環境變數把 SDK 的 base URL、額外標頭與 LangSmith 的追蹤指到第二個假伺服器；key 是一個測試字串
- WHEN Go 測試以同樣的設定讓真實的 provider 送一個請求；Python 對每個 provider 各跑一次成功的審查（以下每一次都用新的 `--runs-dir`，才不會沿用前一次的結果行）；再讓伺服器回 HTTP 500，內容有兩行，第一行是 key 接 500 個字；再讓伺服器直接關閉連線；再把 manifest 的 `settings.timeout_ms` 改成 1000，讓伺服器收下請求後一直不回應；再分別以沒有 key、`provider` 是 `no-such-provider`、`--base-url http://example.com` 執行
- THEN Go 與 Python 的請求裡，模型等於 manifest 裡那個 lane 的 `prompts[].model`，輸出 token 上限、temperature 與 `store` 等於 `settings`（`null` 表示請求沒有這個欄位；`gemini` 的 temperature 以 float32 比較）；
  AND 產生出的 manifest 裡，`settings.timeout_ms` 是 `openai` 60000、`anthropic` 90000、`gemini` 90000；
  AND 每個 lane 恰好一個請求，包含回 500、關閉連線與不回應的時候；
  AND 不回應的那次，三個 lane 都是 `generate` 失敗，exit code 非 0；
  AND 回 500 的錯誤訊息只有一行、不超過 200 位元組；key 不出現在 `runs/` 的任何檔案（含 checkpoint）、stdout 與 stderr；
  AND 第二個假伺服器一個請求都沒有收到；
  AND 最後三次 exit code 非 0，沒有請求
- Test mapping: `experiments/graph-port/gohelper/settings_test.go::TestSettings_MatchWireRequest`、`experiments/graph-port/tests/test_providers.py::test_request_settings_errors_and_key`
- Verification command: `go test ./experiments/graph-port/gohelper/ -run 'TestSettings_MatchWireRequest' -count=1`（repo 根目錄），再 `pytest tests/test_providers.py::test_request_settings_errors_and_key`（在 `experiments/graph-port/`）

## REQ-05 執行設定與 Go 的品質 eval 相同

`python -m graph_port run`。測試一律指定 `--runs-dir`、`--dump-dir` 與測試用的題庫，不碰真的結果。

| 選項 | 預設 | 說明 |
|---|---|---|
| `--dump-dir` | `runs/prompts` | prompt 目錄；題的清單來自它的 manifest。題庫檔由 `dump` 的 `-cases` 指定 |
| `--runs-dir` | `runs` | 結果檔、用量檔與 checkpoint 的目錄 |
| `--case <id>` | 全部 | 可以重複；manifest 沒有這個 id 時不執行 |
| `--runs` | 3 | 每題次數，1 到 3（`internal/qualityeval/run.go:14`） |
| `--attempts` | 1 | 每個 lane 的嘗試次數，1 到 3（`internal/qualityeval/review.go:116`） |
| `--interval` | 13 | 兩個請求的最少間隔秒數（`internal/toolselecteval/options.go:16`） |
| `--graph` | `port` | `port` 或 `extended` |
| `--helper` | `bin/gohelper` | 輔助程式的路徑 |
| `--base-url` | 官方網址 | 見 REQ-04 |
| `--test-clock <file>` | 不給，用單調時鐘 | 測試用。檔案內容是一個秒數，程式用它算請求間隔與 `duration_ms`；要等待時把秒數加進檔案後立刻返回。結果檔的 `time` 與審查時限不受影響 |
| `--review-timeout <秒>` | REQ-05 的公式 | 測試用。覆蓋一次審查的時限，以實際時間計 |
| `--test-graph-version <n>` | 程式裡的常數 | 測試用。覆蓋 REQ-06 的圖版本 |

- **一次一個 lane**，依宣告順序（`internal/qualityeval/review.go:120`）。不能調整。
- **間隔。** 這次執行的任兩個請求，開始時間至少隔 `--interval`，跨 lane、跨題都算，第一個請求不等（`internal/qualityeval/pacer.go:32-54`）。等待不算在單次時限內。
- **一次審查的時限。** 600 秒加上「間隔乘以啟用的 lane 數」（`internal/qualityeval/review.go:32,185`）。
- **完成的條件。** 每個啟用的 lane 都成功。Go 版只要一個 lane 失敗就是部分結果（`internal/reviewer/multilane.go:88`、`internal/qualityeval/completion.go:53`）。未完成的不存檔。
- **送出的順序。** 每一題的第 1 次，再第 2 次，再第 3 次（`internal/qualityeval/run.go:123-128`）。
- **連續 3 次未完成就停。** 只有送出去的審查會改變計數：完成歸零，未完成加一。沿用存檔不歸零也不加一（`internal/qualityeval/run.go:176-227`），從 checkpoint 補寫結果行也一樣。停止之後不再送請求：已有結果行的次仍沿用；checkpoint 已結束且每個 lane 都成功的次仍補寫結果行（同決策表，0 個請求）；其他都是未完成。因寫不進結果行而停止時（下一條），不再補寫。
- **寫不進結果行就立刻停。** 不再送任何請求，exit code 非 0（`internal/qualityeval/run.go:212-216`）。
- **先印出上限。** 送出第一個請求之前，在 stderr 印出最多會送幾個請求：沒有結果行的次數乘以啟用的 lane 數，再乘以 `--attempts`。
- **`--attempts` 大於 1。** 重試時重送原本的 prompt。Go 版的重試會改寫 prompt（`internal/lane/parse.go:537-555`），所以這些結果不能與 Go 版比較，結果行寫到 `graph-attempts-<n>.jsonl`，不寫進 `graph.jsonl`；判斷有沒有結果行也只看這個檔。
- **stdout。** 每一次一行 JSON：`case`、`run`、`complete`、`origin`（`sent`、`stored`、`checkpoint`、`not_run`）、`failed_lanes`、`findings`；最後一行是用量總計（REQ-08）。只用 ASCII 跳脫。
- **exit code。** 要求的次都完成是 0；延伸圖有停在中斷點的而且沒有未完成的是 3；其他非 0。

### S-07 間隔、停止規則與接著跑

- GIVEN 假伺服器；A 組：`--test-clock`、兩題、三個 lane、`--runs 1`、預設間隔；B 組：5 題、`--runs 2`、2 個 lane、間隔 0，從第 7 個請求起一律回 HTTP 500；C 組：5 題、`--runs 1`、2 個 lane、間隔 0，第 2 題已有結果行，請求一律回 HTTP 500；D 組：1 題、`--runs 1`、3 個 lane、`--attempts 2`、間隔 0，第一個 lane 第一次回不能解析的內容
- WHEN 各執行一次；B 組再以正常的伺服器執行第二次與第三次；另以 `--attempts 4`、`--runs 0`、`--interval -1`、`--case no-such-case` 各執行一次
- THEN A 組 6 個請求，任何時刻最多 1 個在進行，每一題的請求依 lane 的宣告順序，相鄰兩個請求的開始時間（假伺服器收到請求時讀時鐘檔）至少差 13 秒，第一個沒有等待；
  AND B 組第一次 12 個請求，依序屬於第 1 到 5 題的第 1 次與第 1 題的第 2 次，結果檔有 3 行，exit code 非 0；第二次 14 個請求，結果檔有 10 行，exit code 是 0；第三次沒有請求；三次在 stderr 印出的上限依序是 20、14、0；
  AND C 組 6 個請求：第 1、3、4 題未完成後停止，第 5 題的 `origin` 是 `not_run`；
  AND D 組 4 個請求，兩次給第一個 lane 的 prompt 相同，結果行在 `graph-attempts-2.jsonl`，沒有 `graph.jsonl`；
  AND 最後四次 exit code 非 0，沒有請求
- Test mapping: `experiments/graph-port/tests/test_run_settings.py`
- Verification command: `pytest tests/test_run_settings.py`（在 `experiments/graph-port/`）

## REQ-06 checkpoint 與續跑

- 使用 `AsyncSqliteSaver`，檔案是 `<runs-dir>/checkpoints.sqlite`。檔案打不開時不送請求，exit code 非 0，訊息寫出檔名。
- **`thread_id`。** `<graph>:<case id>:<run>:<摘要的前 16 個十六進位字元>`。摘要涵蓋 provider、模型、`input`、這一題每個 prompt 的 `sha256`、manifest 的 `settings`、`--attempts`、圖的名稱與圖的版本。圖的版本是程式裡的常數，改了節點或 state 的形狀就要加一。
- **同樣是沒跑完，逾時與被中斷不同。** 行程被中斷時，已完成的 lane 要保留。一次審查超過時限時，算「跑完但未完成」，與 Go 版一樣從頭重送。所以程式在逾時或有 lane 失敗時，當場刪掉這個 `thread_id` 的 checkpoint。

## Decision tables

開始一次審查時，依序看下表，用第一個符合的列。「結果行有」的定義見 REQ-08。「請求數」以 3 個啟用的 lane、`--attempts 1` 計。

| 結果行 | checkpoint | 動作 | 請求數 | Scenario |
|---|---|---|---|---|
| 有 | 不看 | 沿用結果行 | 0 | S-07 |
| 沒有 | 沒有 | 從頭執行 | 3 | S-08 |
| 沒有 | 跑到一半，已有 2 個 lane 的結果 | 只跑剩下的 lane，再合併 | 1 | S-08 |
| 沒有 | 已結束，每個 lane 都成功 | 從 checkpoint 補寫結果行 | 0 | S-09 |
| 沒有 | 已結束，有 lane 失敗 | 刪掉 checkpoint，從頭執行 | 3 | S-09 |
| 沒有 | 上次逾時，已刪掉 | 從頭執行 | 3 | S-09 |
| 沒有（延伸圖） | 停在中斷點 | 再印一次清單 | 0 | S-10 |

### S-08 行程在 lane 執行到一半時被中斷

- GIVEN 一題、`--runs 1`、三個啟用的 lane、間隔 0；`run` 在子行程執行；假伺服器收到第三個請求後不回應，1 秒後測試強制結束子行程
- WHEN 以同一個指令、正常的伺服器執行第二次；另在全新的 `--runs-dir` 正常執行一次當作對照
- THEN 第一次之後沒有結果行；
  AND 第二次只有 1 個請求，它的 prompt 是第三個 lane 的；exit code 是 0，結果行除了 `time` 之外與對照的相同
- Test mapping: `experiments/graph-port/tests/test_checkpoint.py::test_killed_run_sends_missing_lanes_only`
- Verification command: `pytest tests/test_checkpoint.py::test_killed_run_sends_missing_lanes_only`（在 `experiments/graph-port/`）

### S-09 已結束的審查：補寫結果行，或從頭重送

- GIVEN `--runs 1`、三個啟用的 lane、間隔 0，每個 lane 各有一筆不同的 finding；四組：第一組兩題，結果檔已存在但唯讀；其他組一題。第二組一個 lane 回 HTTP 500；第三組 `--review-timeout 1`，第三個 lane 不回應；第四組先正常完成一次
- WHEN 第一到三組各執行一次；再讓結果檔可寫、伺服器正常、拿掉 `--review-timeout`，以同一個指令執行第二次。第四組在完成之後逐項試驗：只把一項改得與原本不同、清空 `graph.jsonl`、再執行一次。六項分別是：prompt 目錄裡的一個 prompt（連同 `sha256`）、manifest 的 `model`、`input`、`settings.max_output_tokens`、`provider`（假伺服器改用那個 provider 的回應格式），以及 `--test-graph-version`
- THEN 第一組：第一次只送 3 個請求（第 2 題沒有送），exit code 非 0；第二次只送第 2 題的 3 個請求，第 1 題的 `origin` 是 `checkpoint`，結果檔有 2 行、每行 3 筆 findings，exit code 是 0；
  AND 第二、三組：第一次 3 個請求、沒有結果行、exit code 非 0；第二次 3 個請求，結果行恰好 3 筆 findings；
  AND 第四組：六項的每一次都送 3 個請求
- Test mapping: `experiments/graph-port/tests/test_checkpoint.py::test_finished_review_is_written_or_started_over`
- Verification command: `pytest tests/test_checkpoint.py::test_finished_review_is_written_or_started_over`（在 `experiments/graph-port/`）

## REQ-07 延伸圖：由人確認 `high` finding

`run --graph extended`。lane 與合併的節點與移植圖相同。結果**不計分**，寫到 `<runs-dir>/extended.jsonl`，不寫進 `graph.jsonl`。

- **條件分支。** 合併之後，沒有 `high` finding 就結束。有任何 lane 失敗時也直接結束，這一次算未完成，不存檔。
- **中斷。** 其他情況進一個節點，它只呼叫 `interrupt()`，內容是全部的 `high` finding。每筆有 `id`、檔案、行、標題與理由；`id` 是它在合併結果裡的位置，從 0 開始。續跑時節點會從頭執行，所以 `interrupt()` 之前不做任何有副作用的事。延伸圖沒有另外的模型請求。
- **`run` 停在中斷點時。** stdout 印出 `thread_id` 與清單，繼續跑下一次。停在中斷點不進連續未完成的計數。
- **印給人看的文字。** 只用 ASCII 跳脫，每個欄位最多 500 個字元，超過的截斷並標明。checkpoint 裡是全文。
- **續跑。** `python -m graph_port resume [--runs-dir <dir>] <thread_id> --confirm <id,id>`，在另一個行程以 `Command(resume=…)` 接著跑。`--confirm` 是人確認成立的 `id`，可以是空字串，但不能省略。不需要 key，不送請求。成功時 stdout 恰好一行 JSON：`thread_id`、`case`、`run`、`confirmed`、`unconfirmed`（兩個 `high` 的 `id` 陣列），不含模型寫的文字，exit code 是 0。
- **結果。** 每一筆 finding 都保留，多一個 `status`：人確認的 `high` 是 `confirmed`，其他 `high` 是 `unconfirmed`，`medium` 與 `low` 是 `null`。
- **拒絕。** `thread_id` 不存在、沒有停在中斷點，或 `--confirm` 有不在清單裡的 `id` 時，exit code 非 0，checkpoint 不變，可以再試；stdout 是空的，原因寫到 stderr。
- **`extended.jsonl` 的一行。** `thread_id`、`provider`、`model`、`input`、`case`、`run`、`findings`（`lane.Merge` 的欄位加上 `id` 與 `status`）、`time`。圖跑到結尾才寫。`thread_id` 相同的一行已存在時沿用，不送請求。

### S-10 沒有 `high` 就結束，有就停下來等人

- GIVEN 三個啟用的 lane、間隔 0；三題的回應：甲只有 `medium` 與 `low`；乙有 3 筆 `high` 與 1 筆 `medium`，其中一筆 `high` 的標題有 600 個字與終端機控制碼；丙有 `high`，但一個 lane 回 HTTP 500
- WHEN 三題分別以 `--graph extended --runs 1 --case <id>` 執行；乙再執行一次同一個指令；再各在新的行程對乙執行 `resume`：不存在的 `thread_id`、`--confirm 99`、確認其中一筆 `high`、再確認同一筆一次
- THEN 三題各 3 個請求，exit code 依序是 0、3、非 0；丙沒有印出清單，也沒有存檔；
  AND 乙印出的清單恰好 3 筆 `high`，沒有 ASCII 以外的位元組與控制字元，長標題被截斷；重新執行印出相同的清單，沒有新的請求；
  AND 四次 `resume` 都沒有請求，只有第三次的 exit code 是 0；第三次的 stdout 是一行 JSON，`confirmed` 有 1 個 `id`、`unconfirmed` 有 2 個，沒有標題文字，其他三次的 stdout 是空的；
  AND `extended.jsonl` 有 2 行；乙的 4 筆 findings 都在，`status` 有一筆 `confirmed`、兩筆 `unconfirmed`、一筆 `null`，長標題是全文；沒有 `graph.jsonl`
- Test mapping: `experiments/graph-port/tests/test_extended_graph.py::test_human_confirms_high_findings`
- Verification command: `pytest tests/test_extended_graph.py::test_human_confirms_high_findings`（在 `experiments/graph-port/`）

## REQ-08 結果檔與用量檔

- **`graph.jsonl`。** 移植圖每完成一次就寫一行，欄位與 Go 的狀態檔相同（`internal/qualityeval/state.go:27-37`）：`mode` 固定是 `multi`，`structured` 固定是 `true`，`findings` 沒有內容時是 `[]`，`time` 是 UTC 的 RFC 3339。
- **「這一次已有結果行」。** 結果檔裡有一行的 `provider`、`model`、`mode`、`input`、`run` 五欄都相同（`internal/qualityeval/state.go:40-47`）。`provider`、`model`、`input` 取自 manifest（`model` 是整體的模型），`mode` 是 `multi`；`case` 不在鍵裡。`--attempts` 大於 1 時，結果檔是 `graph-attempts-<n>.jsonl`。
- **附加的規則與 Go 相同。** 檔案最後一個位元組不是換行時先補一個；寫完要 `fsync`（`internal/evalfile/jsonl.go:17-49`）。沿用時，缺欄位或讀不懂的行略過並警告行號，不印內容；同一個鍵取最後一行（`internal/qualityeval/state.go:49-78`）。
- **`usage.jsonl`。** 每次模型呼叫一行，每次合併節點一行：`manifest`（manifest 檔的 `sha256`）、`graph`、`thread_id`、`case`、`run`、`node`、`lane`、`attempt`、`outcome`（`ok`、`generate`、`parse`）、`duration_ms`、`input_tokens`、`output_tokens`、`time`。
- `duration_ms` 不含等待間隔的時間。拿不到用量時 token 是 `null`，不寫成 0。Gemini 的輸出 token 是候選與思考的和，與 Go 相同（`internal/ai/gemini.go:253-259`）。
- **總計。** 只算 `manifest` 等於目前的 manifest、`graph` 是 `port`、`outcome` 是 `ok` 的模型呼叫。未完成的審查與重送的 lane 也算在內，因為它們用掉了額度。`generate` 與 `parse` 的行另列次數與 token。有 `null` 時列出筆數。`run` 結束時在 stdout 的最後一行印出總計，格式是 `{"usage_totals":{"calls","input_tokens","output_tokens","calls_without_usage","generate":{"calls","input_tokens","output_tokens"},"parse":{"calls","input_tokens","output_tokens"}}}`，值都是整數。前四欄只算 `ok` 的呼叫。三組 token 的和都不加 `null`。
- 兩個檔都不含 prompt、模型的原始回應、錯誤文字、finding 的標題與說明，也不含 key。

### S-11 結果行與用量

- GIVEN `--test-clock`、間隔 13 秒、一題、三個啟用的 lane；`graph.jsonl` 已有一行缺欄位、沒有換行結尾的內容；`usage.jsonl` 已有另一個 manifest 的行與 `extended` 的行；第一個 lane 成功，輸入 100、輸出 20，耗時 2 秒（假伺服器回應前把時鐘檔加 2）；第二個 lane 成功但沒有用量；第三個 lane 的回應解析不了，輸入 50、輸出 5
- WHEN 以 `--runs 1` 執行一次；再讓三個 lane 都成功，以同一個指令執行第二次
- THEN 第一次之後 `graph.jsonl` 不變，`usage.jsonl` 多 4 行，第一個 lane 的 `duration_ms` 是 2000，第二個的 token 是 `null`，第三個的 `outcome` 是 `parse`；總計是輸入 100、輸出 20、一筆沒有用量，解析失敗另列 1 次、50 與 5；stdout 最後一行的 `usage_totals` 是 `calls` 2、`input_tokens` 100、`output_tokens` 20、`calls_without_usage` 1、`generate.calls` 0、`parse` 的三欄 1、50、5；
  AND 第二次之後 `graph.jsonl` 的舊內容不變，新的一行單獨成行，欄位名稱恰好是 9 個；stderr 有一則寫出行號的警告；
  AND 第二次的總計包含第一次的行，不包含另一個 manifest 與 `extended` 的行；
  AND 兩個檔都沒有回應裡的標題文字
- Test mapping: `experiments/graph-port/tests/test_results.py::test_result_line_and_usage`
- Verification command: `pytest tests/test_results.py::test_result_line_and_usage`（在 `experiments/graph-port/`）

## REQ-09 比較由使用者寫

程式不產生比較報告，也沒有 Python 的計分。兩個版本各有一份由 `gohelper score` 產生、格式相同的品質報告；編排的差異由使用者在 `experiments/graph-port/NOTES.md` 自己寫。這個檔進版控，只固定五個標題，內容不預先寫好：

1. 狀態
2. 流程控制
3. 失敗處理
4. 續跑
5. 人工中斷

## Manual verification

自動測試只連本機的假伺服器。只有下面兩個 scenario 用真實的模型。

### S-12 兩個版本各跑一輪，寫下比較

- GIVEN `AI_PROVIDER`、該 provider 的模型變數、`MRI_SERVICE_NAME`、`MRI_SERVICE_TYPE` 等設定都已匯出到 shell，不是只寫在 `.env`；`AI_PROVIDER_KEY` 也在 shell；12 題、每題 3 次、3 個啟用的 lane（`projects/lanes.yaml`），每個版本最多 108 個請求，合計 216 個
- WHEN 依序執行。第 4、6 步額度用完時，隔天在同樣的設定下重跑同一條指令，直到 exit code 是 0；中間不重新 dump：
  1. repo 根目錄：`make build && go build -o experiments/graph-port/bin/gohelper ./experiments/graph-port/gohelper`
  2. repo 根目錄：`experiments/graph-port/bin/gohelper dump experiments/graph-port/runs/prompts`
  3. 確認第 2 步的 `provider`、`model` 與 `enabled_lanes` 是想要的
  4. repo 根目錄：`./bin/mrinspect eval -quality -modes multi -report experiments/graph-port/runs/go-eval.md`
  5. repo 根目錄，核對兩邊的輸入雜湊；有任何輸出就是設定不同，先修正再往下：`jq -r '.cases[].input' experiments/graph-port/runs/prompts/manifest.json | while read -r h; do grep -q "\"mode\":\"multi\",\"input\":\"$h\"" .mrinspect-eval/quality.jsonl || echo "$h"; done`
  6. `experiments/graph-port/`：`python -m graph_port run`
  7. repo 根目錄：`experiments/graph-port/bin/gohelper score .mrinspect-eval/quality.jsonl experiments/graph-port/runs/go-score.md`
  8. repo 根目錄：`experiments/graph-port/bin/gohelper score experiments/graph-port/runs/graph.jsonl experiments/graph-port/runs/port-score.md`
- THEN 人工確認：prompt 目錄有 36 個 prompt 檔；第 5 步沒有輸出；`runs/graph.jsonl` 有 36 行；第 7、8 步的 exit code 都是 0；
  AND 使用者在 `NOTES.md` 寫完五個標題，並記下兩份報告的比率與移植圖的用量總計，Go 的 token 與延遲寫「未記錄」；
  AND `NOTES.md` 沒有把分數差異寫成哪個版本比較好
- Test mapping: manual
- Verification command: `experiments/graph-port/bin/gohelper score experiments/graph-port/runs/graph.jsonl experiments/graph-port/runs/port-score.md`（repo 根目錄）

### S-13 在一題上實際中斷與續跑

- GIVEN S-12 的 prompt 目錄與 `AI_PROVIDER_KEY`
- WHEN 在 `experiments/graph-port/` 執行 `python -m graph_port run --graph extended --runs 1 --case order-list-query`；印出清單後關掉終端機，開新的終端機，執行 `python -m graph_port resume <thread_id> --confirm <其中一個 id>`；模型沒有給出 `high` 時換一題再試，最多 3 題
- THEN 人工確認：`run` 的 exit code 是 3，清單讀得懂；`resume` 的 exit code 是 0，`runs/usage.jsonl` 沒有新的模型呼叫；
  AND `runs/extended.jsonl` 的那一行裡全部 finding 都在，確認的是 `confirmed`，其他 `high` 是 `unconfirmed`；
  AND 3 題都沒有 `high` 時，把題的 `id` 記在 `NOTES.md`，這個 scenario 記為沒有驗證到
- Test mapping: manual
- Verification command: `python -m graph_port run --graph extended --runs 1 --case order-list-query`（在 `experiments/graph-port/`）

## D5 deferred（明列，不進 v1）

- Python 測試的 CI job。
- Go 版的 token 與延遲紀錄。
- 移植 `single` 與 `reflect` 模式。
- 讓 lane 帶檢索到的內容。
- lane 並行，與每題超過 3 次。
- 重現 Go 版改寫 prompt 的重試。
- 延伸圖的計分。

## Requirements Checklist

- [ ] REQ-01：`dump` 從真正的路徑寫出每題每個 lane 的 prompt 與 manifest，不需要 key，不送請求
- [ ] REQ-02：`parse`、`merge`、`replay`、`score` 使用現有的 Go 函式；正式程式只有 P1 到 P6
- [ ] REQ-03：移植圖只有編排；lane 失敗是資料；依賴的 LangGraph 行為都有測試
- [ ] REQ-04：三個 provider 的請求設定與取文字規則與 Go 相同；key 不外洩；不上傳追蹤
- [ ] REQ-05：執行設定與 Go 的品質 eval 相同；送出前印出請求數上限
- [ ] REQ-06：被中斷只補缺的 lane；未完成與逾時從頭重送；缺的結果行從 checkpoint 補寫
- [ ] REQ-07：延伸圖有 `high` 就停，由人在另一個行程確認；全部 finding 保留
- [ ] REQ-08：結果行與 Go 同格式；每次呼叫的用量另存一個檔，失敗另列
- [ ] REQ-09：兩份報告由同一支 Go 計分產生；五個面向的比較由使用者寫
- [ ] 自動測試不連真實的 API；手動 scenario 恰好兩個

## Rejected options

- **在 Python 重寫解析、合併與計分，再用對照向量證明相同。** 要維護第二份規則，還要一套證明兩份相同的機制，工作量大部分不在編排上。改由輔助程式直接呼叫 Go 函式。
- **在 `mrinspect` 加 `-dump-prompts` 旗標。** 正式的指令會多一個只有這個練習用的旗標，還要改設定載入與旗標解析。
- **用模型確認 `high` finding 的節點。** 多一種模型回覆要驗證，而且確認的也是模型。改由人直接確認。
- **用聊天模型的包裝套件呼叫 provider。** 它會自己決定請求欄位與取文字的方式，請求就不能保證與 Go 相同。
- **由程式產生比較報告。** 每題 3 次的分數撐不起自動的結論，而五個面向的差異正是要親手寫的部分。
- **讓輔助程式建立真的 provider，連假的傳輸層來驗證取文字的規則。** 執行檔就有了送出請求的能力。改在 Go 測試裡驗證（S-04）。
- **未完成的一次只補送失敗的 lane。** Go 版整次重送；只補失敗的 lane 會讓移植圖比較容易完成。
- **照正式審查的預設值跑（多次嘗試、4 個 lane 並行）。** Go 的品質 eval 是 1 次嘗試、一次一個 lane，條件不同就不能比較。

## Adjudications

第一輪（三個 lens，審查前一版草稿，以下是前一版的 REQ 編號）：

- REQ-01（`-dump-prompts` 旗標）：REFUTED → 修訂。改成輔助程式的 `dump`，見新的 REQ-01。
- REQ-02（對照向量）：REFUTED → 修訂。刪除，改成直接呼叫 Go 函式，見新的 REQ-02。
- REQ-03（移植圖）：REFUTED → 修訂。Python 只留編排；三個 provider 都做，見新的 REQ-03、REQ-04。
- REQ-04（執行設定）：REFUTED → 修訂。固定一次一個 lane，`--attempts` 上限 3，送出前印出請求數上限，見新的 REQ-05。
- REQ-05（checkpoint）：REFUTED → 修訂。`thread_id` 涵蓋每個 prompt 與設定；分開逾時與中斷；補寫缺的結果行，見新的 REQ-06。
- REQ-06（延伸圖）：REFUTED → 修訂。拿掉模型確認，改成有 `high` 就停下來由人選，見新的 REQ-07。
- REQ-07（結果檔與用量檔）：REFUTED → 修訂。finding 的轉換改由 Go 做；寫明哪些行算進總計，見新的 REQ-08。
- REQ-08（Python 計分）：REFUTED → 修訂。刪除，改用 `score`，見新的 REQ-02。
- REQ-09（比較報告）：REFUTED → 修訂。刪除，改由使用者寫，見新的 REQ-09。
