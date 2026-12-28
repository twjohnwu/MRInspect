---
language: zh-TW
---

# graph-orchestration-port：後端設計

實作 `REQ-01` 到 `REQ-09`。沒有對外 API（`api.yml` 不適用），沒有資料表（Table schema 不適用），沒有前端（`design-fe.md` 不適用）。行為以 `spec.md` 為準；這份文件只寫「放在哪裡、怎麼接」。

| 節 | 對應 |
|---|---|
| 正式程式的修改 | `REQ-01`、`REQ-02` |
| Go 輔助程式、輔助程式的 JSON 介面 | `REQ-01`、`REQ-02` |
| Python 套件 | `REQ-03` 到 `REQ-08` |
| 圖的設計、兩張圖、一次執行的順序 | `REQ-03`、`REQ-06`、`REQ-07` |
| 圖外的執行迴圈 | `REQ-05`、`REQ-06`、`REQ-08` |
| provider 轉接函式 | `REQ-04` |
| spec 沒有決定的事 | `REQ-03`、`REQ-04`、`REQ-07` |
| 比較筆記 | `REQ-09` |

## 正式程式的修改

只做搬移、匯出，以及 P5 一個組合既有函式的新函式。呼叫端的行為不變。

| 編號 | 來源 | 目的地 |
|---|---|---|
| P1 | `cmd/mrinspect/evalquality.go:225-234` 的 `qualitySettings`、`:30-32` 的 `promptBudgetFactorEnv` | 新檔 `internal/qualityeval/settings.go`：`SettingsFromConfig(cfg config.Config) InputSettings`、常數 `PromptBudgetFactorEnv`。改呼叫端 `cmd/mrinspect/evalquality.go:97` 與測試 `cmd/mrinspect/evalquality_test.go:42,404` |
| P2 | `cmd/mrinspect/evalquality.go:238-249` 的 `qualityHeader` | 同一個新檔：`ReportHeader(provider, model string, s InputSettings) []HeaderLine`。改呼叫端 `cmd/mrinspect/evalquality.go:125` |
| P3 | `internal/qualityeval/run.go:108-115` | 同一個檔：`CaseInputs(cases []Case, s InputSettings, projectsDir string) ([]string, error)`，回傳值與 `cases` 同順序。`Run` 改為呼叫它 |
| P4 | `internal/mcpserver/items.go:42` 的 `toItems` | 原地改名 `ToItems`。改呼叫端 `internal/mcpserver/review.go:201`、`internal/mcpserver/findings.go:182` 與測試 `internal/mcpserver/items_test.go:46` |
| P5 | 組合 `reviewer.BlockFindings`（`internal/reviewer/findings_block.go:48`）、P4、`toolItem.finding` 與 `cutPath`（`internal/qualityeval/review.go:208-222`） | `internal/qualityeval/review.go` 新增 `StateFindings(merged []lane.MergedFinding) []Finding`。沒有內容時回傳空的 slice，不是 `nil` |
| P6 | `internal/ai/openai.go:49` 的 `60 * time.Second` | 同一個檔的常數 `OpenAIHTTPTimeout`，原本的位置改用它 |

## Go 輔助程式

`experiments/graph-port/gohelper/`，一個 `package main`。只引用 `internal/`，不改它。

| 檔案 | 責任 |
|---|---|
| `main.go` | 換掉 `AI_PROVIDER_KEY`、分派子指令、決定 exit code |
| `setup.go` | `-cases` 與 `-diffs` 選項、載入設定與題庫、建立寫到 stderr 的 logger、並把它設成 `slog` 的預設 logger |
| `fakeprovider.go` | 兩個假 provider：記下 prompt 後回傳錯誤（`dump`）、依序回放檔案內容（`replay`） |
| `dump.go` | `REQ-01`：收集 prompt、檢查、寫暫存目錄再改名 |
| `manifest.go` | manifest 的型別與 `settings` 的計算 |
| `parse.go`、`merge.go` | 從 stdin 讀、寫到 stdout 的兩個子指令 |
| `replay.go`、`score.go` | 用 `qualityeval.Run` 的兩個子指令 |
| `main_test.go` | `TestMain` 建置一次執行檔；計數用的本機 proxy；共用的測試目錄 |

- **換掉 key 在第一行做。** `main` 先 `os.Setenv("AI_PROVIDER_KEY", <固定的假值>)`，才碰其他東西。
- **`dump` 與 `replay` 的 lane 對應** 用同一個函式：第 n 個請求屬於第 n 個啟用的 lane（`REQ-01`）。請求數不符時兩個子指令都失敗。
- **`dump` 的檔案略過檢查** 讀 `ReviewOutcome.Reason`。假 provider 讓每個 lane 都失敗，但 `multi` 全部 lane 失敗時仍會產生審查文字與頁尾（`internal/reviewer/multilane.go:73-101`），所以頁尾的標記讀得到。
- **時限的設定值。** 預設值的規則見 `internal/ai/retry.go:113-116`。不改正式程式時，輔助程式無法從這段程式取得算好的值：沒有匯出的符號會回傳它（經 `ai.WithRetry` 只能從 context 的期限反推，不精確）。所以 `manifest.go` 保留一份同樣的換算，再套用 `REQ-04` 的規則，註解寫明兩處：`internal/ai/retry.go` 與 `gohelper/manifest.go`。
- **`replay` 留下未完成的 findings。** 傳給 `qualityeval.Run` 的審查函式把 `ReviewOutcome` 存進閉包變數，再原樣回傳。
- **`score` 的審查函式** 永遠回傳 `Complete: false`，不回傳錯誤，因為錯誤會讓 `Run` 停下來並回報失敗。`Run` 把不存在的狀態檔當成空的，所以 `score` 自己先檢查檔案存在。

