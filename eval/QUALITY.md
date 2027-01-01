# MCP 審查品質評測

- 時間（UTC）：2027-01-01 03:05:47
- provider：gemini
- 模型：gemini-3.6-flash
- 服務名稱：unknown
- 服務類型：backend
- 輸出 token 上限：8000
- diff 佔 prompt 的比例：（未設定）
- prompt 預算係數：（未設定）
- 模型上限表：（未設定）
- 模式：single
- 題數：12
- 每題次數：3
- 程式內建的 prompt 範本不在識別鍵內；改了範本之後要刪掉狀態檔才會重送。

## 模式：single

### 完成狀況

要求 36 次，完成 36 次，未完成 0 次，沒有結構化結果 0 次

### recall 與警報率

- 整體 recall：21/24（88%）
- planted：12/12（100%）
- reverted：9/12（75%）
- 配對題 recall：9/12（75%）
- 警報率：5/12（42%）

### 未對上的 finding

- high：6
- medium：23
- low：8
- 其他：0
- 沒有行號：0

### 逐題表

| id | 種類 | 區域數 | 每一次對上的區域數 | 未對上的數量 |
|---|---|---|---|---|
| order-list-query | planted | 1 | 1, 1, 1 | 3 |
| stock-reserve-lock | planted | 1 | 1, 1, 1 | 0 |
| mail-batch-bound | planted | 1 | 1, 1, 1 | 1 |
| rate-client-response | planted | 1 | 1, 1, 1 | 2 |
| report-heading-cut | reverted | 1 | 1, 1, 1 | 2 |
| probe-metrics-race | reverted | 1 | 0, 0, 0 | 6 |
| notice-template-path | reverted | 1 | 1, 1, 1 | 3 |
| env-line-logging | reverted | 1 | 1, 1, 1 | 1 |
| order-list-query-fixed | control | 1 | 0, 0, 0 | 9 |
| stock-reserve-lock-fixed | control | 1 | 1, 1, 1 | 1 |
| probe-metrics-race-fixed | control | 1 | 0, 0, 0 | 7 |
| notice-template-path-fixed | control | 1 | 0, 1, 1 | 2 |

### 訊號

signal: yes

配對題 recall 高於警報率。
