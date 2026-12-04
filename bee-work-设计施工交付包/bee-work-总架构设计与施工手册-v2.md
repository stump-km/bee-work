# bee-work 总架构设计与施工手册（交付版）

**文档版本：** v2.0 / Architecture-to-Construction  
**基线：** `stump-km/bee-work` 当前四组件仓库  
**适用对象：** 总协调 Agent、Bus Agent、Gate Agent、Worker Agent、Chat Agent、Team Agent、测试 Agent  
**目标：** 不靠口头约定，不靠部署者猜字段；施工 Agent 按本文实现后，系统达到可启动、可协作、可恢复、可验收、可运维的状态。

> 本文是设计施工规范，不是已实现声明。文中“必须”表示验收条件，“建议”表示首选方案，“可”表示实现者可选择但需记录理由。

---

## 1. 产品交付定义

### 1.1 一句话定义

bee-work 是一个由人类 Owner 治理的多 Agent 协作运行时：独立 Worker 通过共享任务板认领工作，以有期限的所有权执行任务，将结果写入持久产物；系统保证任务不重复拥有、失败可恢复、权限不越界、过程可审计。

### 1.2 第一版必须交付的用户体验

#### 场景 A：单人任务

Owner 在网页输入：

```text
帮我总结这份架构文档的风险，并给出优先级。
```

系统完成：

1. Chat Gateway 创建任务，默认路由到 `deepseek`。
2. DeepSeek Worker 认领任务。
3. Worker 执行期间续租。
4. 完成后保存摘要和完整产物。
5. 网页展示结果。
6. Owner 刷新页面后仍能通过任务 ID 找到结果。

#### 场景 B：指定角色

```text
/research 调研 SQLite WAL 在高并发写入下的限制
```

任务路由到 `researcher`。没有对应 Worker 时，页面必须明确显示“没有可用 Worker”，不能无限转圈。

#### 场景 C：团队广播

Owner 通过 ChatGPT 的 MCP 连接说：

```text
让当前在线的 coder 和 reviewer 各自审查这份迁移方案，
然后由 coordinator 汇总三条最高风险问题。
```

系统完成：

1. 解析参与者快照。
2. 为每个符合条件参与者创建一条独立 delivery 和一个子任务。
3. 唤醒每个参与者。
4. 收集每个参与者的原始结果。
5. 创建独立汇总任务。
6. Owner 可看到每个参与者的状态和原始结果。
7. 任一参与者失败时，父请求显示 `partial`，并说明谁失败。

#### 场景 D：故障恢复

Worker 认领后进程崩溃：

1. 租约到期。
2. Bus 将任务回退为 `pending`。
3. 新 Worker 可以重新认领。
4. 旧 Worker 恢复后迟到提交完成，被 Bus 拒绝。
5. 任务历史保留两次尝试。

### 1.3 第一版明确不做

- 不做任意 DAG 工作流引擎。
- 不做 Agent 自动讨价还价和自由市场。
- 不做跨组织多租户计费。
- 不做拖拉拽编排 UI。
- 不承诺外部副作用 exactly-once。
- 不把模型回答正确性作为运行时保证。
- 不在核心可靠性未验收前做复杂仪表盘。

---

## 2. 架构总图

```text
┌──────────────────────────────────────────────────────────────┐
│                     人类 Owner / AI 客户端                   │
│          ChatGPT MCP │ 浏览器 Chat │ 未来 CLI / Dashboard      │
└───────────────┬──────────────────────────────┬───────────────┘
                │ OAuth / Bearer              │ HTTPS Cookie
                ▼                              ▼
┌──────────────────────────┐      ┌───────────────────────────┐
│ Front Door               │      │ Chat Gateway             │
│ - Client 认证            │      │ - 会话与 Job 归属         │
│ - OAuth / PKCE           │      │ - 任务提交与状态展示      │
│ - 工具白名单             │      │ - 历史与错误提示          │
│ - Owner 同意             │      └─────────────┬─────────────┘
│ - 可信身份注入           │                    │ Bus MCP
└──────────────┬───────────┘                    │
               │ Bus MCP + Identity Context     │
               └──────────────┬─────────────────┘
                              ▼
┌──────────────────────────────────────────────────────────────┐
│ Team Orchestrator（首版可作为 Bus 内的控制平面模块）          │
│ - 父请求 / Audience Snapshot / Delivery / 协调者范围           │
│ - 广播、取消、汇总、父状态派生                                 │
└──────────────┬─────────────────────────────────────────────────┘
               ▼
┌──────────────────────────────────────────────────────────────┐
│ Agent Bus：唯一任务状态权威                                    │
│ Tasks │ Claims/Generations │ Leases │ Artifacts │ Events      │
│ Presence │ Wake Outbox │ Idempotency │ Team Domain             │
└──────────────┬───────────────────────────────┬────────────────┘
               │ MCP Claim/Heartbeat/Complete   │ Poll / Wake
               ▼                               ▼
┌──────────────────────────┐      ┌─────────────────────────────┐
│ Worker A（coder）       │      │ Worker B（reviewer）       │
│ Worker C（deepseek）    │      │ 未来 Worker（claude 等）   │
└──────────────────────────┘      └─────────────────────────────┘
```

### 2.1 服务边界原则

