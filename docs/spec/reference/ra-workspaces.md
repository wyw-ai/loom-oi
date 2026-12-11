# HTTP 接入与 Host 工作区 Service

**状态：已确认设计，待实现与联验。** 本页规定 OI 向 RA 发布可见能力、准备工作区 Service、执行已选 Workspace 操作时的契约。多个 OIS 的连接、默认连接、Agent 选择和 Session 选择由 RA 保存；每套 OIS 对自己的 Host、Service 和 Workspace 独立负责。[交付目标与 Mac 双项目验收](../goals/ra-workspaces.md#mac-ws-01)

## HTTP 发现与调用

当前已提供稳定实例识别、按权限返回的 Service 和 Action 目录、一次配对授权以及 HTTP 执行时的预期来源检查。目录协议为 `loom-oi-connect.v1`。工作区角色与绑定修订仍按下表设计推进。[连接与配对协议](ois-api.md#消费者连接和配对)

| 能力 | 现有基础 | 本次契约 |
| --- | --- | --- |
| 发现 | 管理 API 已提供 Host、已加载 App、Action 和 Service 的查询。启用管理鉴权时由管理身份访问。 | 提供经授权的 HTTP 只读目录，可列出该连接可见的 Host、Service、成员发布名与签名、固定来源、工作区角色、绑定修订和就绪状态。RA 仅在成功同步完整目录后更新成员关系；读取失败时保留上次快照并标记暂不可用。 |
| 调用 | `POST /api/v1/exec` 以 `service`、`action`、`arguments` 调用，按 Service 的访问策略校验。HTTP 执行可独立于 `publish.mcp` 使用。 | RA 通过 HTTP 发现和执行。对已选择的成员，HTTP 执行必须支持在派发前核对预期来源；工作区工具还须核对 Workspace、角色与绑定修订。现有 MCP 接口继续服务其他消费者。 |
| 回执 | OIS 分配的调用号可关联一次交付，成功结果可包含 `content.v1`。断线或超时可能留下未知结果。 | 保留调用号、当次固定来源及工作区绑定，使 RA 能由 ToolCall 对回 OI 回执。已受理而回执不明时，只有执行方明确支持按身份查询或同键同参幂等重交，调用方才按该能力恢复；其余情况报告结果待核实。 |

目录读取、Service 消费、准备托管 Service、注册本机 OIC 是不同的授权。部署方可以在一次配对流程中完成所需授权，OIS 在每一类请求上分别核验范围。持有 OIS 地址或有权消费某个 Service，不会自动取得其他权限。[现有 HTTP API](ois-api.md) · [访问配置](configuration.md)

## 每台 Host 准备一份 Service

1. 管理员首次连接 OIS 时，默认选中「为符合条件的 Host 自动准备工作区」。获得该范围的授权后，RA 请求 OIS 对当前和后续新登记的 Host 应用此策略。发现暂时中断、Host 重连或多台 RA 同时请求时可以重复核对。
2. OI 根据已验证的 Host、Channel 和显式声明选取角色来源。`files` 提供文件操作，`terminal` 提供命令和交互终端操作。`skills` 由同一官方 Skills App 的 `list_skills`、`read_skill` 组成。每个角色列出成员的发布名、签名和固定的 `channel/app/action`。安装器可为随附 App 登记声明。多个候选且未指定默认时由发布者选择。单凭 `filesystem`、`file-manager`、`bash` 等名称无法确定来源。
3. **OIS 以其范围内稳定的 Host ID 和工作区用途识别托管 Service。** 首次准备时持久创建，建议名称为 `ra-workspace-<稳定Host标识>`。检查身份和登记托管关系须保证并发重试只产生一份。已有托管关系时复用原 Service。若建议名称已被人工 Service 或既有项目 Service 占用，OIS 保留原配置并报告冲突。管理员指定另一可用名称后，按原 Host 和用途重试。托管标识、Host 与成员绑定独立于显示名。
4. OIS 核对同一 Host 的 `files` 和 `terminal` 均可用且获授后即可提供工作区。该 Host 已提供并授权 `skills` 时，OIS 自动把两个 Action 登记到这份 Service。缺装、授权不足或只有其中一个时，目录给出原因，文件与终端仍可使用。后续加载、授权或恢复后重新同步，沿用同一 Service 纳入完整的一对 Action。执行端失联、成员移除或权限收回时，目录更新对应角色状态，执行时复核最新授权。
5. 新增 Workspace 复用该 Host 的 Service。一般业务 Service 可以跨 Host 发布。调用方选定某台 Host 后，该 Host 的 Agent 工具目录和派发只采用获授且实际属于它的成员。派发时核实当前 Channel 对应的 Host，来源变更或离线时返回状态。

## 一个 Service 中的多个 Workspace

OI 为每个可选工作位置登记稳定的 `workspace_ref`、所属 Host、显示名及绑定修订。引用在发布它的 OIS 内解析，跨 OIS 保存选择时应一并记录连接标识。OI 管理实际文件根、Shell 启动目录、Skills 的项目及用户范围、权限或沙箱，以及各角色的底层实例。多个 Session 可在获授权时选择同一个 Workspace，也可各选一个。Session 退出或改选不会自动归档共享的 Workspace。

同一个 `workspace_ref` 下，文件操作的相对路径与新启动 Shell 的初始工作目录必须指向同一项目。OI 可以为各项目准备独立的 worker，也可以由具备工作区路由能力的 OIApp 分派到对应目录或容器；同一发布名须在执行端依据已核验的绑定选择目标。把两个固定 App 的 Action 加入同一个 Service，只能组合其入口；还须落实它们对每个 Workspace 的共同映射。已有 Filesystem 实例绑定固定根；Shell 的初始目录只决定命令从哪里启动。若 Workspace 承诺进程只能访问指定范围，OI 还要在执行身份或沙箱层落实该边界。[Filesystem 的固定根](oiapps/filesystem.md) · [Shell 的进程和句柄](terminal-actions.md)

## 通过 Workspace 读取 Skills

现有官方 App 在启动时配置一个固定 `workspace` 和一个 `home`，按 OIS 传入的 Service 和消费身份检查 `allowed_callers` 及可选的 `root_ids`。本次新增的是让同一托管 Service 中两个 Skill Action 都按受信 `workspace_ref` 选取相同配置。可为不同项目使用独立的 Skills 实例，也可扩展执行端按已核验绑定选择根。当前工作区的文件根和新 Bash 的初始项目目录也是 Skills 的项目基准。一次 Shell 里的 `cd` 只改变该进程，Agent 无须向这两个 Action 传路径。[官方 Skills App](../../../apps/skills/README.md)

| 范围 | 在所选 Host 上解析 | 可见性 |
| --- | --- | --- |
| 项目 `workspace` | 所选项目的 `./.agents/skills`、`./.codex/skills` | 只查询当前项目获授的根。不同项目中的同名包各自保留。 |
| 用户 `home` | 当次工作区绑定的 OI 执行账户的 `~/.agents/skills`、`~/.codex/skills`，或显式配置的该账户主目录 | 同一执行账户、同一用户根且都获授时可跨项目看到同一份包。 |

默认 `.agents/skills` 的产品标记是 `shared`，`.codex/skills` 是 `codex`。显式配置 `roots` 会替换默认根清单，两个范围均以所选 Host 和工作区配置为准。项目目录缺失时跳过该根。执行端必须拒绝改指其他项目的绑定，RA 服务的工作目录和主目录不参与查找。

1. `list_skills({product?, limit?, cursor?})` 先返回名称、简述、范围、产品、`root_id`、`ref`，有后页时返回游标。省略 `product` 查询全部获授权根。模型据此选择包，列表只携带目录信息。
2. `read_skill({ref})` 按需返回当前 `SKILL.md` 全文与配套文件列表，`read_skill({ref, resource})` 读取其中一份包内文本。每次读取重新检查消费身份、允许的根、包与实际文件边界。包或文件被移除时返回找不到。
3. 现有固定实例的 `ref` 形如 `workspace-shared/包目录`，不同项目可以产生同样的字符串。进入工作区 Service 后，对外返回的 `ref` 和分页游标须携带或映射到原来的来源及 Workspace 绑定，执行端在读取或翻页时验证。调用方把 A 的项目引用交给 B 时须拒绝，即使两边存在同名包。切换 Workspace、绑定失效或分页 worker 重启后，重新从当前 Workspace 列举。两个项目各自列举到获授的同一 `home` 包时，分别使用本次返回的引用读取。

在双项目验收中，两个项目各放一个同名 `workspace-check`，各自正文含 `ONE-SKILL-A` 或 `OI-SKILL-B`，用户根放 `shared-check`。两边分别列举、打开对应项目包，再验证共享包和跨工作区引用的行为。[Mac 双项目验收](../goals/ra-workspaces.md#mac-ws-01)

## 一次工作区调用

1. RA 将当前 Run 已选定的 OIS、Host、Service 与成员来源、`workspace_ref` 和绑定修订关联到 ToolCall。经 HTTP 向 OIS 提交调用时，工作区引用及预期绑定来自受信的调用上下文，模型只提供成员的业务参数。本文约定字段语义；HTTP 的字段位置和新增目录接口在实现时定版。
2. OIS 按当前消费身份校验成员和 Workspace 授权，核实两者属于预期 Host、来源和修订，固定本次路由后交给 OIC。任何一项失配均在向 OIC 派发前拒绝。相对路径、工作目录和交互进程由执行端在该 Workspace 下解析，模型参数不得覆盖绑定。Session 改选或默认 OIS 变化，已发出的调用及其回执仍关联原绑定。
3. `exec_command` 返回的终端句柄属于特定执行身份、工作区和进程。后续 `write_stdin` 必须核对这些归属，拒绝从另一个 Workspace 复用句柄。这个句柄、RA 的 Session ID 和 `workspace_ref` 各自独立。Shell 的进程退出或 worker 重启后按原句柄报告结束或失效。

## 本机 OIC 与 Mac 交付

RA 的标准安装器随装独立运行的 OIC 与官方 Filesystem、Shell、Skills 三个 App。首次接入默认 OIS 时，由 OIS 接受获授权的配对，绑定通道与预期 Host，复用已有本机 OIC 身份完成注册和上述 Service 准备。尚待配对、App 未就绪时向调用方返回对应状态。RA 扩容与该 Host 的 OIC 生命周期独立。安装在容器内时，工作区根与可见挂载以 OIC 的环境为准。

现有 Filesystem、Shell 和 Skills 的官方发行说明覆盖 Linux、Windows。本次还需提供能在目标 Mac 原生安装和加载的 OIC 与上述三个 App，并在同机两个项目验收文件、Bash 和 Skill 读取。[现有 OIC 命令](cli.md) · [MAC-WS-01 验收步骤](../goals/ra-workspaces.md#mac-ws-01)
