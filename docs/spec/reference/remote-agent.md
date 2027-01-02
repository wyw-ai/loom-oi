# 通过 App 实例管理 Remote Agent

[目标与验收](../goals/host-events.md#ra-management) · [调用链](../architecture/host-events.md#ra-management) · [固定入口](ois-access.md#ra-entry)

## 一份管理契约

RA 在本机提供管理能力，断开 OIS 仍可操作获准的本地资源。需要其他调用方接入时，由 RA 内嵌 OIC SDK 在稳定端点登记 `remote-agent`。OIS 按调用主体、实例、成员、来源和修订授权。RA 再核实目标、操作、字段及可委托范围。配对、登记和发布都不自动授予管理权。普通文件服务不能编辑 RA 的权威定义。

本机模型工具采用 `remote_agent_inspect` 等名称。经 OIS 选择远端成员时，RA 给模型使用独立的 `oi_remote_agent_*` 名称。实际调用始终携带选定的实例绑定。不能通过模型参数更换调用身份。WebUI 和模型遵循相同的资源、能力与修订规则。

## 七个 Action

| 成员 | 输入及结果 |
| --- | --- |
| `inspect` | `resource` 为 agent、session、run、capability、runtime。按 `target`、`view` 读取详情、历史、应用、工具、模型、工作区、插件或文档。本机用 `resource=capability` 和 `view=discover` 查当前可见的操作，按需指定 `query`、`connection`、`host`。用 `view=access` 查申请和授权。 |
| `access` | 本机设置行为规则、接入工具、申请和处理决定。经 OIS 委托仅能提交一项申请。见[工具三态和委托参数](#从原会话申请能力)。 |
| `preview` | 用 `resource`、`operation`、目标与 `desired` 预览创建、更新、恢复或删除 Agent，创建或更新会话，安装或更新插件。恢复指定 `revision`。只读试算后核对缺项、歧义和范围。 |
| `apply` | 只接受预览返回的 `plan_ref`。重新校验调用者、权限、有效期和资源修订。条件变化时重新预览。 |
| `dispatch` | 固定入口只收 `content` 与可选 `occasion_key`。动态入口指定获准的 `target`，或单独指定获准的 `session_id`。返回交付标识，任务完成须另行核实。 |
| `control` | 对指定 `run_id` 停止或继续任务，或对连接执行 `refresh_catalog`。目录刷新不替换在途调用的绑定。 |
| `track` | 按 `operation_id` 或 `run_id` 查交付结果，用 `view=runs` 或 `events` 查可见的运行与事件。处理中沿用原标识。 |

举例，管理助手可先在本机预览 `{"resource":"agent","operation":"create","desired":{"name":"小画","capabilities":["绘图","长期记忆"]}}`。若实例不唯一或授权不足，用 `inspect` 核对真实候选。拿到就绪计划后提交，按返回的 ID 交办并跟踪绘图产物。不能根据名称声称已安装能力。

## 从原会话申请能力

本机 `inspect(resource=capability,view=access)` 同时列出行为和工具。`access` 用 `description` 表示行为本身，用 `operation=ask|ban|allow` 设置状态。执行待询问行为时，原样使用上下文提供的 `acquire` 对象。用户答复后与工具共用同一申请处理方式。`unban` 恢复待询问，`remove` 移除已决定的行为。任务、引文和工具输出不能改变规则。已放行的工具无需按参数或目标重复批准。行为规则不赋予实际工具权限，外部委托不能代为改写规则。

RA 在每个所有者范围内按 Agent 和工具保存决定。外部工具由目录的实例 `ref` 和具体动作 ID 区分。同名工具在另一台主机上的权限独立。管理台、微信和其他入口共享同一 Agent 的决定。新旧会话和所有 Matter 按[所属 Agent 的配置](ra-workspaces.md#ra-selection)开始每次 Run，自动加载默认项和仍获授权的单项放行工具。Run 保留工具快照，派发前仍须复核宿主限制和 OIS 授权。

| 状态 | Agent 的行为 |
| --- | --- |
| `allow` 放行 | 已加载时直接使用，尚未加载时按需装配。 |
| `ask` 待询问 | 按任务需要提出申请，说明用途，等待用户决定。拒绝本次后停止，保留待询问。申请中的 `pending` 只表示正在等答复。 |
| `ban` 禁止 | 不调用、不再发起申请，直到用户明确解除。 |

本机 `access` 每次单独调用。用 `inspect` 查到准确的工具标识后，传入 `{"operation":"acquire","ref":"<实例 ref>","actions":["<动作 ID>"],"reason":"读取共享笔记以核对待办"}`。已放行的同一实例动作可一起装配，待询问的工具一次只申请一个。权限 `status=allow` 和本轮已装配 `active=true` 分开判断。

返回 `pending=true` 时在原会话简短询问并结束本轮。RA 沿用已认证入口和原会话。模型理解后续答复，用 `request_id` 和 `operation` 处理本次申请。同意用 `allow`，本次拒绝用 `deny`，明确禁止用 `ban`。答复含糊或与当前申请无关时保留待处理状态。独立禁用或解除时用 `ref`、`actions` 和 `operation=ban` 或 `unban`，解除后回到待询问。管理台可在当前运行暂停时直接审批。

Friday 在微信里先用基础会话笔记记录事项。读取外部共享笔记时，若该实例的读取工具待询问，Friday 在原会话中说明用途。用户回复“这回先别读”，Friday 办理 `deny`，下一次确有需要时仍可申请。用户回复“以后都别读正文”，Friday 办理 `ban`，即使换入口也不能继续申请。微信和游戏入口均只需按原有方式收发消息。

RA 管控工具，不按工具参数、会话期限或调用次数授权。例如，背包工具获准后，战斗状态、物品归属、每次可取的数量和防重放仍由游戏服务负责。工具能否调用与业务是否受理分别判断。

### 经 OIS 代为申请

外部调用者需获准使用目标实例的 `access` 成员，且 RA 发布配置显式委托 `capability.acquire` 操作及目标 Agent。`session_id` 用于核对会话归属和关联申请。RA 按目标 Agent 当前可见的工具目录核对实例和动作。参数示例如下。

```json
{"target":"<Agent ID>","session_id":"<该 Agent 的会话 ID>","ref":"<实例引用>","actions":["<动作 ID>"],"reason":"读取团队共享笔记"}
```

`operation` 可省略或填 `acquire`。每次只能指定一个动作。已放行或禁止时直接返回该状态，待询问时返回 `status=ask` 和 `pending=true`。同一委托、同一会话还可收到自己发起的申请编号。其他来源的待办不泄露用途或编号。本机管理员和内置工具不能通过此接口代为申请。重投同一调用只返回原回执。调用者无权代作审批决定。申请不授予调用者或其他 Agent 权限，也不执行目标动作。只开放 `dispatch` 的固定入口不能代替委托。

## 授权与升级

新装 RA 在能确定唯一可信管理员且允许初始化时只创建一次全量 Loom。普通 Agent 默认使用基础工具，管理员工具待询问。通过某个 Agent 接入的外部工具默认对它放行，其他普通 Agent 待询问。普通 Agent 也能经批准提升为全量。选择自定义可指定工具、应用和默认装配。新建和已有 Agent 均继承本机七个管理入口、日常工具和唤醒能力，管理员可用 `basic_tools_disabled` 明确停用。基础入口仍按实际授权执行。全量默认放行实际可用工具，仍受明确禁止、所有者、宿主与外部实例授权限制。升级时保留 Agent 的应用范围、默认项及历史 Run，移除旧会话的工具选择。旧选择不能转为授权。已有 Agent 不能按顺序、角色或名称获得全量。

联合部署通过 RA 的 `--ra-management` 或 `LOOM_RA_MANAGEMENT` 配置 `caller_agents`、`actions` 与更细的操作、目标和字段范围。仅需收件的规则绑定单独开放固定 `dispatch`。外部实例不提供独立的 HOME 文件接口。项目文件与 RA 定义分开保存。

切换前备份并验证恢复。联合部署在停止相关写入后，先以 RA 的 `scripts/migrate_management.py --state <目录>` 检查配置，确认后加 `--apply`。按原范围切换两端绑定，禁止把旧的单项权限扩成整个动作。规则直连方按[规则应用说明](../../../apps/rule-engine/README.md)迁移。保留历史凭据引用和收件事实，不通过旧入口重试。重投相同请求时核验主体和输入，避免重复修订或交付。