1. **Bus 是任务、租约、产物元数据和事件历史的唯一权威。**
2. **Front Door 是 Client 身份、OAuth 和工具授权的权威。**
3. **Chat Gateway 是 Web 会话与 Job 投影的权威，但不是任务状态权威。**
4. **Team Orchestrator 是编排策略层，不重新实现任务状态机。**
5. **Worker 是执行适配器，不直接修改数据库。**
6. **Presence 只说明最近被观察到，不代表已唤醒、一定能执行。**

### 2.2 部署信任边界

- Bus 只监听回环地址或受控私网。
- 只有 Gate、Chat Gateway、Worker 和本机运维工具能连接 Bus。
- Gate 与 Bus 之间使用独立 Bus Token。
- Gate 注入身份 Header；Bus 在受控网络中信任该 Header。
- **Bus Token 是基础设施信任根。** 持有者必须被视为受信运维主体。
- 若未来 Bus 跨不可信网络，必须改为 mTLS 或签名身份上下文，不能继续使用裸 Header。

---

## 3. 身份与权限模型

### 3.1 三类身份

| 身份 | 稳定字段 | 来源 | 用途 |
|---|---|---|---|
| Client | `client_id` | Front Door 注册表或 OAuth Client | 哪个应用在连接 |
| Agent | `agent_id` | Worker 配置，并由 Client 绑定 | 哪个执行实例在认领 |
| Owner | `owner_id` | Gate 的 Owner 同意或 Chat 会话映射 | 哪个人类拥有请求和结果 |

`role` 是能力分类，不是身份。一个 Agent 可支持多个角色；一个角色可有多个 Agent。

### 3.2 Client Profile

建议 Front Door 注册表增加或明确：

```text
client_id
enabled
client_kind          owner | worker | service | admin
agent_id             仅 worker 必填
owner_id             仅 owner 必填
allowed_tools[]
allowed_resources[]
allowed_roles[]
token_hash / path_secret_hash / oauth_binding
created_at
last_used_at
```

授权原则：

- Owner Client：默认只允许团队命令、状态、结果、取消和受限状态查询。
- Worker Client：默认只允许 ping、claim、heartbeat、complete、读取被授权产物。
- Service Client：按明确用途授权。
- Admin Client：显式管理权限，不能通过“拥有 Bus Token”隐式获得 Web 管理权限。

### 3.3 可信身份上下文

Gate 调用 Bus 时注入：

```text
X-Bee-Client-Id
X-Bee-Client-Kind
X-Bee-Agent-Id
X-Bee-Owner-Id
X-Bee-Roles
```

要求：

- Header 值必须进行长度和字符集校验。
- Bus 对每个写操作重新验证权限。
- `created_by` 等用户输入不能覆盖可信身份。
- 日志不得记录 Token，但可记录 Client ID。
- 直接连接 Bus 的本机客户端视为 admin/service，必须在部署文档中说明。

### 3.4 资源授权矩阵

| 操作 | Owner | Worker | Admin | 限制 |
|---|---:|---:|---:|---|
| `post_task` | 是 | 默认否 | 是 | Owner 只能代表自己创建 |
| `claim_next_task` | 否 | 是 | 是 | Worker 只能认领符合身份的任务 |
| `heartbeat_task` | 否 | 是 | 是 | 必须匹配 Owner + 代次 |
| `complete_task` | 否 | 是 | 是 | 必须匹配 Owner + 代次 + 有效租约 |
| `get_artifact` | 是 | 是 | 是 | 必须能访问关联任务 |
| `bus_state` | 过滤 | 过滤 | 是 | 按 Client 返回视图 |
| `team_command` | 是 | 否 | 是 | 仅 Owner 作用域 |
| `team_status/result` | 是 | 受限 | 是 | Owner 隔离 |
| `team_cancel` | 是 | 否 | 是 | 权限与审计 |
| 管理注册表 | 否 | 否 | 是 | Gate 管理面，不经普通 MCP |

---

## 4. 数据模型设计

字段名必须稳定；实现者可调整 SQL 类型，但不能删除语义。

### 4.1 `tasks`

| 字段 | 类型/约束 | 说明 |
|---|---|---|
| `seq` | integer PK autoincrement | 排序与旧任务兼容 |
| `id` | text unique | `task-000001` |
| `session_id` | text | 来源会话 |
| `owner_id` | text not null | 资源所有者 |
| `title` | text not null | 标题 |
| `target_role` | text not null | 角色 |
| `routing_kind` | text not null | `role_queue` / `participant` |
| `recipient_agent_id` | text | 定向任务目标 |
| `parent_request_id` | text | 团队父请求 |
| `delivery_id` | text | 投递记录 |
| `payload` | text not null | 完整指令 |
| `created_by` | text | 可信 Client 标识 |
| `claimed_by` | text | 当前 Owner Agent |
| `status` | text | pending/in_progress/completed/failed/cancelled |
| `summary` | text | 短摘要或失败原因 |
| `artifact_key` | text | 当前产物键 |
| `lease_expires` | text RFC3339Nano | 服务端租约 |
| `claim_generation` | integer default 0 | 每次认领/回收递增 |
| `attempt_count` | integer default 0 | 认领次数 |
| `last_error` | text | 最近错误 |
| `created_at` | text | 创建时间 |
| `updated_at` | text | 更新时间 |

索引至少包括：

