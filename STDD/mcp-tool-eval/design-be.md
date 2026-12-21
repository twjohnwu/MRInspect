---
language: zh-TW
---

# design-be — mcp-tool-eval

Implements `REQ-01`–`REQ-07`（spec.md，fingerprint 見 spec.md 的 frontmatter）。純 backend/CLI：design-fe.md 與 api.yml 均 N/A（沒有 HTTP API，沒有畫面）。

## 模組配置

| 位置 | 內容 | 對應 REQ |
|---|---|---|
| `internal/ai/turn.go` | `TurnRequest` 加欄位 `OmitHint bool`（MODIFY） | REQ-02 |
| `internal/ai/anthropic.go`、`gemini.go`、`openai.go` | `GenerateTurn` 在 `OmitHint` 為 true 時不附加 `HintSentence`（MODIFY） | REQ-02 |
| `internal/config/config.go`、`internal/ai/anthropic.go`、`internal/ai/provider.go` | `APIConfig` 加欄位 `DisableSDKRetry bool`（不綁環境變數，零值維持現行行為）。`anthropic.go` 加選項 `WithAnthropicMaxRetries(n int)`，內容是 `option.WithMaxRetries(n)`。`NewAnthropicProvider` 拿不到 `APIConfig`，所以由 `provider.go` 的 `newProvider` 在 `cfg.API.DisableSDKRetry` 為 true 時傳入 `WithAnthropicMaxRetries(0)`。`newProvider` 的測試接縫從只收 OpenAI 選項改成收一個 `providerSeams` 結構（`OpenAI`、`Anthropic`、`Gemini` 三組選項），既有呼叫它的測試一併改寫；`NewProvider` 傳零值（MODIFY） | REQ-02 |
| `internal/mcpserver/tooldefs.go` | `ToolDefinitions(ctx)`（NEW） | REQ-02 |
| `internal/toolselecteval/options.go` | `ParseOptions`、`Options`（NEW） | REQ-01 |
| `internal/toolselecteval/prompts.go` | `Question`、`LoadQuestions`（NEW） | REQ-03、REQ-07 |
| `internal/toolselecteval/score.go` | `Outcome`、`Score`（NEW） | REQ-03 |
| `internal/toolselecteval/state.go` | `Record`、`requestHash`、`loadState`、`appendRecord`（NEW） | REQ-04 |
| `internal/toolselecteval/run.go` | `Run`、`Deps`（NEW） | REQ-02、REQ-04 |
| `internal/toolselecteval/report.go` | `BuildReport`、`WriteReport`（NEW） | REQ-05、REQ-06 |
| `eval/tool-prompts.yaml` | 24 題（NEW） | REQ-07 |
| `cmd/mrinspect/main.go` | eval 分支加 `-tools`、`-degrade`、`-interval`（MODIFY） | REQ-01 |
| `.gitignore` | `.mrinspect-eval/`、`eval/*.incomplete.md` | REQ-01 |

新 package 不放進 `internal/evalrun`：兩者的資料流沒有共用的部分，只共用 `evalrun.CIGuard` 與報告表頭的寫法。

## Table schema

N/A：沒有資料庫。唯一的持久資料是狀態檔，格式見「主要型別」的 `Record`。

## 主要型別

```go
// internal/mcpserver/tooldefs.go
type ToolDefinition struct {
    Name        string
    Description string
    InputSchema json.RawMessage
}
func ToolDefinitions(ctx context.Context) ([]ToolDefinition, error) // 依 Name 排序

// internal/toolselecteval
type Options struct {
    ReportPath string        // 預設 eval/TOOLS.md
    Degrade    string        // 空字串表示不跑 degraded
    Interval   time.Duration // 預設 13s
}
func ParseOptions(args []string, toolNames []string) (Options, bool, error) // bool：是否給了 -tools；toolNames 用來檢查 -degrade

type Question struct {
    ID, Lang, Prompt, Tool string
    Args map[string]any // 載入時已轉成 JSON 值
}
func LoadQuestions(path string, tools []mcpserver.ToolDefinition) ([]Question, error)

type Record struct { // 狀態檔的一行
    Provider, Model, RequestHash string
    Run       int
    Variant, QuestionID string
    Tool      string // 模型第一個呼叫的名稱；沒有呼叫時為空字串
    ArgsText  string // 參數的原始文字，最多 8 KiB
    CallCount int
    At        time.Time
} // 每個欄位都有小寫蛇形的 json tag，狀態檔的欄位名稱固定

type Outcome struct{ ToolHit, StrictHit bool }
func Score(q Question, r Record) Outcome

type Deps struct {
    Provider     ai.TurnProvider
    ProviderName string // cfg.AIProvider
    Model        string // cfg.Providers[cfg.AIProvider] 的模型名稱；同時放進每個請求的 Options.Model
    Tools        []mcpserver.ToolDefinition
    Questions    []Question
    Runs         int // 每題次數；main.go 傳常數 runsPerQuestion，測試傳各情境需要的次數
    StatePath    string
    Now          func() time.Time
    Sleep        func(context.Context, time.Duration) error
    Log          *slog.Logger
}
type Slot struct { // 這次要求的一次
    Variant    string
    Question   Question
    Run        int
    Record     *Record // nil 表示未完成
}
type Result struct {
    Slots         []Slot // 依「變體 → 題 → 次」排序，涵蓋這次要求的每一次
}
func (r Result) Incomplete() int
func ToolsHash(tools []mcpserver.ToolDefinition) string // 工具定義雜湊；Run 的狀態鍵與報告表頭共用
type Header struct {
    GeneratedAt  time.Time // UTC
    Provider     string
    Model        string
    RunsPerQuestion int
    ToolsHash    string
    ToolNames    []string // 三個工具名稱，依名稱排序
    Questions    int
}
func Run(ctx context.Context, opts Options, deps Deps) (Result, error)
```