### 輔助程式的 JSON 介面

形狀以 spec 的 `REQ-01`、`REQ-02` 為準，這裡只補 spec 沒寫的部分。

| 子指令 | stdin | stdout | 補充 |
|---|---|---|---|
| `parse` | 見 `REQ-02` | 見 `REQ-02` | `findings` 的元素是 `lane.Finding` 的 JSON（`internal/lane/parse.go`），沒有 finding 時是 `[]`。Python 原樣保存，再原樣交給 `merge` |
| `merge` | 見 `REQ-02` | 見 `REQ-02` | `results[].findings` 就是 `parse` 的輸出。`merged` 與 `findings` 筆數相同、順序相同；沒有內容時都是 `[]`。`results` 可以是空陣列。`results` 的 `lane` 不在 `lane_order` 時算輸入不合格式 |
| `replay` | 不讀 | 見 `REQ-02` | `line` 是狀態檔那一行的原始 JSON 物件，不重新編碼欄位 |
| `score` | 不讀 | 空的 | 寫出的報告路徑印在 stderr |

exit code：0 成功；2 是用法錯誤或 stdin 不合格式；其他失敗是 1。

`manifest.json` 的欄位：`format`、`generated_at`、`prompt_date`、`provider`、`model`、`lane_order`、`enabled_lanes`、`settings`（`max_output_tokens`、`temperature`、`timeout_ms`、`store`）、`cases[]`（`id`、`input`、`prompts[]`）、`cases[].prompts[]`（`lane`、`model`、`file`、`sha256`）。每一欄的意思見 spec 的 `REQ-01`。`prompts[]` 依 `enabled_lanes` 的順序。

## Python 套件

`experiments/graph-port/`：

| 檔案 | 責任 | 對應 |
|---|---|---|
| `pyproject.toml` | 固定的直接依賴、pytest 設定（`pythonpath = ["."]`、`asyncio_mode = "auto"`）。`graph_port` 不安裝，直接從目前目錄執行；`[tool.setuptools]` 寫 `packages = []`，`pip-compile` 讀這個檔時才不會去猜要打包哪些目錄 | `REQ-03` |
| `requirements.lock` | 全部依賴的版本與 sha256 | `REQ-03` |
| `.gitignore` | `runs/`、`.venv/`、`__pycache__/`、`.pytest_cache/` | `REQ-03` |
| `NOTES.md` | 使用者寫的比較 | `REQ-09` |
| `graph_port/__init__.py` | 空的，不引用任何東西 | `REQ-04` |
| `graph_port/__main__.py` | 只引用標準庫與 `environment.py`；先清環境變數，才引用 `cli.py` | `REQ-04` |
| `graph_port/environment.py` | 取出 key、刪掉 `REQ-04` 列的變數、關掉追蹤 | `REQ-04` |
| `graph_port/cli.py` | `run` 與 `resume` 的選項、檢查、exit code | `REQ-05`、`REQ-07` |
| `graph_port/manifest.py` | 讀 manifest、檢查 `format`、讀 prompt 檔並核對 `sha256` | `REQ-03` |
| `graph_port/helper.py` | 用子行程呼叫 `gohelper parse` 與 `merge` | `REQ-03` |
| `graph_port/providers.py` | 登錄表、三個轉接函式、base URL 檢查、錯誤轉換 | `REQ-04` |
| `graph_port/clock.py` | 單調時鐘、測試時鐘、請求間隔 | `REQ-05` |
| `graph_port/graph.py` | state、lane 節點、合併節點、移植圖 | `REQ-03` |
| `graph_port/extended.py` | 條件分支、中斷節點、延伸圖、印給人看的清單 | `REQ-07` |
| `graph_port/checkpoints.py` | 開檔、`thread_id`、四種狀態的判斷、刪除 | `REQ-06` |
| `graph_port/runner.py` | 圖外的迴圈：決策表、停止規則、審查時限 | `REQ-05`、`REQ-06` |
| `graph_port/results.py` | 附加與讀取 JSON 行、結果行的鍵、延伸圖的行 | `REQ-08` |
| `graph_port/usage.py` | 用量行與總計 | `REQ-08` |
| `tests/conftest.py` | 建置 `gohelper`、假伺服器、測試題庫、執行子行程 | 全部 |
| `tests/fixtures/provider-replies/` | 三個 provider 的回應與預期結果，Go 與 Python 共用 | `REQ-04` |