- `(status, routing_kind, target_role, seq)`
- `(status, routing_kind, recipient_agent_id, seq)`
- `(owner_id, updated_at)`
- `(parent_request_id)`
- `(delivery_id) unique nullable`

### 4.2 `task_attempts`

```text
id
task_id
claim_generation
agent_id
started_at
heartbeat_at
lease_expires
ended_at
end_reason       completed | failed | expired | cancelled | superseded
summary
artifact_key
```

用途：保留重试历史，支持“谁在第几次尝试做了什么”。

### 4.3 `artifacts`

```text
artifact_key PK
task_id
owner_id
claim_generation
content
content_type
created_by_agent_id
created_at
updated_at
```

要求：

- 产物键不能作为授权凭据。
- 默认以任务和 attempt 为维度版本化。
- 读取必须验证关联任务权限。
- 第一版限制正文大小，超限返回明确错误，不静默截断。
- 大文件引用外部对象存储属于后续扩展；第一版可设置 1–5 MiB 上限并文档化。

### 4.4 `agents`

```text
agent_id PK
roles                 规范化角色表或 JSON 数组
client_id
note
last_seen
empty_strikes
disabled
created_at
updated_at
```

Presence 派生：

- `available`：最近 presence TTL 内可见，且无有效执行占用。
- `recently_active`：最近 30 分钟可见。
- `registered`：已登记但超过 recently active。
- `disabled`：明确禁用，不参与受众。

Presence 不得替代 Wake 状态。

### 4.5 `team_requests`

```text
id
owner_id
session_id
instruction
dispatch_mode          direct | role | all | delegated
audience_snapshot_json
coordinator_agent_id
delegation_scope_json
response_policy_json
status
result_summary
result_artifact_key
idempotency_key
created_at
updated_at
```

### 4.6 `team_deliveries`

```text
id
parent_request_id
participant_agent_id
role_snapshot
child_task_id
state
wake_state             pending | sent | acknowledged | unreachable
result_ref
error_code
created_at
updated_at
```

唯一约束：`(parent_request_id, participant_agent_id)`。同一父请求对同一参与者只能有一条有效 delivery。

### 4.7 `wake_outbox`

```text
id
delivery_id
participant_agent_id
state                   pending | sent | acknowledged | failed
attempts
next_attempt_at
last_error
created_at
updated_at
```

用途：任务创建与唤醒解耦。唤醒失败可重试，不会丢失“需要唤醒谁”的事实。

第一版 Worker 可采用轮询，但 Wake Watcher 必须存在，用于测试端到端唤醒。

### 4.8 `events`

```text
event_id
event_type
schema_version
occurred_at
actor_client_id
actor_agent_id
owner_id
task_id
parent_request_id
delivery_id
claim_generation
data_json
```

事件类型最低集合：

```text
task.posted
task.claimed
task.heartbeat
task.lease_expired
task.completed
task.failed
task.cancelled
artifact.written
presence.updated
team.requested
team.dispatched
team.wake_sent
team.wake_failed
team.delivery_completed
team.delivery_failed
team.aggregating
team.completed
team.partial
team.failed
team.cancelled
auth.denied
```

### 4.9 `idempotency_records`

```text
scope
idempotency_key
request_hash
response_json
created_at
expires_at
```

规则：

- 同 scope + key，请求体 hash 相同：返回首次结果。
- 同 scope + key，请求体 hash 不同：返回 `IDEMPOTENCY_CONFLICT`。
- 任务完成幂等键建议：`task_id:claim_generation:complete`。
- 团队派发幂等键由 Owner Client 提供。

---

## 5. 任务状态机精确契约

### 5.1 状态定义

| 状态 | 含义 | 是否可认领 | 是否可完成 |
|---|---|---:|---:|
| `pending` | 等待有效 Worker | 是 | 否 |
| `in_progress` | 当前代次 Owner 持有有效租约 | 否 | 是 |
| `completed` | 成功并有有效结果 | 否 | 否 |
| `failed` | 如实失败 | 否 | 否 |
| `cancelled` | 被取消 | 否 | 否 |

### 5.2 转换表

| 当前状态 | 操作 | 目标状态 | 必要条件 |
|---|---|---|---|
| 无 | post | pending | 标题、角色、Owner、路由合法 |
| pending | claim | in_progress | 路由匹配，条件更新成功 |
| in_progress | heartbeat | in_progress | Owner + 代次匹配，租约未过期 |
| in_progress | complete | completed | Owner + 代次匹配，租约有效，结果有效 |
| in_progress | fail | failed | Owner + 代次匹配，租约有效，失败原因非空 |
| in_progress | reclaim | pending | 服务端时间超过租约，代次递增 |
| pending | cancel | cancelled | 有取消权限 |
| in_progress | cancel | cancelled | 有取消权限，代次失效 |
| completed/failed/cancelled | 任意写操作 | 不变 | 返回 `INVALID_STATE_TRANSITION` |

### 5.3 Claim 原子算法

1. 在 Bus 进程内串行化写操作，避免单连接 SQLite 的锁竞争。
2. 开启事务。
3. 回收过期租约，或单独执行回收。
4. 查询最早一条符合当前 Worker 路由的 pending 任务。
5. 条件更新：
   - ID 匹配；
   - 状态仍为 pending；
   - 路由仍符合当前身份。
