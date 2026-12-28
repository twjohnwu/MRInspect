---
language: zh-TW
---

# graph-orchestration-port：任務

> **硬性規則**
>
> 1. 自動測試絕不呼叫真實的 provider，只連本機的假伺服器，key 一律是測試字串。
> 2. 只有最後的兩個手動 scenario 使用真實的 key。
> 3. 整台機器同時只跑一個重的程序：`go test`、build、lint、`pytest` 都算，跑完一個再跑下一個。
> 4. `spec.md` 已核准，不能改。做不到或與實際行為不符時，停下來回報。

先讀 `spec.md`，再讀 `design-be.md`。Go 的指令在 repo 根目錄執行。`pytest` 在 `experiments/graph-port/` 執行，並先啟用 `T1` 建立的虛擬環境。

每個 TDD 任務的步驟：RED → Verify RED → GREEN → Verify GREEN → REFACTOR（含 SOLID 與 DRY 檢查）→ Spec re-check。Verify RED 要看到測試因為缺少行為而失敗，不是因為打錯字或環境壞掉。

```mermaid
flowchart LR
  A[T1 環境] --> B[T2 搬移與匯出]
  B --> C[dump]
  C --> D[四個子指令]
  D --> E[LangGraph 試驗]
  E --> F[provider]
  F --> G[移植圖]
  G --> H[執行設定]
  H --> I[checkpoint]
  I --> J[延伸圖]
  J --> K[結果與用量]
  K --> L[T3 整體檢查]
```

任務照這個順序一個接一個做，不平行：後面的任務都會改前面建立的檔案。

## 任務

- [x] `T1` [INFRA] 實作機的環境
  - 理由：只準備工具與依賴，沒有產品行為可測。
  - 內容：
    1. 確認 Go 工具鏈能建置這個 repo，Python 是 3.11 以上。
    2. 新增 `experiments/graph-port/pyproject.toml`（7 個直接依賴的版本照 spec 的 REQ-03）與 `experiments/graph-port/.gitignore`（`runs/`、`.venv/`、`__pycache__/`、`.pytest_cache/`）。
    3. `requirements.lock` 還不存在。照 design-be.md「依賴的固定與來源檢查」產生它，並在安裝之前檢查不認得的間接依賴，至少包含 `meteorjson`、`httpx2`、`httpcore2`。對不上就停下來回報。
    4. 建立 `experiments/graph-port/.venv`，從 `requirements.lock` 安裝。
  - 驗證（repo 根目錄）：`go version && make build && go build ./...`
  - 驗證（`experiments/graph-port/`，已啟用虛擬環境）：`python -c "import sys; assert sys.version_info >= (3, 11)" && pip install --require-hashes --only-binary :all: -r requirements.lock && pip check && pytest --version`
  - 驗證（repo 根目錄，每個路徑都要印出來）：`git check-ignore experiments/graph-port/runs/x experiments/graph-port/.venv/x experiments/graph-port/bin/x`

- [x] `T2` [INFRA] [MODIFY] 正式程式的搬移與匯出：P1、P2、P3、P4、P6
  - 理由：純搬移與匯出，行為不變，由既有的測試把關，沒有新的情境。P5 是新函式，留到「四個子指令」的任務先寫測試再做。
  - 改：`cmd/mrinspect/evalquality.go:qualitySettings`、`cmd/mrinspect/evalquality.go:qualityHeader`、`internal/qualityeval/run.go:Run`、`internal/mcpserver/items.go:toItems`、`internal/ai/openai.go:NewOpenAIProvider`。目的地、新名稱與要跟著改的呼叫端見 design-be.md「正式程式的修改」。
  - 驗證：`go test ./cmd/mrinspect/ ./internal/qualityeval/ ./internal/mcpserver/ ./internal/ai/ -count=1`