`manifest.py` 拒絕離開 prompt 目錄的 `file` 路徑。`helper.py` 以 `asyncio.create_subprocess_exec` 非同步啟動輔助程式（阻塞的呼叫會讓審查時限停擺）。每次呼叫有 30 秒的上限；超過、exit code 不是 0 或 stdout 不是 JSON 時丟出 `HelperError`。

## 圖的設計

### state

```python
class LaneResult(TypedDict):
    ok: bool
    kind: str | None        # "generate" 或 "parse"；ok 時是 None
    findings: list[dict]    # gohelper parse 的輸出；失敗時是 []

class ReviewState(TypedDict, total=False):
    case: str
    run: int
    provider: str
    model: str
    input: str
    lane_results: Annotated[dict[str, LaneResult], merge_by_lane]
    merged: list[dict]      # gohelper merge 的 merged
    findings: list[dict]    # gohelper merge 的 findings

class ExtendedState(ReviewState, total=False):
    confirmed: list[int]    # 人確認的 id
```

- **只有 `lane_results` 有 reducer。** 同一步裡有多個 lane 節點寫同一個鍵，沒有 reducer 時 LangGraph 會拒絕。`merge_by_lane` 以 lane id 為鍵合併兩個 dict。其他鍵只有一個寫入者，用預設的覆寫。
- **reducer 會留住舊值。** 對已結束的 `thread_id` 重新給輸入，舊的 lane 結果還在。所以要從頭執行時，一定先刪掉那個 `thread_id`（`REQ-06`）。
- **不進 state 的東西** 由建圖的函式以閉包帶入，放在一個 `Deps` 物件：manifest、轉接函式（它握有 key）、間隔器、lane 的鎖、時鐘、`gohelper` 路徑、用量檔。LangGraph 會把 `config` 的 `configurable` 與 `metadata` 裡的簡單值複製進 checkpoint（`langgraph/checkpoint/base/__init__.py:812-830`），所以 `configurable` 只放 `thread_id`。

### 節點與邊

| 節點 | 做的事 | 寫入 |
|---|---|---|
| `lane` | 取得鎖；讀 prompt 並核對 `sha256`；每次嘗試依序是等間隔、請求、`gohelper parse`、寫一行用量 | `lane_results` 裡自己的一筆 |
| `merge` | 把成功的 lane 交給 `gohelper merge`，寫一行用量。沒有成功的 lane 也呼叫 | `merged`、`findings` |
| `confirm`（只有延伸圖） | 只呼叫 `interrupt()`，回來後寫下人選的 `id` | `confirmed` |

- **分派。** 從 `START` 出發的條件邊依 `enabled_lanes` 的順序，回傳一串 `Send("lane", {"case": …, "run": …, "lane": …})`。用 `Send` 啟動的節點收到的是 payload，不是整個 state，所以題與次要一起帶。payload 會進 checkpoint，只放這三個值；prompt 檔、`sha256` 與模型由節點拿題與 lane 去 manifest 查，用量行的 `thread_id` 從節點的 `config` 讀。
- **移植圖。** `START` → `lane`（各一次）→ `merge` → `END`。
- **延伸圖。** `merge` 之後是條件邊：有 lane 失敗，或 `merged` 沒有 `high`，就到 `END`；否則到 `confirm`，再到 `END`。
- **執行設定。** `{"configurable": {"thread_id": …}}`，`durability="async"` 明寫出來。
- **一次一個 lane 用 `asyncio.Lock`，不設 `max_concurrency`。** 三個 lane 節點會同時啟動，每個節點先取得 `Deps` 裡的同一個鎖，才等間隔與送請求。
  - 理由：`max_concurrency` 的號誌也管背景寫入（`langgraph/pregel/_executor.py:160-162`，`langgraph/pregel/_loop.py:559` 的寫入走同一個 `submit`）。號誌先到先得，所以第一個 lane 的結果要排在第二、第三個 lane 之後才寫進 checkpoint。第三個 lane 途中被強制結束時，前兩個的結果都會遺失，S-08 就不成立。這是從原始碼推論的，沒有執行過。
  - 有節點要丟出例外時，先在 `Deps` 設停止旗標才放開鎖；其他節點拿到鎖後先看旗標，有設就不送請求，並丟出與第一個例外同一類的例外（固定文字），不回傳結果。所以它不會被 checkpoint 記成完成，續跑時不會被略過。
- **重試在 lane 節點裡用迴圈做**，不用 LangGraph 的 `RetryPolicy`。lane 失敗是資料，不是例外；每次嘗試也要各有一行用量。
- **節點丟出的例外只用固定的文字。** LangGraph 會把例外存進 checkpoint（`langgraph/pregel/_runner.py:609-616`）。會離開節點的只有 `HelperError`、`PromptError`（`sha256` 不符或讀不到檔）與 `UsageWriteError`，訊息不含輔助程式的 stderr、模型的文字或 prompt。三者都讓整個指令停止，checkpoint 留著，修好後可以續跑。

### `thread_id` 的摘要

對下列物件做 `json.dumps(…, sort_keys=True, separators=(",", ":"))`，再取 SHA-256 的前 16 個十六進位字元：`provider`、`model`、`input`、`prompts`（依序的 `[lane, sha256]`）、`settings`、`attempts`、`graph`、`graph_version`。題與次已經在 `thread_id` 的前段。程式不拆解 `thread_id` 字串；`resume` 需要的題與次從 state 讀。