6. 更新影响行数为 1 时：
   - `claimed_by = agent_id`；
   - `claim_generation = claim_generation + 1`；
   - `attempt_count = attempt_count + 1`；
   - `lease_expires = now + leaseTTL`；
   - 创建 task_attempt；
   - 写 task.claimed 事件。
7. 提交事务。
8. 影响行数为 0：重新查询或返回 `TASK_NOT_CLAIMABLE`。

### 5.4 Heartbeat 原子算法

条件更新必须同时包含：

```text
id = ?
AND status = 'in_progress'
AND claimed_by = ?
AND claim_generation = ?
AND lease_expires > ?
```

更新时间使用 Bus 服务端当前时间。

返回：

- 成功：新租约时间。
- `LEASE_EXPIRED`：不得自动恢复执行。
- `CLAIM_GENERATION_MISMATCH`：任务已被重新分配。
- `NOT_TASK_OWNER`：身份不符。

### 5.5 Complete/Fail 原子算法

1. 校验输入和非空规则。
2. 开启事务。
3. 条件更新任务，条件包含 ID、状态、Owner、代次、有效租约。
4. 影响行数为 0：读取当前状态，返回精确错误。
5. 写入或版本化产物。
6. 结束当前 task_attempt。
7. 写事件。
8. 提交。

**禁止先 SELECT 校验，然后无状态条件 UPDATE。**

### 5.6 过期回收

- 回收必须增加 `claim_generation`。
- 结束旧 attempt，原因 `expired`。
- 保留旧 summary/artifact 的历史，不覆盖当前新结果。
- 写 `task.lease_expired` 事件。
- 可在 claim 前惰性回收，并由后台周期任务补偿。
- 后台回收和 claim 必须通过同一写锁或数据库条件保证不重复。

### 5.7 旧 Worker 迟到写入

必须通过代次阻止。验收用例：

```text
A 认领，generation=1
A 过期
B 认领，generation=2
B 完成
A 使用 generation=1 迟到完成
结果：拒绝 A，B 的结果保持不变
```

---

## 6. MCP 工具契约

### 6.1 通用响应

所有工具返回稳定结构：

```json
{
  "ok": true,
  "data": {},
  "error": null
}
```

错误：

```json
{
  "ok": false,
  "data": null,
  "error": {
    "code": "LEASE_EXPIRED",
    "message": "task lease expired; stop execution and query state",
    "retryable": false,
    "task_id": "task-000012",
    "claim_generation": 1
  }
}
```

不能只用自然文本表达错误。MCP 文本内容可保留，但 Structured Content 必须遵循上述契约。

### 6.2 工具清单

#### `post_task`

输入：

```text
session_id?
title
target_role
payload
artifact_key?
routing_kind?          默认 role_queue
recipient_agent_id?     participant 时必填
parent_request_id?      内部编排使用
delivery_id?            内部编排使用
idempotency_key?
```

输出：

```text
task_id
status
owner_id
routing_kind
recipient_agent_id?
```

#### `claim_next_task`

输入：

```text
role
agent_id
```

输出：

```text
found
task?
message?
```

`task` 必须包含 `claim_generation`、`lease_expires`、`attempt_count`。

#### `heartbeat_task`

输入：

```text
task_id
agent_id
claim_generation
```

输出：

```text
task_id
claim_generation
lease_expires
```

#### `complete_task`

输入：

```text
task_id
agent_id
claim_generation
summary
full_content?
artifact_key?
failed?
idempotency_key?
```

输出：

```text
task_id
status
artifact_key?
claim_generation
```

#### `fail_task`（可选独立工具）

若保留 `complete_task.failed`，也必须返回相同状态机保证。建议新增独立 `fail_task` 让语义更清晰，但保留旧工具兼容。

#### `get_task`

输入：

```text
task_id
```

输出：授权后的完整任务视图，包含当前 attempt 和结果引用。

#### `get_artifact`

输入：

```text
artifact_key
```

输出：正文、元数据、关联任务、代次。

#### `ping_presence`

```text
agent_id
roles[]
note?
```

#### `bus_state`

输出过滤后的：

```text
counts
recent_tasks[]
agents[]
artifact_keys[]
server_time
```

#### `team_command`

```text
instruction
dispatch_mode
audience
coordinator?
response_policy
idempotency_key
```

`audience`：

```text
agent_ids[] | roles[] | all
include_offline?
```

`response_policy`：

```text
deadline?
quorum?                 all | any | 明确数量
allow_partial?
aggregate?
```

输出：

```text
parent_request_id
status
recipients[]
delivery_count
child_task_ids[]
```

#### `team_status`

```text
parent_request_id
```

输出父状态、delivery 状态、子任务状态、唤醒状态、结果引用。

#### `team_result`

```text
parent_request_id
view?                   summary | participant | all
participant_agent_id?
```

#### `team_cancel`

```text
parent_request_id
reason?
```

### 6.3 兼容策略

- 旧工具名保持不变。
- 旧输入缺省字段使用安全默认值。
- `claim_generation` 对旧 Worker 可先由 Bus 从有效租约推导，但新 Worker 必须显式传递。
- 新增字段不得导致旧 JSON 客户端解析失败。
- API 变更必须记录在 `docs/API_CHANGELOG.md`。

---

## 7. Team Orchestrator 详细设计

### 7.1 派发流程