- [x] `S-01` [NEW] `dump` 寫出 lane prompt 與 manifest
  - 新增 `experiments/graph-port/gohelper/` 的 `main.go`、`setup.go`、`fakeprovider.go`、`dump.go`、`manifest.go`、`main_test.go`。
  - RED：寫 `experiments/graph-port/gohelper/dump_test.go::TestDump_PromptsMatchEvalRequests`。`main_test.go` 的 `TestMain` 建置一次執行檔，並提供計數用的本機 proxy。
  - Verify RED：跑下面的指令，因為沒有 `dump` 而失敗。
  - GREEN：實作 `dump`。manifest 的 `settings` 先不寫，留給 provider 的任務，那裡才有測試要求它。
  - Verify GREEN：同一個指令通過。
  - REFACTOR：載入設定與題庫的程式放在 `setup.go`，後面的子指令共用。
  - Spec re-check：REQ-01 的失敗情況逐項對照，每一項都 exit code 非 0，而且沒有留下目錄。
  - 驗證：`go test ./experiments/graph-port/gohelper/ -run 'TestDump_PromptsMatchEvalRequests' -count=1`

- [x] `S-02` [NEW] `parse`、`merge`、`replay`、`score`，以及 P5
  - 新增 `parse.go`、`merge.go`、`replay.go`、`score.go`；在 `internal/qualityeval/review.go` 新增 P5 的 `StateFindings`。
  - RED：寫 `experiments/graph-port/gohelper/commands_test.go::TestCommands_InputAndOutput`。
  - Verify RED：跑下面的指令，因為沒有這四個子指令而失敗。
  - GREEN：先做 `parse` 與 `merge`（含 P5），再做 `replay` 與 `score`。
  - Verify GREEN：同一個指令通過，再跑 `go test ./internal/qualityeval/ ./internal/mcpserver/ -count=1`。
  - REFACTOR：lane 與請求的對應只有一個函式，`dump` 與 `replay` 共用。
  - Spec re-check：REQ-02 的 exit code 與「stdout 只有一行 JSON」逐項對照。
  - 驗證：`go test ./experiments/graph-port/gohelper/ -run 'TestCommands_InputAndOutput' -count=1`

- [x] `S-03` [NEW] 試驗 LangGraph 的行為
  - 新增 `experiments/graph-port/tests/conftest.py`，先只有清環境變數與暫存目錄。
  - RED：寫 `experiments/graph-port/tests/test_probe.py`。spec 表格的 7 列各一個測試，失敗訊息指出是哪一列；第 7 列同時核對原始回應的 camelCase 用量欄位（看型別定義的欄位別名與測試內的範例 JSON，不需要假伺服器）。design-be.md「未執行、需在實作機確認」標「試驗」的 8 列也各一個：其中 3 列（`configurable`、`should_return_http_response`、`google-genai` 時限與路徑）放在 `tests/test_providers.py`，由「三個 provider 的轉接函式」的任務做，所以 `tests/test_probe.py` 不呼叫 provider SDK；其餘 5 列在這裡。第 1 列與「同一個 `asyncio.Lock`」那一列都要用真的子行程強制結束，不設 `max_concurrency`；原因見 design-be.md「節點與邊」。
  - Verify RED：這裡測的是套件，沒有產品程式可以先缺。改成證明每個測試會失敗：把預期值暫時寫反，跑一次，確認每一個都紅，再改回來。
  - GREEN：不寫產品程式。
  - Verify GREEN：下面的指令通過。spec 表格的任何一列不符就停下來回報，不改行為要求。
  - REFACTOR：小圖的建立程式共用。
  - Spec re-check：7 列都有對應的測試。
  - 驗證：`pytest tests/test_probe.py`