### checkpointer

一個行程開一個 `AsyncSqliteSaver`，由 `cli.py` 開檔、呼叫 `setup()`、結束時關閉，兩張圖共用同一個檔。開檔或 `setup()` 失敗就在送出請求前結束。

`checkpoints.py` 用 `aget_state` 的結果判斷狀態：

| `created_at` | `interrupts` | `next` | 判斷 |
|---|---|---|---|
| `None` | — | — | 沒有 checkpoint |
| 有值 | 不是空的 | — | 停在中斷點 |
| 有值 | 空的 | 不是空的 | 跑到一半 |
| 有值 | 空的 | 空的 | 值裡有 `findings` 才是已結束，否則是跑到一半（見下） |

實測（2026-12-28）：`next` 是空的不代表已結束。只有輸入的 checkpoint 與它的待處理寫入、或 lane 的寫入都在但合併還沒跑時，`next` 也是空的。所以「已結束」另外要求狀態的值裡有 `findings`；沒有就算「跑到一半」，用 `ainvoke(None)` 接著跑，兩種情況都量過會正確跑完。「已結束」在程式裡再分成每個 lane 都成功與有 lane 失敗兩種，決策表才只需要兩個輸入。延伸圖另有一種情況（實測 2026-12-28）：合併的寫入已落地、下一個 checkpoint 還沒寫就被強制結束時，`next` 是空的而且值裡已有 `findings`；這時若有 `high` 的 finding 而還沒有確認的結果，一樣算「跑到一半」，用 `ainvoke(None)` 會走到中斷點，不會沒問過人就把 `high` 存成 `unconfirmed`。

## 圖外的執行迴圈

`runner.py` 用一般的 Python 迴圈，一次處理一個（題、第幾次），順序照 `REQ-05`。

| 東西 | 位置 | 理由 |
|---|---|---|
| 間隔器物件 | 圖外建立，整個行程一個 | 間隔跨 lane 也跨題，一張圖只看得到一次審查 |
| 等待間隔 | lane 節點內，請求的前一刻 | 等待不能算進單次時限與 `duration_ms`，重試也要等 |
| 單次時限 | 轉接函式內 | 只包住請求本身 |
| 一次審查的時限 | 圖外，`asyncio.timeout` 包住 `ainvoke` | 它涵蓋三個 lane 與中間的等待，不屬於任何一個節點 |
| 連續 3 次未完成就停、寫不進就停 | 圖外 | 跨審查的狀態，而且沿用存檔時根本不進圖 |
| 決策表、寫結果行、刪 checkpoint | 圖外 | 寫結果行失敗時 checkpoint 必須還在，下次才能補寫 |

- **刪 checkpoint 的時機。** 逾時或有 lane 失敗時，等 `ainvoke` 完全返回之後才呼叫 `adelete_thread`，避免背景寫入在刪除之後才落地。實測（2026-12-28）：`ainvoke` 正常返回時（含有 lane 失敗），背景寫入已經做完；審查逾時的時候不保證。所以逾時時先等這次 `ainvoke` 期間建立的每個 task 都結束，再呼叫 `adelete_thread`；這段等待不算在審查時限裡。
- **`NodeTimeoutError`。** 這個設計不用 LangGraph 的節點逾時，所以不會收到它。spec 的試驗仍要做，它記錄的是「只攔 `TimeoutError` 不夠」這件事，供日後改用節點逾時的人參考。
- **不預先檢查結果檔能不能寫。** spec 的 S-09 要求先送完一次審查才發現寫不進去。
- **`origin`。** 這個行程為這一次送過至少一個請求就是 `sent`；沒送過而由 checkpoint 得到結果是 `checkpoint`。只有 `sent` 會改變連續未完成的計數；例外是停在中斷點的審查：它是 `complete`，但即使是 `sent`，連續未完成的計數也不加一、不歸零（spec：停在中斷點不進這個計數）。
- **逾時的那一次。** `failed_lanes` 與 `findings` 都是 `[]`，原因寫到 stderr。Go 版逾時的時候也沒有 findings（`internal/mcpserver/review.go:80-84`）。
- **stdout 的編碼。** `json.dumps` 的 ASCII 跳脫不處理 DEL（0x7F），所以輸出前再把它換成 `\u007f`。這是為了 S-10 的「沒有控制字元」。
- **寫不進用量檔** 時也停止，因為之後的總計會是錯的。

### 兩張圖

```mermaid
flowchart TB
  subgraph port[移植圖]
    PS([START]) -->|Send 每個啟用的 lane| PL[lane]
    PL --> PM[merge]
    PM --> PE([END])
  end
  subgraph ext[延伸圖]
    XS([START]) -->|Send 每個啟用的 lane| XL[lane]
    XL --> XM[merge]
    XM -->|有 lane 失敗 或沒有 high| XE([END])
    XM -->|有 high| XC[confirm 中斷等人]
    XC -->|resume| XE
  end
```

### 一次執行：第三個 lane 途中被中斷，再續跑