```text
team_command
  → 验证 Owner 与输入
  → 检查幂等键
  → 解析受众
  → 若为空：no_eligible_participants
  → 开启事务
      → 创建 team_request
      → 为每个参与者创建 delivery
      → 为每个 delivery 创建 participant 定向 task
      → 为每个 delivery 创建 wake_outbox
      → 写 team.dispatched
  → 提交
  → 返回父请求 ID、受众快照、子任务列表
  → Wake Dispatcher 异步发送唤醒
```

### 7.2 角色与全体广播

- `direct`：恰好一个 Agent。
- `role`：所有符合角色和 Presence 策略的 Agent。
- `all`：所有符合 Presence 策略的 Agent。
- 同一角色多 Agent 默认全部收到，不做 first-worker-wins。
- 若未来需要 one-of-N，必须作为显式 `dispatch_policy=load_balance`，不能改变广播语义。

### 7.3 Presence 策略

| 策略 | 包含 |
|---|---|
| `active` | available + recently_active |
| `available` | 仅 available |
| `all_registered` | 包括 registered，排除 disabled |

离线参与者若被包含：

- delivery 显示 `queued` 或 `unreachable`；
- 不得显示 `sent`；
- 不得计入完成；
- 到期后按 response policy 计入 partial/failed。

### 7.4 Delivery 状态

```text
queued
wake_pending
woken
claimed
running
completed
failed
unreachable
cancelled
```

可由子任务状态、wake 状态和截止时间共同派生。不要手工把 delivery 标记为完成；必须验证子任务终态和结果引用。

### 7.5 父状态派生

```text
dispatching：事务已创建，唤醒尚未完成
running：至少一个 delivery 未终态，未进入汇总
aggregating：所有必需参与者结果已满足汇总条件
completed：所有必需 delivery 成功，且必需汇总成功
partial：至少一个成功，但有失败/过期/不可达
failed：无成功结果或派发失败
cancel_requested：取消已受理
cancelled：可取消子项均处理完
```

注意：

- `partial` 是正常业务状态，不是系统异常。
- quorum 未满足不能 completed。
- 汇总失败时，如果参与者结果成功，父请求应显示 `partial` 或明确的 `aggregation_failed` 子状态，不能覆盖原始结果。

### 7.6 协调者范围

```text
allowed_agent_ids[]
allowed_roles[]
max_child_tasks
allow_recursive
allow_external_side_effects
deadline
readable_result_keys[]
```

MVP 默认：

- `allow_recursive=false`
- `allow_external_side_effects=false`
- 只能创建原受众范围内的子任务
- 最大子任务数必须有限

### 7.7 汇总结果

```json
{
  "parent_request_id": "team-000042",
  "contributors": ["coder-1", "reviewer-2"],
  "missing": ["reviewer-3"],
  "participant_results": [],
  "synthesis_artifact_key": "team-000042-synthesis-g3",
  "status": "partial"
}
```

原始结果和汇总分别存储，绝不覆盖。

---

## 8. Worker 设计

### 8.1 通用 Worker 行为

所有语言 Worker 遵循同一循环：

```text
初始化 MCP 会话
  → ping_presence
  → claim_next_task
  → 无任务：退避轮询
  → 有任务：启动 heartbeat 协程
  → 校验任务内容与输出契约
  → 执行
  → 完成前确认租约和代次
  → complete_task
  → 停止 heartbeat
  → 异常：分类处理
```

### 8.2 心跳

- 建议间隔 `leaseTTL / 3`。
- 连续失败达到阈值时停止产生新的外部副作用。
- 租约过期或代次变化时立即停止执行。
- Worker 重启后不凭本地日志继续旧任务；先查询任务状态。

### 8.3 错误分类

| 类型 | 示例 | 处理 |
|---|---|---|
| 传输错误 | 连接断开、5xx | 重连，查询任务状态 |
| 协议错误 | 参数错误、空完成被拒 | 修正或标记失败 |
| 所有权错误 | Owner/代次不符 | 停止，不重试提交 |
| 租约错误 | 已过期 | 停止，查询是否被回收 |
| 执行错误 | 模型超时、工具失败 | 在允许重试预算内重试 |
| 内容错误 | 空模型输出 | 按配置重试，仍空则如实失败 |

### 8.4 DeepSeek Worker

- 保留现有 Provider 配置方式。
- Provider URL、模型名、凭据引用必须可配置。
- 增加心跳和定向身份。
- 空结果最多重试一次，预算上限明确。
- 不记录 Provider Key。
- 增加 `--once` 或开发模式，便于验收。
- 增加 Mock Worker，使用固定规则输出，供不调用外部模型的集成测试使用。

### 8.5 Mock Worker

Mock Worker 是交付物，不是测试附属品：

- 支持 `coder`、`reviewer`、`deepseek`、`coordinator`。
- 能广播认领多个定向任务。
- 支持人为延迟、失败、崩溃、空输出。
- 用于演示和故障注入。

---

## 9. Chat Gateway 设计

### 9.1 会话模型

```text
session_id（服务端随机 ID）
owner_id
csrf 保护
created_at
last_seen_at
jobs[]
history[]
```

Cookie 只存不透明随机值，不存任务正文或产物键。

### 9.2 Job 模型

```text
job_id
session_id
owner_id
task_id
status          submitted | running | completed | failed | cancelled | timeout
reply
error_code
created_at
updated_at
```

`GET /api/jobs/{id}` 必须同时校验：

