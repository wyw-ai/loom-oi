# Host 工作区管理、Service 发布与 Skill 读取

## 工作区管理与按项目执行

本轮目标已确认，尚待实现与跨仓验证。当前 OI 已能通过 HTTP 配对和发现，按 Host 聚合文件、终端和可选的 Skills，用项目引用区分目录。[现有协议与迁移](../../../spec/reference/ra-workspaces.md#legacy)

- 每个支持的 Host 默认运行一个官方 `workspace` 管理 App，通过独立管理 Service 列举、创建、修改、启停和删除工作区。没有工作区也能创建第一个，停止最后一个后仍能管理。管理权单独授予，默认关闭。
- 工作区保存稳定身份、名称、执行环境、所选 App 和期望状态。用户从已安装、适配环境的包中选择，缺少的包由 OIC 通用安装机制补齐。OIC 为每个项目分别托管实例，按 App 声明绑定目录和执行范围。停止保留定义，删除保留项目文件。
- OIS 按实际登记为每个工作区维护独立的聚合执行 Service，重连不重复发布。管理入口报告准备进度和失败原因。执行只面向获授权且可用的成员。离线时保留上次状态并标记失效。
- RA 从同一份 HTTP 目录识别管理、工作区执行与普通 Service。用户在 RA 管理工作区，Agent 和 Session 可同时选多个工作区和普通 Service。新 Session 继承当时默认值，也可显式不选。每个 Run 固定来源，每次调用复核权限。
- 本机随装的 OIC 获准接入后，按同一流程准备默认工作区。远端 Host 上的新增工作区随目录同步，RA 无须另行登记。用同一台 Mac 的两个项目验证独立读写、同名 Skill、同时选用、去重与权限变化。

[目标与范围](../../../spec/goals/ra-workspaces.md) · [管理 Action、实例与执行契约](../../../spec/reference/ra-workspaces.md) · [MAC-WS-01](../../../spec/goals/ra-workspaces.md#mac-ws-01)

## 既有的创造者工具与 Skill 读取

2026-11-24 封板。基线为 Service beta `212b970`。本仓负责 `loom-oi` 和 `skills` 两款 OIApp 的开发与验收，harness 负责内部工具插件和 WebUI。两仓通过 OI Service 的既有发布和调用接口联验。

### 创造者怎样发布 Host 能力

部署方在持有管理凭据的 OIC 上加载 `loom-oi`，并为创造者发布管理 Service。创造者用 `list_hosts`、`list_apps`、`list_actions` 找到在线 Host、已加载 App 及 Action 的固定来源。用 `list_services`、`get_service` 查询发布状态，用 `apply_service` 创建或完整更新定义，用 `delete_service` 删除获授的 Service。`app_config.loom-oi` 限定管理地址、凭据和操作者能接触的 Host、来源与 Service。通道和 App 加载由部署方维护。

OI Service 的成员将发布名固定到 `channel, app, action`。在已有 Host A 示例中，`capture_a` 对应 `computer-use.screenshot`，`view_on_a` 对应 `filesystem.view_image`。创造者可在保留现有成员的基础上，把同一 Host 的两个 Skill Action 加入 `workbench`。

### Agent 怎样读取已有 Skill

`skills` 在文件所在 Host 运行。部署方通过 `app_config.skills` 管理可读根及产品标记。默认覆盖项目与用户主目录中的 `.agents/skills`、`.codex/skills`。`list_skills` 默认列出全部获准根的名称、简介、来源和引用，`product=codex` 只查两个 Codex 专属根。同名包各有引用。`read_skill(ref)` 读出所选包的 `SKILL.md` 及可读材料路径，`read_skill(ref, resource)` 读取指定材料。每次读取都在获授包范围内核验来源与文件位置。

### 两仓怎样验收

harness 通过预置目录 Service 发现可见 Service，用独立消费身份读取各 MCP 入口。每个 Service 对应一个 Toolset。获授权的另一 Agent 绑定业务集合后，用模型可见的原发布名调用截图和读图工具，并按需查阅目标 Host 的 Skill。验收以返回的实际内容及可关联的 harness ToolCall、OI `call_id` 核对身份、来源和结果。Host 离线、越权修改、同名 Skill 及包外读取均有对应检查。实际配置见 [loom-oi](../../../../apps/loom-oi/README.md) 与 [skills](../../../../apps/skills/README.md)。

[接口、配置和完整验收](../../../spec/goals/creator-workspace.md) · [封板归档](../../archive/creator-workspace/2026-11-24-service-skills/design.md)
