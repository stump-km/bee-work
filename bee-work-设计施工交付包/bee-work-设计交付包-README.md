# bee-work 设计施工交付包

本包是设计与施工规范，不是已实现代码。

## 阅读顺序

1. **bee-work-总架构设计与施工手册-v2.md** — 主文档，施工 Agent 必须完整阅读。
2. **bee-work-施工手册.md** — 第一阶段执行手册，包含阶段拆解、验收清单和 PR 模板。
3. 仓库原有文档：
   - `README.md`
   - `docs/PROJECT_VISION.md`
   - `docs/TEAM_ORCHESTRATOR_SPEC.md`

## 推荐使用方式

1. 总协调 Agent 先读 v2 第 1–5、13–18 章。
2. Bus Agent 读 v2 第 4–6、12 章。
3. Gate Agent 读 v2 第 3、10、12 章。
4. Worker Agent 读 v2 第 8、12 章。
5. Chat Agent 读 v2 第 9、12 章。
6. Team Agent 读 v2 第 4、7、12 章。
7. 测试 Agent 独立按 v2 第 12 章验收。

## 施工顺序

P0 可信基线 → P1 状态机 → P2 权限 → P3 定向投递 → P4 团队界面 → P5 协调与恢复 → P6 可用与运维。

禁止在 P1 和 P2 验收前实现团队广播或复杂 UI。

## 核心验收句

- 旧 Owner 的迟到完成不能覆盖新 Owner 的结果。
- Heartbeat 不能复活过期租约。
- 广播 N 个参与者必须产生 N 条独立 delivery 和 N 个独立子任务。
- 跨会话、跨 Owner 的任务和产物不可读。
- 部分失败必须显示为 partial。
- 干净克隆必须可构建、可测试、可启动。