- [x] `S-04,S-06` [NEW] 三個 provider 的轉接函式
  - 實作紀錄：`clock.py` 沒有在這個任務建立，留給「間隔、停止規則與接著跑」的任務；在那之前 `--interval` 只接受 0。
  - 兩個 scenario 共用 `tests/test_providers.py`，所以合成一個任務，分兩輪做。第二輪要能執行 `run`，所以這裡會做出最小的一條路：清環境變數、選項、讀 manifest、lane 與合併節點、checkpoint 開檔、stdout 每次一行（含 `failed_lanes`）。結果檔與沿用留給後面的任務。
  - 新增 `tests/fixtures/provider-replies/<provider>/<案例>.response.json` 與 `<案例>.expected.json`；`graph_port/` 的 `__init__.py`、`__main__.py`、`environment.py`、`cli.py`、`manifest.py`、`helper.py`、`providers.py`、`clock.py`、`graph.py`、`checkpoints.py`、`runner.py`。`conftest.py` 加上假伺服器、測試題庫、每個測試階段只建置一次的 `gohelper`。
  - SDK 試驗（第一輪之前）：`conftest.py` 的假伺服器建好後，在 `tests/test_providers.py` 寫 design-be.md 裡要放在這個檔的 3 列「試驗」，測試名稱以 `test_sdk_probe_` 開頭；只用 SDK 與小圖，不需要轉接函式。它們不放 `tests/test_probe.py`。先把預期值寫反確認會紅，改回後下面第 5 個指令通過；不符時先回報。
  - 第一輪，取文字：
    - RED：寫 `experiments/graph-port/gohelper/provider_replies_test.go::TestProviderReplies_ExpectedMatchesGo` 與 `experiments/graph-port/tests/test_providers.py::test_reply_text_matches_go`。兩個測試都寫明每個 provider 應有的案例名稱。
    - Verify RED：Go 的測試因為沒有案例檔而失敗，Python 的因為沒有轉接函式而失敗。
    - GREEN：先寫案例檔，讓 Go 的測試通過，確認預期結果是 Go 的真實行為；再寫三個轉接函式。
    - Verify GREEN：下面第 1、2 個指令通過。
  - 第二輪，請求設定、錯誤與 key：
    - RED：寫 `experiments/graph-port/gohelper/settings_test.go::TestSettings_MatchWireRequest` 與 `experiments/graph-port/tests/test_providers.py::test_request_settings_errors_and_key`。
    - Verify RED：Go 的測試因為 manifest 沒有 `settings` 而失敗，Python 的因為沒有 `run` 而失敗。
    - GREEN：`manifest.go` 加上 `settings`（用 P6 的常數）；再做上面說的最小的一條路。
    - Verify GREEN：下面第 3、4 個指令通過。
  - REFACTOR：錯誤訊息的處理只有一個函式；登錄表之外沒有 provider 名稱的分支。
  - Spec re-check：REQ-04 的三張表逐格對照；確認 key 不在 checkpoint 檔裡。
  - 驗證 1（repo 根目錄）：`go test ./experiments/graph-port/gohelper/ -run 'TestProviderReplies_ExpectedMatchesGo' -count=1`
  - 驗證 2（`experiments/graph-port/`）：`pytest tests/test_providers.py::test_reply_text_matches_go`
  - 驗證 3（repo 根目錄）：`go test ./experiments/graph-port/gohelper/ -run 'TestSettings_MatchWireRequest' -count=1`
  - 驗證 4（`experiments/graph-port/`）：`pytest tests/test_providers.py::test_request_settings_errors_and_key`
  - 驗證 5（`experiments/graph-port/`）：`pytest tests/test_providers.py -k test_sdk_probe`

- [x] `S-05` [NEW] 移植圖與 Go 版的結果相同
  - 新增 `graph_port/results.py`；完成 `graph.py` 的合併結果與 `runner.py` 的寫結果行。
  - RED：寫 `experiments/graph-port/tests/test_parity.py::test_same_replies_same_result`，7 組回應各一個參數。
  - Verify RED：因為沒有 `graph.jsonl` 而失敗。
  - GREEN：寫結果行；stdout 補上 `findings`。
  - Verify GREEN：下面的指令通過。
  - REFACTOR：Python 沒有任何排序、合併或改寫 finding 的程式。
  - Spec re-check：REQ-03 的「lane 失敗是資料」與「輔助程式自己失敗時整個指令停止」。
  - 驗證：`pytest tests/test_parity.py::test_same_replies_same_result`
  - 這個任務到「延伸圖」為止的測試，讀 stdout 時只看有 `case` 欄位的行。最後一行的用量總計在「結果與用量」的任務才加入。