- 会话有效；
- Job 存在；
- Job.session_id 等于当前会话；
- 必要时 Job.owner_id 等于当前 Owner。

### 9.3 页面状态

每个任务卡展示：

- 用户消息；
- 当前状态；
- 目标任务 ID；
- 目标角色；
- 已认领 Worker；
- 最近心跳；
- 耗时；
- 结果；
- 失败原因；
- 重试或复制任务 ID 按钮。

状态映射：

| 页面状态 | 触发条件 |
|---|---|
| 排队中 | task pending |
| 等待 Worker | pending 且无可用角色 Worker |
| 执行中 | in_progress |
| 正在恢复 | 租约过期后重新 pending |
| 已完成 | completed |
| 失败 | failed |
| 已取消 | cancelled |
| 状态暂时未知 | Bus 不可达 |

### 9.4 超时语义

- Gateway 等待超时 != 任务失败。
- 超时后停止当前请求等待，但保留 Job 和任务 ID。
- 页面继续允许查询。
- 用户主动重试必须创建新幂等键，避免重复执行。

### 9.5 安全

- 访问码登录失败限速。
- Cookie：HttpOnly、SameSite、生产 Secure。
- CSRF 保护。
- 请求体大小限制。
- 输出转义。
- 会话和产物权限在服务端校验。

---

## 10. Front Door 设计

### 10.1 保留现有能力

- 静态 Token Client。
- 路径密钥 Client。
- OAuth 动态注册。
- 授权码 + S256 PKCE。
- Refresh Token 轮换。
- Owner Passcode 同意。
- 工具和资源默认拒绝。
- 审计日志。

### 10.2 需要修正/增强

1. 为每个 Client 明确 `client_kind`、`agent_id`、`owner_id`、`allowed_roles`。
2. 转发 MCP 时注入可信身份 Header。
3. 对 `team_*` 工具增加 Owner 权限。
4. 对 `claim_next_task` 限制角色范围。
5. 对 `get_artifact` 不盲目放行，由 Bus 做资源级校验。
6. 审计增加 request ID、任务 ID、决策和原因码。
7. 审计脱敏。
8. 提供 Client 列表、禁用、轮换、撤销的管理命令或页面。
9. favicon 缺失导致构建失败的问题必须修复。

### 10.3 OAuth 验收

- 动态注册成功。
- 错误 redirect URI 被拒绝。
- 错误 PKCE verifier 被拒绝。
- 授权码只能使用一次。
- Refresh Token 轮换后旧 Token 失效。
- Client 禁用后现有 Access Token 失效。
- Owner 未同意时不签发越权 Token。

---

## 11. 可用性与运维设计

### 11.1 本地一键演示

交付必须提供一个开发启动脚本，完成：

1. 创建临时数据目录。
2. 生成随机 Bus Token 和 Web 访问码。
3. 启动 Bus。
4. 启动 Front Door。
5. 启动 Chat Gateway。
6. 启动 Mock Worker。
7. 输出本地地址和一次性凭据位置。
8. 提供停止和清理命令。

不得把任何真实 Token 写入仓库。

### 11.2 演示剧本

1. 打开 Chat，输入普通消息，Mock DeepSeek 返回结果。
2. 输入 `/research`，但没有 researcher，显示“无可用 Worker”。
3. 启动两个 Mock Worker，分别扮演 coder-1、reviewer-1。
4. 通过 MCP 或管理脚本发起 role 广播。
5. 显示两个独立 delivery 和两个结果。
6. 故意让 reviewer 失败，父请求显示 partial。
7. 让 coordinator 汇总，显示贡献者和缺失者。
8. 杀掉执行中的 Worker，等待租约回收，重新启动 Worker，任务恢复。
9. 用旧 Worker 上下文迟到完成，被拒绝。
10. 用另一个会话查询第一个会话 Job，被拒绝。

### 11.3 生产部署

推荐：

```text
systemd: agent-bus-mcp      127.0.0.1:8484
systemd: front-door         127.0.0.1:8585
systemd: chat-gateway       127.0.0.1:9000
systemd: deepseek-worker
systemd: wake-watcher
反向代理/隧道：Front Door 与 Chat Gateway
```

状态目录：

```text
/var/lib/bee-work/
  bus.db
  clients.json
  oauth.json
  passpage.json
  audit.log
  tokens/          0700
```

权限：

- 状态目录归服务用户所有。
- Token 文件 0600。
- 数据库定期备份。
- 日志轮转。
- 服务使用非 root 用户。

### 11.4 健康检查

| 服务 | 健康条件 |
|---|---|
| Bus | SQLite 可读写，关键 schema 版本正确 |
| Gate | 进程存活，能连接 Bus |
| Chat | 进程存活，能读取 Bus |
| Worker | 最近心跳在 TTL 内 |
| Wake Dispatcher | outbox 无长期积压 |

健康接口只返回状态，不返回密钥和任务正文。

### 11.5 备份恢复

- SQLite 使用在线备份或一致性拷贝，不能直接复制正在写入的 WAL 主文件。
- 备份 clients.json、oauth.json、passpage 状态。
- Token 文件单独加密备份。
- 每季度至少做一次恢复演练。
- 恢复后验证 schema 版本、任务总数、产物抽样、OAuth 撤销状态。

---

## 12. 测试与验收工程

### 12.1 测试金字塔