固定值是 package 內的常數：`questionsPath`、`statePath`、`runsPerQuestion = 3`、`stopAfterConsecutive = 3`、`degradedDescription = "A tool."`、`signalThreshold = 3`、`maxArgsBytes = 8 << 10`、`maxQuestionsBytes = 1 << 20`、`intro`。

## `ToolDefinitions` 的步驟（REQ-02、S-04）

1. `New(Deps{MCP: Config{BotUserIDs: []int{1}}})`：其他欄位留零值。這個 ID 只為了通過 `New` 的檢查，不會被用到，因為不呼叫任何工具。
2. `mcp.NewInMemoryTransports()`，server 在 goroutine 內 `Run`，client `Connect` 後呼叫 `ListTools`。
3. 把每個工具的 `InputSchema` 序列化成 JSON，依名稱排序後回傳。關閉連線，等 server 的 goroutine 結束。

`ToolDefinition` 是 `mcpserver` 自己的型別；轉成 `ai.ToolSpec` 的工作在 `toolselecteval`。沒有 import cycle：`internal/ai` 不 import `mcpserver`，`toolselecteval` 只被 `cmd/mrinspect` import。

## `Run` 的步驟（REQ-02、REQ-04）

1. 決定變體清單：`normal`（全部的題）；有 `Degrade` 時再加 `degraded:<工具名>`（只含標註工具等於 `Degrade` 的題）。
2. 對每個變體算出實際送出的工具定義（degraded 只換一個說明）。
3. `loadState`：逐行讀狀態檔，讀不懂的行寫 Warn 後略過；同一個鍵以最後一行為準。
4. 依「變體 → 第 1 到 `Deps.Runs` 次 → 題」的順序處理每一次（`Result.Slots` 仍依「變體 → 題 → 次」排列）（指令固定傳 3；spec S-02、S-05 的測試分別傳 1 與 5）：
   - 算 `requestHash`；狀態裡有鍵相符的行就沿用，不送請求。
   - 否則：距離上一個送出的請求不足 `Interval` 時先 `Sleep`；送一個請求（`OmitHint: true`、帶工具定義、沒有 `ToolResults`）。
   - 回錯誤，或回應沒有工具呼叫而且文字去掉空白後為空：未完成，連續計數加一，錯誤寫進 log。
   - 其他：完成，`appendRecord`（`ArgsText` 超過 8 KiB 時截斷到 8 KiB），連續計數歸零。
   - 沿用的結果不改變連續計數。
   - 連續計數到 3：停止送出，其餘的次都算未完成。
5. 回傳 `Result`：每一次要求各一個 `Slot`。報告與 exit code 只看 `Slots`，所以狀態檔裡不屬於這次要求的行不會被用到。

`requestHash`：對 `{intro, prompt, tools}` 做 `json.Marshal` 後取 SHA-256。`tools` 依名稱排序；每個 `InputSchema` 先 `json.Unmarshal` 成 `any` 再 `Marshal`，讓物件的鍵依字母排序。

`appendRecord`：開檔後先看最後一個位元組，不是換行就先寫一個換行，再寫一行 JSON 並 `Sync`。

## 計分（REQ-03、S-06）

- 標註的 `Args` 在載入時把 YAML 值轉成 JSON 值（整數與浮點數都成為 `float64`）。
- 模型的 `ArgsText` 以 `json.Unmarshal` 解成 `map[string]any`；失敗時當成空的 map。
- 每個標註的鍵以 `reflect.DeepEqual` 比對兩邊的 JSON 值。`float64` 對 `float64` 即是數值比較；字串對數字型別不同，必不相等。