- [x] `S-07` [NEW] 間隔、停止規則與接著跑
  - 完成 `clock.py`、`runner.py`、`cli.py` 的全部選項，以及 `results.py` 讀取結果行。
  - RED：寫 `experiments/graph-port/tests/test_run_settings.py`，涵蓋四組與最後的四個不合法選項。
  - Verify RED：因為沒有間隔與停止規則而失敗。
  - GREEN：依 design-be.md「圖外的執行迴圈」實作。
  - Verify GREEN：下面的指令通過。
  - REFACTOR：停止規則、送出順序、上限的計算各是一個不碰檔案與網路的函式。
  - Spec re-check：REQ-05 的選項表與每一條規則逐項對照；沿用的次不改變計數。
  - 驗證：`pytest tests/test_run_settings.py`

- [ ] `S-08,S-09` [NEW] checkpoint 與續跑
  - 完成 `checkpoints.py` 的 `thread_id` 與四種狀態，以及 `runner.py` 的決策表。
  - RED：寫 `experiments/graph-port/tests/test_checkpoint.py::test_killed_run_sends_missing_lanes_only` 與 `experiments/graph-port/tests/test_checkpoint.py::test_finished_review_is_written_or_started_over`。
  - Verify RED：第一個因為第二次又送出全部 lane 而失敗；第二個因為沒有補寫結果行而失敗。
  - GREEN：依決策表實作。逾時或有 lane 失敗時，等圖完全返回之後才刪 checkpoint。
  - Verify GREEN：下面兩個指令都通過。
  - REFACTOR：決策表是一個函式，輸入是結果行的有無與 checkpoint 的狀態，輸出是動作。
  - Spec re-check：REQ-06 與決策表每一列；從頭執行的結果沒有重複的 finding。
  - 驗證 1：`pytest tests/test_checkpoint.py::test_killed_run_sends_missing_lanes_only`
  - 驗證 2：`pytest tests/test_checkpoint.py::test_finished_review_is_written_or_started_over`

- [ ] `S-10` [NEW] 延伸圖：由人確認 `high` finding
  - 新增 `graph_port/extended.py`；`cli.py` 加上 `resume`；`results.py` 加上 `extended.jsonl`。
  - RED：寫 `experiments/graph-port/tests/test_extended_graph.py::test_human_confirms_high_findings`。四次 `resume` 的子行程都沒有 `AI_PROVIDER_KEY`，proxy 指向計數伺服器，連線數必須是 0。
  - Verify RED：因為沒有 `--graph extended` 而失敗。
  - GREEN：條件分支、中斷節點、印出的清單、`resume`。
  - Verify GREEN：下面的指令通過。
  - REFACTOR：lane 與合併節點與移植圖共用，沒有第二份。
  - Spec re-check：REQ-07 的拒絕情況逐項對照；被拒絕後 checkpoint 不變，可以再試。
  - 驗證：`pytest tests/test_extended_graph.py::test_human_confirms_high_findings`

- [ ] `S-11` [NEW] 結果行與用量
  - 新增 `graph_port/usage.py`；`graph.py` 的兩個節點各寫用量行；`run` 結束時印出總計。
  - RED：寫 `experiments/graph-port/tests/test_results.py::test_result_line_and_usage`。
  - Verify RED：因為沒有 `usage.jsonl` 而失敗。
  - GREEN：寫用量行與總計；`results.py` 補上「最後一個位元組不是換行」與「讀不懂的行略過並警告行號」。
  - Verify GREEN：下面的指令通過。
  - REFACTOR：三個 JSON 行的檔案共用同一個附加函式。
  - Spec re-check：REQ-08 的欄位名稱、`null` 的處理、哪些行算進總計。
  - 驗證：`pytest tests/test_results.py::test_result_line_and_usage`