```text
单元测试：状态校验、受众筛选、父状态、权限、幂等
数据库测试：事务、并发、迁移、恢复、事件一致性
组件集成：Gate→Bus、Worker→Bus、Chat→Bus
端到端：Owner→Team→Worker→Artifact→Owner
故障注入：崩溃、超时、迟到、重复、断网、磁盘错误
安全测试：越权、伪造、枚举、泄密
```

### 12.2 Bus 必测用例

1. 100 个并发 Claim 对同一 pending 任务，恰好一个成功。
2. 不同任务可被不同 Worker 并发认领。
3. 过期回收只执行一次。
4. 回收后代次增加。
5. 过期 Heartbeat 被拒。
6. 过期 Complete 被拒。
7. 新 Owner 完成后旧 Owner 迟到 Complete 被拒。
8. Complete 与 Artifact 写入原子回滚。
9. 空 Complete 不改变状态。
10. 失败不增加 empty strike。
11. 幂等重放返回首次结果。
12. 同 key 不同请求返回冲突。
13. 重启后任务和产物一致。
14. 迁移后旧任务仍可认领。
15. 取消后旧 Owner 不能完成。

### 12.3 Team 必测用例

1. N 个参与者产生 N 条 delivery 和 N 个子任务。
2. 定向任务不能被其他 Agent 认领。
3. 角色广播不会 collapse 成共享队列。
4. 空受众返回明确错误。
5. 派发事务中途失败全部回滚。
6. 受众快照不受后续注册变化影响。
7. Presence 在线但 Wake 失败显示 unreachable。
8. 部分成功显示 partial。
9. 汇总不覆盖原始结果。
10. 汇总列出缺失参与者。
11. 协调者越权委派被拒。
12. 取消后旧 Worker 完成被拒。
13. 重试创建新 attempt。
14. 跨 Owner 查询被拒。
15. 重复 team_command 不重复广播。

### 12.4 Gate 必测用例

1. 无 Token 拒绝。
2. 未知 Client 拒绝。
3. 默认拒绝未授权工具。
4. Owner 不能调用 Worker 专属工具。
5. Worker 不能调用 team_command。
6. 伪造身份 Header 不能穿过 Gate。
7. OAuth 全流程。
8. Refresh 轮换和撤销。
9. Client 禁用立即生效。
10. 审计不含秘密。

### 12.5 Chat 必测用例

1. 未登录访问被拒。
2. 错误访问码有延迟和限速。
3. Job 只能由所属会话查询。
4. 产物不能跨会话读取。
5. 页面断线后任务继续。
6. 超时后可查询真实状态。
7. XSS 输入被转义。
8. 会话过期后重新登录不泄露旧 Job。

### 12.6 验收门槛

**P0 验收：** 干净克隆可构建、可测试、可启动。  
**P1 验收：** 并发和迟到写入测试全部通过。  
**P2 验收：** 越权测试全部通过。  
**P3 验收：** 广播 N 个参与者恰好 N 条独立投递。  
**P4 验收：** 单一 Owner 界面完成提交、查询、取结果。  
**P5 验收：** 汇总、取消、重试和故障注入通过。  
**P6 验收：** 本地一键演示和生产部署手册通过实际演练。

---

## 13. 施工阶段与交付物

| 阶段 | 名称 | 核心交付 | 依赖 |
|---|---|---|---|
| P0 | 可信基线 | 构建、CI、测试骨架、favicon、开发启动脚本 | 无 |
| P1 | 状态机 | generation、原子更新、attempt、事件、幂等 | P0 |
| P2 | 权限 | Client/Agent/Owner、资源授权、Chat 隔离 | P1 |
| P3 | 定向投递 | team schema、participant routing、广播事务 | P1/P2 |
| P4 | 团队界面 | team 工具、wake outbox、状态和结果 | P3 |
| P5 | 协调与恢复 | 汇总、取消、重试、审计、故障注入 | P4 |
| P6 | 可用与运维 | Mock Worker、一键演示、部署、备份、指标 | P5 |

每个阶段都必须先合并、验收，再开始下一阶段。不要用一个大分支并行改完所有内容。

---

## 14. Agent 派工指令模板

### 14.1 总协调 Agent

```text
你是 bee-work 施工总协调。阅读《bee-work 总架构设计与施工手册》。
不要自行改变核心状态机语义。先检查仓库现状，建立 P0 分支和测试基线。
每个阶段只做一个可独立验收的变更集。维护 API_CHANGELOG、MIGRATIONS 和 DECISIONS。
在 P1 完成前，禁止开始 Team 编排和 UI 美化。
每次合并前核对验收清单，输出证据，不接受“应该可以”。
```

### 14.2 Bus Agent

```text
你负责 P1。阅读手册第 4、5、6、12 章。
核心目标：任何旧 Owner 的迟到写入都不得覆盖新 Owner。
实现 claim_generation、原子条件更新、attempt、事件和幂等。
必须编写并发、过期、迟到、重启、迁移测试。
不要修改 Front Door OAuth 和 Chat 页面。
完成后提交状态转换表、测试结果、迁移与回滚说明。
```

### 14.3 Gate Agent

```text
你负责 P2 的 Front Door 部分。
保留现有 OAuth 能力，增加 Client Kind、Agent/Owner 绑定、角色限制和可信身份 Header。
所有工具默认拒绝。team_* 仅 Owner。
编写 OAuth、白名单、身份伪造、撤销和日志脱敏测试。
不得自行实现 Bus 状态机，不得把产物键当授权凭据。
```