```mermaid
sequenceDiagram
  participant R as runner
  participant G as 移植圖
  participant H as gohelper
  participant P as AI provider
  participant C as checkpoints.sqlite
  participant F as graph.jsonl
  R->>F: 有沒有結果行
  F-->>R: 沒有
  R->>C: aget_state
  C-->>R: 沒有 checkpoint
  R->>G: ainvoke 初始 state
  loop 第一個與第二個 lane
    G->>G: 核對 sha256 並等間隔
    G->>P: 請求
    P-->>G: 回應
    G->>H: parse
    H-->>G: ok 與 findings
    G->>C: 背景寫入 lane 結果
  end
  G->>P: 第三個 lane 的請求
  Note over R,G: 行程被強制結束
  Note over R,G: 使用者以同一個指令再執行
  R->>F: 有沒有結果行
  F-->>R: 沒有
  R->>C: aget_state
  C-->>R: 跑到一半
  R->>G: ainvoke None
  G->>P: 只送第三個 lane
  P-->>G: 回應
  G->>H: parse
  H-->>G: ok 與 findings
  G->>H: merge 三個 lane
  H-->>G: merged 與 findings
  G->>C: 寫入結束的 state
  R->>F: 附加一行並 fsync
```

## provider 轉接函式

三個轉接函式的介面相同：收 prompt、模型與 `settings`，回傳文字與用量，或丟出 `ProviderError`。登錄表是一個 dict，加一個 provider 只要加一筆，另外要在輔助程式的 `manifest.go` 加上那個 provider 的 `settings`。

| 名稱 | SDK 與呼叫 | 請求設定 | 取文字（原始回應的欄位） | 用量欄位 | base URL 的預設值 |
|---|---|---|---|---|---|
| `openai` | `openai`，`AsyncOpenAI(max_retries=0)`，`responses.with_raw_response.create` | `model`、`input`、`max_output_tokens`、`store=False` | `output[]` 中 `type` 是 `message`、空字串或沒有的項目，串接 `content[].text` | `usage.input_tokens`、`usage.output_tokens` | `https://api.openai.com/v1` |
| `anthropic` | `anthropic`，`AsyncAnthropic(max_retries=0)`，`messages.with_raw_response.create` | `model`、`max_tokens`、一則 `user` 訊息 | 只看 `content[0]` | `usage.input_tokens`、`usage.output_tokens` | `https://api.anthropic.com` |
| `gemini` | `google-genai`，`Client(vertexai=False)`，`aio.models.generate_content`，`HttpRetryOptions(attempts=1)`，`HttpOptions(api_version="v1beta")`，`should_return_http_response=True` | `model`、`contents`、`max_output_tokens`、`temperature` | `candidates[0].content.parts[]`，略過 `thought` 為真的，串接 `text` | `usageMetadata` 的 `promptTokenCount`；輸出是 `candidatesTokenCount` 加 `thoughtsTokenCount` | `https://generativelanguage.googleapis.com` |

- **`--base-url`** 換掉上表最後一欄。`openai` 的值要包含 `/v1`。檢查只接受 `https`；主機是 `127.0.0.1`、`::1` 或 `localhost` 時也接受 `http`。
- **單次時限。** 用 `asyncio.timeout(settings.timeout_ms / 1000)` 包住整個呼叫，因為 HTTP client 的時限可能是分段計算的，Go 的是整個請求的總時間。同時把同一個值交給 SDK：前兩者以秒，`google-genai` 以毫秒。
- **環境的 proxy 設定照用**，與 Go 相同。`REQ-04` 只要求刪掉列出的前綴。
- **已知的極端差異，不處理。** `openai` 與 `gemini` 要串接多段文字。前一段以單獨的高位 surrogate 結尾、下一段以單獨的低位 surrogate 開頭時，串接後會變成一個合法字元，Go 則是兩個 U+FFFD。

| 發生的事 | 結果 |
|---|---|
| HTTP 狀態被 Go 的 provider 視為失敗（實測 2026-12-28，與 Go 逐一對照：`openai` 不是 200；`anthropic` 400 以上；`gemini` 不是 2xx）、連線錯誤、SDK 的任何例外 | `ProviderError`，lane 失敗種類 `generate` |
| 超過單次時限 | 同上 |
| 回應不是 JSON、欄位型別不對、取不到文字 | 同上 |
| `anthropic` 的第一個區塊是 `text` 但是空字串 | 不是錯誤，空字串交給 `parse`，種類 `parse` |
| 審查時限到，`asyncio` 取消了呼叫 | 不轉換，讓取消往外傳 |

訊息的處理順序：換掉 key、取第一行、去掉控制字元、截到 200 位元組且不切斷字元。用 `raise ProviderError(…) from None` 丟出，原本的例外不附在後面。先換 key 再截斷，才不會留下半截的 key。印到 stderr 的只有一處：lane 節點攔到 `ProviderError` 時原樣印出訊息，每次失敗的呼叫印一次；轉接函式與 `runner.py` 不再印。

## spec 沒有決定的事