- [ ] `T3` [INFRA] 比較筆記與整體檢查
  - 理由：只有一個五個標題的檔案與整體檢查，行為已由前面各任務的情境涵蓋。
  - 內容：新增 `experiments/graph-port/NOTES.md`，只有 REQ-09 的五個標題，內容留空給使用者寫。
  - 驗證 1（repo 根目錄，依序執行）：`make build && env -u GEMINI_MODEL -u MRI_RAG_SOURCE -u MRI_RAG_STORE -u MRI_AI_LOG_DIR -u MRI_RAG_EMBEDDINGS -u MRI_EMBED_PROVIDER -u MRI_RAG_EMBED_KEY make test && make lint-lane-ids && go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run --max-issues-per-linter=0 --max-same-issues=0 && make vuln`
  - 驗證 2（`experiments/graph-port/`，驗證 1 結束之後）：`pytest`
  - 驗證 3（repo 根目錄）：`git status --short`，不能出現 `runs/`、`.venv/` 或 `bin/` 的檔案。

## Manual verification checklist

執行前的條件：`AI_PROVIDER`、該 provider 的模型變數、`MRI_SERVICE_NAME`、`MRI_SERVICE_TYPE` 與 `AI_PROVIDER_KEY` 都已匯出到 shell。輔助程式不讀 `.env`；只寫在 `.env` 會讓兩邊的輸入雜湊不同。

- [ ] `S-12` [MANUAL] 兩個版本各跑一輪，寫下比較
  - 理由：需要真實的 API key 與額度，比較也要由使用者自己寫。
  - 請求數：12 題、每題 3 次、3 個啟用的 lane，**每個版本需要 108 個請求**，兩個版本合計 216 個。
  - 指令，依序執行。第 4、6 步額度用完時，隔天在同樣的設定下重跑同一條指令，直到 exit code 是 0；中間不重新 dump：
    1. repo 根目錄：`make build && go build -o experiments/graph-port/bin/gohelper ./experiments/graph-port/gohelper`
    2. repo 根目錄：`experiments/graph-port/bin/gohelper dump experiments/graph-port/runs/prompts`
    3. 確認第 2 步的 `provider`、`model` 與 `enabled_lanes` 是想要的
    4. repo 根目錄：`./bin/mrinspect eval -quality -modes multi -report experiments/graph-port/runs/go-eval.md`
    5. repo 根目錄，有任何輸出就是設定不同，先修正再往下：`jq -r '.cases[].input' experiments/graph-port/runs/prompts/manifest.json | while read -r h; do grep -q "\"mode\":\"multi\",\"input\":\"$h\"" .mrinspect-eval/quality.jsonl || echo "$h"; done`
    6. `experiments/graph-port/`：`python -m graph_port run`
    7. repo 根目錄：`experiments/graph-port/bin/gohelper score .mrinspect-eval/quality.jsonl experiments/graph-port/runs/go-score.md`
    8. repo 根目錄：`experiments/graph-port/bin/gohelper score experiments/graph-port/runs/graph.jsonl experiments/graph-port/runs/port-score.md`
  - 確認：有 36 個 prompt 檔；第 5 步沒有輸出；`runs/graph.jsonl` 有 36 行；第 7、8 步的 exit code 都是 0。
  - 記錄：使用者在 `NOTES.md` 寫完五個標題、兩份報告的比率與移植圖的用量總計；Go 的 token 與延遲寫「未記錄」；不把分數差異寫成哪個版本比較好。

- [ ] `S-13` [MANUAL] 在一題上實際中斷與續跑
  - 理由：需要真實的模型回應，清單讀不讀得懂也要由人判斷。
  - 條件：沿用上一項的 prompt 目錄。每試一題最多 3 個請求。
  - 指令（`experiments/graph-port/`）：
    1. `python -m graph_port run --graph extended --runs 1 --case order-list-query`
    2. 關掉終端機，開新的終端機，啟用虛擬環境：`python -m graph_port resume <thread_id> --confirm <其中一個 id>`
  - 模型沒有給出 `high` 時換一題再試，最多 3 題。
  - 確認：第 1 步的 exit code 是 3，清單讀得懂；第 2 步的 exit code 是 0，`runs/usage.jsonl` 沒有新的模型呼叫；`runs/extended.jsonl` 的那一行裡全部 finding 都在，確認的是 `confirmed`，其他 `high` 是 `unconfirmed`。
  - 3 題都沒有 `high` 時，把題的 `id` 記在 `NOTES.md`，這一項記為沒有驗證到。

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