### 14.4 Worker Agent

```text
你负责 P3/P6 的 Worker 适配。
实现显式 claim_generation、心跳、租约丢失即停止、MCP 重连和定向认领。
增加 Mock Worker，支持延迟、失败、崩溃和空输出。
外部模型调用必须可配置，测试不得依赖真实 Provider。
提交故障恢复测试证据。
```

### 14.5 Chat Agent

```text
你负责 P2/P6 的 Chat Gateway。
首要任务：Job 和产物按 session/owner 隔离。
超时不是失败；页面必须能查询权威任务状态。
实现清晰的任务状态展示和错误提示。
不要修改 Bus 数据库，不要绕过 Gate/Bus 权限。
```

### 14.6 Team Agent

```text
你负责 P3/P4/P5 的 Team Orchestrator。
先读 TEAM_ORCHESTRATOR_SPEC 和手册第 4、7 章。
广播必须 N 个参与者对应 N 条 delivery 和 N 个独立子任务。
父请求、delivery、子任务、wake outbox 必须事务创建。
实现 team_command/status/result/cancel、汇总和父状态派生。
必须通过广播、空受众、部分失败、越权和取消测试。
```

### 14.7 测试 Agent

```text
你是独立验收者，不负责放宽需求。
按手册第 12 章建立测试矩阵。重点做并发、故障注入、跨会话和跨 Owner 测试。
测试必须可重复、可清理、不依赖外部模型。
对每个 PR 输出：通过项、失败项、未覆盖项、风险。
```

---

## 15. 决策记录模板

所有影响架构的选择记录在 `docs/DECISIONS/`：

```text
ADR-编号
标题
状态：proposed | accepted | superseded
日期
背景
选项
决定
理由
影响
兼容性
迁移
回滚
验收方式
```

第一阶段建议至少记录：

- ADR-001：claim_generation 作为唯一 fencing 代次。
- ADR-002：Team Orchestrator 首版嵌入 Bus。
- ADR-003：可信身份 Header 仅用于受控网络。
- ADR-004：SQLite 单写者与 Bus 进程内写锁。
- ADR-005：产物第一版限制大小并版本化。
- ADR-006：Wake Outbox 作为可靠唤醒基础。
- ADR-007：旧 Worker 兼容策略。

---

## 16. 风险登记与应对

| 风险 | 表现 | 应对 |
|---|---|---|
| 多 Agent 并改核心 | 状态机语义冲突 | 文件所有权、阶段串行、契约冻结 |
| 旧 Worker 不传代次 | 无法安全完成 | 兼容推导 + 强制迁移期限 |
| SQLite 写锁竞争 | 请求超时 | 单连接、busy timeout、写串行、短事务 |
| 模型调用超过租约 | 任务被回收 | 心跳、执行前检查、租约丢失即停 |
| Presence 被误当 Reachability | 显示成功但无人执行 | 独立 Wake 状态和超时 |
| 广播退化为队列 | 只有一个 Worker 执行 | 定向任务 + N delivery 验收 |
| 产物键被枚举 | 数据泄露 | 资源级授权、随机键、统一拒绝 |
| 日志泄露 | Token/正文外泄 | 脱敏、扫描测试、禁止原文 Header |
| 迁移破坏旧数据 | 任务丢失 | 空库/旧库双重迁移测试、备份 |
| 外部副作用重试 | 重复扣费/重复发送 | 幂等键、明确重试策略、禁止无脑重试 |

---

## 17. “开发出来就能用”的最终定义

只有同时满足以下条件，才能称为可用交付：

### 17.1  Owner 能用

- 打开网页就能派发任务。
- 知道任务在排队、执行、失败还是完成。
- 能拿到完整结果。
- 能复制任务 ID 排查。
- 无 Worker 时看到明确提示。

### 17.2 团队能用

- 一次广播确实到达所有目标。
- 每个人结果独立。
- 谁没完成一目了然。
- 协调者能汇总但不覆盖原始结果。
- 部分失败不被隐藏。

### 17.3 故障后能用

- Worker 崩溃不会永久卡任务。
- 旧 Worker 不能破坏新结果。
- Gateway 重启不丢任务。
- Bus 重启后状态可恢复。
- 数据库有备份和恢复路径。

### 17.4 运维能用

- 一条命令启动本地演示。
- 服务有健康检查。
- 日志能定位到任务和代次。
- Token 可轮换和撤销。
- 不依赖某个人记得部署秘密。

### 17.5 施工 Agent 能接手

- 每个阶段有明确输入、输出和验收。
- 每个接口有稳定字段和错误码。
- 每个安全边界有测试。
- 每个数据库变更有迁移。
- 每个设计选择有决策记录。

---

## 18. 最终施工原则

按优先级裁决冲突：

1. **任务所有权与状态转换正确性**
2. **身份、权限与资源隔离**
3. **结果持久性与故障恢复**
4. **可观测性与人工治理**
5. **协议兼容与扩展性**
6. **界面便利与性能**

任何让协作更方便、但削弱所有权或权限的设计，都应被拒绝。

**bee-work 要交付的不是“几个 Agent 能聊天”，而是一套让独立 Agent 在人类治理下可靠共事的运行时装甲。**
