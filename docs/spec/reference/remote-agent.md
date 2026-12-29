# 通过 App 实例管理 Remote Agent

[目标与验收](../goals/host-events.md#ra-management) · [调用链](../architecture/host-events.md#ra-management) · [固定入口](ois-access.md#ra-entry)

## 一份管理契约

RA 在本机提供管理能力，断开 OIS 仍可操作获准的本地资源。需要其他调用方接入时，由 RA 内嵌 OIC SDK 在稳定端点登记 `remote-agent`。OIS 按调用主体、实例、成员、来源和修订授权。RA 再核实目标、操作、字段及可委托范围。配对、登记和发布都不自动授予管理权。普通文件服务不能编辑 RA 的权威定义。

本机模型工具采用 `remote_agent_inspect` 等名称。经 OIS 选择远端成员时，RA 给模型使用独立的 `oi_remote_agent_*` 名称。实际调用始终携带选定的实例绑定。不能通过模型参数更换调用身份。WebUI 和模型遵循相同的资源、能力与修订规则。

## 六个 Action

| 成员 | 输入及结果 |
| --- | --- |
| `inspect` | `resource` 为 agent、session、run、capability、runtime。按 `target`、`view` 读取详情、历史、应用、工具、模型、工作区、插件或文档。按需查询和翻页。 |
| `preview` | 用 `resource`、`operation`、目标与 `desired` 预览创建、更新、恢复或删除 Agent，创建或更新会话，安装或更新插件。恢复指定 `revision`。只读试算后核对缺项、歧义和范围。 |
| `apply` | 只接受预览返回的 `plan_ref`。重新校验调用者、权限、有效期和资源修订。条件变化时重新预览。 |
| `dispatch` | 固定入口只收 `content` 与可选 `occasion_key`。动态入口指定获准的 `target`，或单独指定获准的 `session_id`。返回交付标识，任务完成须另行核实。 |
| `control` | 对指定 `run_id` 停止或继续任务，或对连接执行 `refresh_catalog`。目录刷新不替换在途调用的绑定。 |
| `track` | 按 `operation_id` 或 `run_id` 查交付结果，用 `view=runs` 或 `events` 查可见的运行与事件。处理中沿用原标识。 |

举例，管理助手可先在本机预览 `{"resource":"agent","operation":"create","desired":{"name":"小画","capabilities":["绘图","长期记忆"]}}`。若实例不唯一或授权不足，用 `inspect` 核对真实候选。拿到就绪计划后提交，按返回的 ID 交办并跟踪绘图产物。不能根据名称声称已安装能力。

## 授权与升级

新装 RA 在能确定唯一可信管理员且允许初始化时只创建一次全量 Loom。通常新建的 Agent 为标准模式。选择自定义可指定工具、应用和默认装配。全量随实际可用能力变化，仍受所有者、宿主与外部实例授权限制。已有 Agent 在迁移后保留原范围和历史，不能按顺序、角色或名称获得全量。

联合部署通过 RA 的 `--ra-management` 或 `LOOM_RA_MANAGEMENT` 配置 `caller_agents`、`actions` 与更细的操作、目标和字段范围。仅需收件的规则绑定单独开放固定 `dispatch`。外部实例不提供独立的 HOME 文件接口。项目文件与 RA 定义分开保存。

切换前备份并验证恢复。联合部署在停止相关写入后，先以 RA 的 `scripts/migrate_management.py --state <目录>` 检查配置，确认后加 `--apply`。按原范围切换两端绑定，禁止把旧的单项权限扩成整个动作。规则直连方按[规则应用说明](../../../apps/rule-engine/README.md)迁移。保留历史凭据引用和收件事实，不通过旧入口重试。重投相同请求时核验主体和输入，避免重复修订或交付。
