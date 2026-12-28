# M0 离线计分

[校准报告](M0-report.md)附带[首批实测输入](results/m0-observations-v1.json)。运行 `go run ./cmd/m0stats < docs/benchmarks/results/m0-observations-v1.json` 可复核一项开发记录及三个独立验收样本。

独立评测方在裁决锁定后，从逐项记录导出一批观测，在参试工作区之外运行 `m0stats`。每批固定模型、策略、资源、冷热启动条件和观察截止时间。只在同一批中按预登记的负载与难度分组。保留每一次确认和每一个匿名样本，缺失结果也要写入。工具无法发现整行遗漏，运行前需与预登记名单核对。

以下是合成边界样例，未使用实测数据。在 Tandem 仓库根目录用 Go 1.23 或更新版本执行。

```sh
GOPROXY=off go run ./cmd/m0stats <<'JSON'
{
  "development": [
    {"id":"n1","workload":"continuous","difficulty":"Normal","elapsed_ms":300000,"queue_ms":10000,"verified":true,"candidates":1},
    {"id":"n2","workload":"continuous","difficulty":"Normal","elapsed_ms":null,"queue_ms":null,"verified":false,"candidates":0}
  ],
  "acceptance": [
    {"id":"b1","expected":"REJECT","actual":"REJECT","reason_confirmed":false},
    {"id":"b2","expected":"INCONCLUSIVE","actual":"NO_VERDICT","reason_confirmed":false}
  ]
}
JSON
```

标准输出只有一个 JSON 对象。样例中两项需求的按时率为 0，P50 为 300000 毫秒，P90 未达成。矩阵中有一次拒绝，但没有确认检出的缺陷。第二个样本无有效裁决。输入错误会返回非零退出码，错误写入标准错误流。

## 输入与解读

两个数组均须提供，允许空数组。字段名、枚举值区分大小写，禁止缺失、重复或额外字段。每行 `id` 在所在数组中唯一，使用非空且首尾无空白的字符串。比率范围为 0 到 1，分母为零时输出 `null`。

### 开发

- `workload` 取 `isolated` 或 `continuous`，`difficulty` 取 `Simple`、`Normal` 或 `Complex`。没有观测的组合不输出。五分钟目标只适用于 `Normal`。
- `elapsed_ms` 是确认到匹配提交与有效 Receipt 同时可核验的墙钟毫秒数，含排队与重试。`queue_ms` 是确认到领取的毫秒数。二者只接受非负整数或明确的 `null`。排队时间不能超过总时间。
- `verified` 仅在交付有效且独立复核正确时填 `true`。`candidates` 是不同冻结候选数，同一候选补测不递增。计数非负，已复核正确的交付至少有一个候选。`first_candidate_rate` 以首次候选即正确交付的数量除以组内全部需求，独立于耗时记录是否完整。
- `unverified` 与 `missing_elapsed` 可能重叠。`unfinished` 计两者并集，表示未能确认正确交付耗时的需求。这些行排在所有有效耗时之后。P50 和 P90 取全组数量乘相应比例后向上取整的位置，落在未完成行时输出 `null`。`on_time_rate` 仅计复核正确且总时间严格小于 300000 毫秒的行，分母仍为全组。
- `queue_service_samples` 仅统计复核正确且两项时间齐全的样本。排队均值和处理均值使用这批配对观测，处理时间按总时间减排队时间计算。

### 验收

`expected` 取 `PASS`、`REJECT` 或 `INCONCLUSIVE`。`actual` 还可填 `NO_VERDICT` 表示无有效裁决。矩阵以预期为行、实际为列，保留所有原始裁决和行分母。仅当预期与实际均为 `REJECT` 时，布尔字段 `reason_confirmed` 决定是否命中预登记缺陷且依据正确。缺陷检出率以所有预期拒绝样本为分母。正确通过率及误拒率分别以所有预期通过样本为分母。

`m0stats` 只汇总 [M0 协议](../benchmark.md) 的开发和验收观测。阻塞原因、错误放行、严重程度、材料泄漏、补测次数、每小时吞吐、积压与中断恢复须从独立记录另报。计分结果不能单独证明通过质量门槛。

## M4 单 Worker 试点

`go run ./cmd/queuestats < docs/benchmarks/results/m4-observations.json` 读取[预登记试点](../M4.md#预登记)的独立观测。输入必须保留 D01、D02、D03 的顺序、原始确认时间及完整的交付链。工具检查基线、清单版本、到达偏差、优先级相同情况下的串行时序、提交父子关系和计分字段，不自行验证仓库或复跑独立清单。

- `correct` 要求已交付、收据核验为真且外部 111 项全部匹配。`first_candidate_correct` 还要求只有一个候选。`false_accepts` 单列被外部明确拒绝的交付，`inconclusive` 单列已交付但外部无法确认的项。`unfinished` 统计所有未能确认正确的项，包括阻塞、未交付及被外部推翻的项。
- `peak_queued` 取各次确认时尚未领取的最大数量。区间包含确认时刻，不含领取时刻。`peak_queued_and_active` 还计入当时可证实在处理的需求，已阻塞且结束时间未知的项不推测其历史处理时长。
- `correct_per_hour` 用正确交付数乘以 3,600,000 再除以墙钟窗口毫秒数。三项均正确时窗口从首次确认到最后一张收据，存在未完成项时为 1,200,000 毫秒。折算值只用于描述这一小批负载。

## M5 时间重叠

[三批真实试点](../M5-report.md)分别使用 `m5-first-observations.json`、`m5-retest-observations.json` 和 `m5-model62-observations.json`。沿用 M4 计分器。阻塞项的 `elapsed_ms` 为 `null`，`timing.total_ms` 只表示观测时已过去多久。

- `queue_overlap_ms` 将各次出题区间与确认到领取的交集相加。排队和调用均保留全长。复算单项总时间时仅扣除一次该交集。
- `provider_ms` 是全部模型调用之和，`provider_busy_ms` 是至少一项调用在运行的时间，`parallel_provider_ms` 是两项同时运行的时间。最多两项同时运行，因此后两者相加等于第一项。服务返回错误也算调用。
- 排队和处理需要交叉验证同批独立快照、日志和计时记录。正式计分只看独立方明确判定且有有效收据的交付。临时限流、硬性限额和其他拒绝不可凭耗时推断。