1. **停在中斷點時的 stdout。** 仍是一行 JSON，保留 spec 的六個欄位，再加一個 `waiting`：`{"thread_id": …, "high": [{"id", "file", "line", "title", "rationale", "truncated"}]}`。`complete` 是 `true`，`failed_lanes` 是 `[]`。
   - 理由：Domain Language 把「完成」定義成每個啟用的 lane 都成功，停在中斷點時正是如此；`REQ-05` 也把它與「未完成」分開，給 exit code 3。讀的人用 `waiting` 有沒有出現來分辨「還沒存檔」。沒有停在中斷點的行沒有這個欄位。
   - `truncated` 是被截到 500 字元的欄位名稱清單，所以標記不佔用字元數。第一次的 `origin` 是 `sent`，重印時是 `checkpoint`；`waiting` 兩次相同。
   - exit code 依序判斷：寫不進結果行或用量檔、或有未完成的是 1；有 `waiting` 的是 3；否則 0。
2. **`resume` 不需要 key。** 它建立延伸圖時不建立轉接函式，也不讀 manifest、不呼叫 `gohelper`；`extended.jsonl` 需要的欄位都在 state 裡。測試放在 `test_human_confirms_high_findings` 裡：四次 `resume` 的子行程環境都沒有 `AI_PROVIDER_KEY`，`HTTPS_PROXY` 與 `HTTP_PROXY` 指向計數伺服器，連線數必須是 0。
3. **`resume` 的檢查順序。** 先用 `aget_state` 確認停在中斷點，再比對 `--confirm` 的 `id`，都通過才送 `Command`。圖跑完但寫不進 `extended.jsonl` 時 exit code 非 0；之後用 `run` 補寫，見決策表「已結束，每個 lane 都成功」。
4. **`Command(resume=…)` 的值** 是 `{"confirmed": [<id>, …]}`，不是裸的陣列。空的 `--confirm` 會變成空陣列，而空值可能被當成沒有給值。
5. **圖的版本改了之後的舊中斷點。** `resume` 不檢查版本。改了節點或 state 之後，要重新執行 `run` 取得新的 `thread_id`。
6. **一律從原始回應取文字與用量。** spec 只要求 SDK 解不開時改用原始回應。`gemini` 若先用 SDK 的物件、失敗後再換，就要再送一次請求，違反「一次呼叫一個請求」。三個都走同一條路，取文字的規則也只有一份。代價是 `gemini` 的用量欄位是 camelCase；試驗要同時確認 SDK 的型別欄位與這些名稱對應。
7. **Python 依賴。** 直接依賴只有 spec 列出的 7 個。產生與檢查 `requirements.lock` 的步驟見下一節。
8. **測試用的假伺服器。** 標準庫的 `ThreadingHTTPServer`，綁 `127.0.0.1` 的隨機埠，在測試行程的執行緒裡跑，由 `conftest.py` 的 fixture 開關。它用請求裡的 prompt 比對 prompt 檔，得知是哪一題哪個 lane；記下每個請求的時間、內容、同時進行的數量；依測試給的腳本回應：正常、HTTP 500、直接關閉連線、不回應。「不回應」等在一個事件上，fixture 結束時放開。測試用到 `--test-clock` 時，它在收到請求的當下讀時鐘檔，記成那個請求的開始時間；腳本可以要求回應前先把檔案裡的秒數加上指定的值，用來模擬耗時。
9. **`gohelper` 每個測試階段只建置一次。** `conftest.py` 的 session fixture 在 repo 根目錄執行 `go build -o <暫存目錄>/gohelper ./experiments/graph-port/gohelper`，測試用 `--helper` 指過去，不使用也不覆蓋 `bin/gohelper`。Go 測試在 `TestMain` 做同樣的事。Go 測試要連假伺服器的真實 provider，用已匯出的 `ai.NewOpenAIProvider`、`ai.NewAnthropicProvider`、`ai.NewGeminiProvider` 加上各自的 `With…BaseURL` 選項，不需要再改正式程式。`WithOpenAIBaseURL` 收的是完整的端點網址（`internal/ai/openai.go:16,364`），和 Python 的 `--base-url` 不同。
10. **測試怎麼執行程式。** 除了試驗與轉接函式的取文字測試，都用子行程執行 `python -m graph_port`。這樣才測得到環境變數的清理、強制結束與「另一個行程」。子行程的環境從空的開始，只放需要的變數。

### 依賴的固定與來源檢查

依賴在安裝時就可能執行程式碼，所以順序是先看、再裝：

1. 在 `experiments/graph-port/` 之外建一個拋棄式的虛擬環境，只裝 `pip-tools`。這個環境不放任何 key。
2. 在 `experiments/graph-port/` 執行 `pip-compile --generate-hashes --extra test --pip-args "--only-binary :all:" --output-file requirements.lock pyproject.toml`。`pytest` 與 `pytest-asyncio` 放在 `test` 這組選用依賴。
3. 逐一看 `requirements.lock` 的間接依賴。不認得的，在 PyPI 頁面核對三件事：來源 repo 的擁有者、發佈證明（attestation）裡的 repo 與頁面寫的相同、是哪個套件需要它。任何一項對不上就停下來回報，不安裝。
4. `pip install --require-hashes --only-binary :all: -r requirements.lock`，再 `pip check`。