## 報告（REQ-05、REQ-06）

- `BuildReport(header Header, result Result, opts Options) (text string, complete bool)` 是純函式：不讀檔、不看時間。測試直接建立 `Slot`。`Header` 帶產生時間（UTC）、provider、模型、每題次數、工具定義雜湊、工具名稱、題數；`main.go` 以 `ToolsHash` 與未改動的工具定義填入。
- 完成狀況那一行之後，列出有未完成次的題目 `id`。
- 逐題表的結果欄由 `displayTool` 決定：`Header.ToolNames` 內的名稱原樣輸出，空字串輸出 `none`，其他輸出 `other`。
- `WriteReport(path, text, complete)`：完整時寫 `path` 並刪除 `.incomplete.md`；不完整時只寫 `.incomplete.md`。兩者都先寫暫存檔再 rename。
- 鑑別力的結論由一個函式依 spec REQ-06 的四個步驟依序判定。

## 服務關係

```mermaid
flowchart LR
  M[cmd/mrinspect main.go] --> O[toolselecteval.ParseOptions]
  M --> T[mcpserver.ToolDefinitions]
  M --> Q[toolselecteval.LoadQuestions]
  M --> R[toolselecteval.Run]
  R --> P[ai.TurnProvider]
  R --> S[state.go]
  M --> B[toolselecteval.BuildReport]
  B --> SC[score.go]
  M --> W[toolselecteval.WriteReport]
```

## 執行序（一次需要送出的請求）

```mermaid
sequenceDiagram
  participant R as Run
  participant S as state
  participant P as TurnProvider
  R->>S: 查鍵是否已有結果
  S-->>R: 沒有
  R->>R: 等到距上一個請求滿 Interval
  R->>P: GenerateTurn(OmitHint, Tools)
  P-->>R: ToolCalls 或 Text
  R->>S: appendRecord
```

## `main.go` 的接線（REQ-01）

1. `CIGuard` 之後，先呼叫 `mcpserver.ToolDefinitions`（不需要任何設定），再以 `toolselecteval.ParseOptions(args, 工具名稱)` 判斷是否給了 `-tools`。沒給時走既有的路徑，既有的旗標解析不變。`-degrade` 或 `-interval` 沒有 `-tools` 的情況由 `ParseOptions` 回錯誤。
2. `config.LoadForEval()`；設 `cfg.API.RetryAttempts = 1`、`cfg.API.DisableSDKRetry = true`、`cfg.API.AILogDir = ""`（對話紀錄在目錄為空時不寫檔）。
3. `newCILogger`（已含憑證遮蔽）；不呼叫 `SaveMetrics`。
4. `ai.NewProvider`，型別斷言成 `ai.TurnProvider`。
5. `LoadQuestions` → `Run` → `BuildReport` → `WriteReport`。
6. `Result.Incomplete() > 0` 時 exit code 為 1。

`-fixtures`、`-modes`、`-store` 在 `-tools` 時被登記但不使用。`-h` 照 `flag.ErrHelp` 的既有處理：印出說明後正常結束。

`ParseOptions` 自己建一個 `FlagSet`，登記 eval 的全部旗標（含既有的五個），這樣 `-tools -retrieval` 才判得出互斥；既有路徑仍用 `main.go` 原本的解析。五個既有旗標因此登記兩次，這是接受的重複：共用登記函式要改動既有路徑。

題庫以 `gopkg.in/yaml.v3`（已在 go.mod）解析，`KnownFields(true)` 拒絕未知欄位。

## 關鍵設計決定

- **計分不進狀態檔。** 狀態檔只存模型的原始回應，所以改標註不必重送請求。
- **時鐘與等待用注入的函式。** S-05 要在不真的等 13 秒的情況下驗證間隔。
- **`BuildReport` 與 `WriteReport` 分開。** 數字的測試不碰檔案系統；「不覆蓋」的測試不必準備結果資料。
- **沒有引入設計模式。** 只有一種 provider 介面、一種報告格式，沒有重複的結構或可預期的變化點。

## 實作順序的硬性依賴

- `OmitHint`（T1）、關閉重試（T2）與 `ToolDefinitions`（T3）先於接線（T9）。
- `Score`（T4）先於報告（T5）；報告先於 `Run`（T6），因為報告的輸入型別 `Result` 由 T5 定義；`Run` 先於狀態檔的測試（T7）。
- 題庫（T8）需要 `ToolDefinitions`。
- 接線（T9）最後。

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
