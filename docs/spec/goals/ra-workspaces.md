# 面向 Remote Agent 的 HTTP 工作区

**状态：已确认目标，待实现及双仓联验。** OI 向 RA 提供可授权发现、发布和执行的 Host 工作区。每台符合条件的 Host 准备一份托管 Service；同一份 Service 下可有多个稳定的 Workspace。OI 负责解释工作区引用、选择文件根和终端执行环境，并为每次操作提供可核对的回执。[OI 工作区契约](../reference/ra-workspaces.md)

## OI 的交付范围

- **原生 HTTP。** 每套 OIS 独立提供受限的 HTTP 目录，返回消费身份可见的 Service、成员签名和来源。RA 可同时连接多套 OIS。执行复用 `POST /api/v1/exec`，在实际派发前复核授权、预期来源与工作区绑定。即使 Service 关闭 MCP 发布，完整链路也能运行。
- **按 Host 准备 Service。** 获准接入后，已具备文件与终端能力的目标 Host 可创建或复用一份托管工作区 Service。重复请求、并发准备和 Host 重连都复用原身份。一个 Host 上的各个项目分别拥有工作区引用，文件读写和 Shell 执行根据同一绑定解析。已有同名业务 Service 由原发布者继续管理。
- **工作区内的 Skills。** 已部署且获授权的官方 Skills App 以 `list_skills` 和 `read_skill` 加入该 Host 的工作区 Service。前者返回名称、简介、来源和引用，后者按引用读取正文或包内资源。项目范围绑定到当次选取的 Workspace，用户范围取执行账户获准的根。远端 Host 缺少 Skills 时仍可提供 Filesystem 与 Shell；后续补齐后沿用同一 Service。[Skills 的现有接口](../../../apps/skills/README.md)
- **发行与配对。** OI 提供可由 RA 安装器随装、独立运行的 OIC 和 Filesystem、Shell、Skills 三个 App，以及与指定 OIS 的配对和能力登记流程。OIS 校验通道身份，分别授予发现、消费及自动准备所需的范围；本地 OIC 和远端 OIC 使用相同协议。
- **macOS 支持。** 三个 App 在现有主干的发行说明覆盖 Linux 和 Windows。本轮需提供能在目标 Mac 原生安装和加载的 OIC 与三个 App，Shell 能在选定项目运行 Bash。Mac 验收使用受控机上的真实文件、Skill 包和进程。[Filesystem 当前发行说明](../../../apps/filesystem/README.md) · [Shell 当前发行说明](../../../apps/shell/README.md) · [Skills 当前发行说明](../../../apps/skills/README.md)

<a id="mac-ws-01"></a>

## 跨仓验收 MAC-WS-01：文件和终端使用同一个工作区

| 步骤 | OI 侧必须能核对的事实 |
| --- | --- |
| 在 Mac `mac-a` 配对 OIC，发布两个项目工作区 `loom-one` 和 `loom-oi` | 关闭 MCP 发布。经 RA 连接 OIS、重复同步后，该 Host 只有一份托管 Service `ra-workspace-mac-a`；两个 `workspace_ref` 分别指向两个不同的实际项目目录。 |
| 同一 Agent 的 S-A 选 `loom-one`、S-B 选 `loom-oi` | 经同一个 Service 的 Shell，分别执行 `printf 'ONE-A\n' > result.txt` 和 `printf 'OI-B\n' > result.txt`。两次写入都完成后再读。 |
| 通过文件读取 Action 先从 S-B 再从 S-A 读同名相对路径 `result.txt` | 两次读回的字节依次是 `OI-B\n` 和 `ONE-A\n`（均以一个 LF 结尾）。客户端重连后保持原选择，再读仍一致。 |
| 用 RA ToolCall 与 OI 回执和 Host 上的实际结果交叉核对 | 每次有可关联的 `call_id`。两次写、两次读和重连后的两次复读均发往同一 Host、同一 Service；每个 Session 的写读都落在各自项目。 |
| 两个项目在 `.agents/skills/workspace-check/SKILL.md` 声明同名 Skill，正文分别含 `ONE-SKILL-A`、`OI-SKILL-B`。同一 Mac 执行账户的获授权用户根另有 `shared-check` | S-A、S-B 用 `list_skills` 各见本项目的 `workspace-check`，都能发现 `shared-check`。各自用 `read_skill` 读取本项目引用只得到对应标记；S-B 使用 S-A 的项目引用时遭拒。可沿回执核对实际读取的项目和执行账户。 |

此表是后续交付的通过条件。当前 Service 的 HTTP 执行及早期 MCP 联验分别见[Service 规范](../reference/service.md)和[已有 Host A 验收记录](../../reports/service-files/acceptance.md)。