2026-12-25 從 PyPI 與 GitHub 讀到的；2026-12-27 產生 lock 檔後，依它的 `# via` 與 PyPI 更新：

| 套件 | 誰需要 | 讀到的事 |
|---|---|---|
| `meteorjson` | `langgraph-checkpoint-sqlite` 3.2.0、`langgraph-sdk`、`langsmith` | 3.13.0。來源是 `trailofbits/meteorjson`，發佈證明的 repo 相同。repo 建立於 2026-09-30，PyPI 上只有 3.13.0 一個版本，很新。引用它的有 `langgraph/store/sqlite/`、`langsmith/_internal/_orjson.py` 與 `langgraph-sdk`（8 個檔案）。這個設計用的 `langgraph/checkpoint/sqlite/aio.py` 沒有引用，但它的程式仍可能在這個設計走到的路徑上載入 |
| `httpx2`、`httpcore2` | `httpx2`：`openai`、`anthropic`、`google-genai`、`langsmith`；`httpcore2`：`httpx2` | 兩者都是 2.18.2，來源都是 `pydantic/httpx2`，發佈證明的 repo 相同 |
| `langchain-protocol` | `langchain-core`（宣告 `langchain-protocol>=0.0.22`）、`langgraph-sdk` | 0.0.22。PyPI 擁有者帳號是 `langchain`，與 `langchain-core`、`langgraph` 相同。頁面寫的 repo 是 `langchain-ai/agent-protocol`，其中 `streaming/py/pyproject.toml` 宣告的名稱與版本相符。沒有發佈證明，無法比對 repo。wheel 裡只有 `__init__.py`、`protocol.py`、`py.typed` |
| `sqlite-vec` | `langgraph-checkpoint-sqlite` | 0.1.9。PyPI 頁面沒有寫來源 repo（佔位網址），找到的上游是 `asg017/sqlite-vec`。沒有發佈證明 |

2026-12-27：使用者依上表的其他證據，接受安裝沒有發佈證明的 `langchain-protocol` 0.0.22 與 `sqlite-vec` 0.1.9。lock 檔有 58 個固定版本（直接 7、間接 51），在 Python 3.15 上都有 binary wheel，wheel 裡都沒有 `.pth` 檔；第 4 步的兩個指令都是 exit code 0。

58 個之中有 25 個在 PyPI 上沒有發佈證明：上面接受的 2 個，以及下列 23 個常見套件。第 3 步只要求核對不認得的依賴，這 23 個沒有逐一核對，也沒有個別的接受紀錄；使用者決定安裝前，已被告知許多常見套件同樣沒有發佈證明。

`annotated-types`、`anthropic`、`cffi`、`distro`、`h11`、`httpcore`、`httpx`、`langchain-core`、`langgraph`、`langgraph-checkpoint`、`langgraph-checkpoint-sqlite`、`langgraph-prebuilt`、`langgraph-sdk`、`opentelemetry-api`、`pyasn1`、`pyasn1-modules`、`pycparser`、`pydantic-core`、`pygments`、`pyyaml`、`requests-toolbelt`、`sniffio`、`zstandard`。

沒有確認到的事：發佈證明的簽章沒有驗證，只讀了 PyPI 回報的 publisher 欄位；每個套件只查了一個 wheel。

lock 檔依產生它的 Python 版本與作業系統解析。換平台後安裝失敗時，重新產生並重做第 3 步。

## 未執行、需在實作機確認

以下在設計時都只讀過套件原始碼或是推論，**當時沒有執行過**；實作時量過的列，在該列寫明「實測」與日期。前 7 列是 spec 的 S-03 表格；不符時停下來回報。後面各列是這個設計另外依賴的；標「試驗」的各加一個測試：`configurable`、`should_return_http_response`、`google-genai` 時限與路徑這三列放在 `tests/test_providers.py`，其餘放在 `tests/test_probe.py`。不符時先回報，再決定改法。

| 依賴的行為 | 由什麼確認 |
|---|---|
| lane 完成後行程被強制結束，結果還在；以 `None` 再呼叫只跑缺的 lane | S-03 第 1 列、S-08 |
| `aget_state` 加上值裡有沒有 `findings` 能分辨四種狀態（光看 `next` 不夠，見「checkpointer」）；對已結束的 `thread_id` 以 `None` 呼叫不執行節點 | S-03 第 2 列、S-09 |
| `adelete_thread` 刪掉全部 checkpoint | S-03 第 3 列、S-09 |
| 續跑時 `interrupt()` 的節點從頭執行 | S-03 第 4 列、S-10 |
| 節點逾時是 `NodeTimeoutError`，不是 `TimeoutError` 的子類別 | S-03 第 5 列 |
| `max_concurrency` 是 1 時依 `Send` 的順序一次一個。設計沒有用它，試驗仍要做 | S-03 第 6 列 |
| 三個 SDK 的用量欄位名稱 | S-03 第 7 列、S-11 |
| 外層的 `asyncio.timeout` 取消 `ainvoke` 時，它**不一定**等背景寫入做完才返回：取消若落在 LangGraph 結束時的等待（`langgraph/pregel/_executor.py:189-214` 的 `asyncio.wait(tasks)`），被取消的只有那個等待，寫入的 task 還在跑，可能在 `adelete_thread` 之後落地（實測 2026-12-28）。原本的寫法（等它做完才返回）實測不成立，做法見「圖外的執行迴圈」 | `tests/test_checkpoint_race.py` |
| 不設 `max_concurrency`、節點內用同一個 `asyncio.Lock` 時，依 `Send` 的順序一次一個，而且前一個 lane 的結果在下一個 lane 執行中就已寫進檔案 | 試驗、S-07、S-08 |
| 用 `Send` 啟動的節點只收到 payload，而且讀得到 `config` 的 `thread_id` | 試驗、S-05 |
| 節點丟出例外後，已完成的 lane 仍在 checkpoint，以 `None` 可以續跑 | 試驗 |
| 在另一個行程以 `Command(resume=…)` 接續；值裡的陣列是空的也算有給值 | 試驗、S-10 |
| `configurable` 只有 `thread_id` 時，checkpoint 沒有其他設定值 | 試驗：以閉包帶入測試 key 的小圖，checkpoint 的內容裡找不到那個 key；對照組把另一個標記字串放進 `configurable`，checkpoint 的內容裡找得到它，證明這個檢查會失敗 |
| `with_raw_response` 可用於非同步 client；`openai` 用 `.content`，`anthropic` 用 `await .read()` 取得內容 | S-04 |
| `should_return_http_response=True` 時 `sdk_http_response.body` 是完整內容，而且這個設定不會送到伺服器 | 試驗：本機假伺服器收到的請求本文，欄位名稱恰好是預期的那一組，沒有多出這個設定；`sdk_http_response.body` 與假伺服器送出的內容相同 |
| 單獨的 surrogate 跳脫經標準庫 `json.loads` 後留在字串裡，SDK 沒有先解析而出錯 | S-04、S-05 |
| `max_retries=0` 與 `attempts=1` 時，HTTP 500、連線中斷、逾時都只有一個請求 | S-06 |
| `google-genai` 的 `timeout` 以毫秒計；`base_url` 後面會接上 API 版本與路徑 | 試驗：本機假伺服器收到的請求路徑恰好是預期值；不包外層的 `asyncio.timeout`，量到單次呼叫在設定的毫秒數附近逾時（假伺服器延後固定秒數就回應，單位若是秒，測試會失敗而不是卡住）。實測（2026-12-28）：時限以毫秒計；`google-genai` 3.12.0 預設的 API 版本是 `v1`，Go 的 client 預設是 `v1beta`，所以轉接函式明確設定 `api_version="v1beta"`，請求路徑才與 Go 相同 |
| 刪掉前綴變數後，SDK 沒有從其他地方讀到 base URL、標頭或憑證 | S-06 |

## 安全

- **key。** 只存在 `__main__.py` 取出的變數與轉接函式裡。不進 state、`config`、例外訊息、檔案或子行程的環境：`environment.py` 已經從自己的行程刪掉它，`gohelper` 繼承不到。
- **輸出。** 模型寫的文字只出現在 checkpoint、`extended.jsonl` 與 stdout 的 JSON 字串裡，不進 stderr。
- **檔案權限。** `runs/` 以目前使用者的預設權限建立，不進版控。

## 比較筆記

`resume` 印出的 `confirmed`、`unconfirmed` 取自它附加到 `extended.jsonl` 的那一行（由圖回傳的狀態組成），不是取自 `--confirm` 的值，所以印出的內容一定等於它自己附加的那一行。已知限制（實測 2026-12-28）：同一個 `thread_id` 同時執行兩個 `resume` 不在 spec 的範圍，沒有上鎖，可能附加兩行（讀回時同一個 `thread_id` 以最後一行為準），其中一個行程印出的 id 可能不是它要求的。

`experiments/graph-port/NOTES.md`（`REQ-09`）只有五個空的標題：狀態、流程控制、失敗處理、續跑、人工中斷。內容由使用者在手動 scenario 之後寫，實作的人不要代寫。

## 設計原則檢查

- **單一職責。** 圖只管一次審查；跨審查的規則都在 `runner.py`；檔案格式在 `results.py` 與 `usage.py`。
- **相依反轉。** 節點透過 `Deps` 取得時鐘、間隔器、轉接函式與輔助程式。
- **不重複。** 解析、合併、計分只有 Go 一份。lane 與合併節點由兩張圖共用。附加 JSON 行的規則 Python 自己有一份，因為輔助程式沒有對應的子指令，spec 也沒有要求加。
- **設計模式。** provider 用登錄表。沒有其他模式。

## Requirements Checklist

- [ ] `REQ-01` 輔助程式 `dump`
- [ ] `REQ-02` 輔助程式 `parse`、`merge`、`replay`、`score`
- [ ] `REQ-03` 移植圖
- [ ] `REQ-04` 三個 provider 的轉接函式
- [ ] `REQ-05` 執行設定
- [ ] `REQ-06` checkpoint 與續跑
- [ ] `REQ-07` 延伸圖
- [ ] `REQ-08` 結果檔與用量檔
- [ ] `REQ-09` 比較由使用者寫
