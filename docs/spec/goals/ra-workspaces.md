# 工作区管理与 Remote Agent 接入

**本轮目标已确认，管理 App、逐工作区发布和跨仓多选尚待实现与联验。** 用户在 RA 的「工作区管理」里选择 Host、执行环境和 App，创建后即可在获授权的 Agent 和 Session 中选择工作区。后续变更自动同步，无需登记第二份配置，也无需手工拼装 Service。[工作区管理与执行契约](../reference/ra-workspaces.md) · [当前设计](../../goal-shaping/current/creator-workspace/design.md)

## 能力边界

1. **每个受支持的 Host 默认提供一个官方 `workspace` 管理 App。** 它管理本机工作区的定义、期望状态与所选 App。管理 Service 独立发布，即使还没创建工作区，获授权的管理者也能创建第一个。停用全部工作区后仍能恢复它们。管理权限默认关闭，与工作区执行权限分开授予。
2. **一台 Host 可有多个工作区，每个工作区独立对应一个聚合执行 Service。** 工作区 ID 不随显示名或工具别名变化。启停、重连和增减 App 沿用原身份。删除时释放该工作区实例并撤下发布，保留项目文件、其他工作区和共享安装包。同名重建得到新身份。
3. **OIC 管包和实例。** 管理者从已装、适配当前环境且获准使用的包中选择。缺包由 OIC 的通用安装能力补齐。同一份包可以在多个项目中分别实例化。App 声明如何绑定工作区，OIC 按授权创建和托管实例、核对实际范围并登记。项目可只使用一部分 App，也能接入新 App，工作区资格不取决于固定的工具组合或数量。
4. **OIS 根据实际登记维护发布。** 它区分管理、工作区执行和普通 Service，按稳定身份幂等更新。只有已就绪、属于该工作区且获准发布的实例成员可以被调用。用户能区分空、准备中、部分可用、已停止、离线和失败，知道哪个 App 需要处理。失联时保留最后状态并标注过期，恢复后重新核对。管理和执行 Service 均可经 HTTP 目录发现，关闭 MCP 发布也能完成全链路。[接入 Core 后](../architecture/host-events.md#ownership)，RA 通过原生命令调用同一成员，保留 HTTP 客户端兼容。
5. **RA 汇总连接和选择。** RA 从同一份获授权的 OIS 目录发现管理入口与执行 Service，跨 Host、跨 OIS 展示工作区。Agent 和 Session 可同时选择多个工作区和普通 Service，无强制主工作区。工具来源、使用范围和权限保持可核对，停用工作区插件或撤权不会从普通 Service 入口重新获得能力。具体继承、去重、工具命名与 Run 固定范围见[消费规则](../reference/ra-workspaces.md#ra-selection)。
6. **本机与远端走同一条链路。** RA 标准安装随装独立 OIC、官方管理 App 及 Filesystem、Shell、Skills，首次获准接入后自动准备本机默认工作区。重复启动不重复创建，用户明确停用或删除后保留决定。新接入的 Host 自动出现管理入口及其已有工作区。用户无须为每个项目再配一次 OIS 或 RA。容器、目录和进程的真实访问边界由 Host 执行环境落实。

## 当前基础与兼容

当前 OI 已支持 HTTP 配对、受限目录、固定来源检查和按 Host 聚合的托管 Service。现有实现将同根文件与终端组合为工作区，可补装 Skills，同一 Host 的项目通过不同 `workspace_ref` 区分。这是迁移起点。新机制须保留已有普通 Service、使用中的项目选择及可追溯回执。[旧协议与迁移](../reference/ra-workspaces.md#legacy) · [原有 Service 规范](../reference/service.md) · [Host A 历史验收](../../reports/service-files/acceptance.md)

现有官方发行说明覆盖 Linux 与 Windows。本轮还须提供能在目标 Mac 原生安装和加载的 OIC、管理 App 及三个基础 App，Shell 可运行 Bash。Mac 验收使用真实项目、文件、Skill 包和进程。[Filesystem](../../../apps/filesystem/README.md) · [Shell](../../../apps/shell/README.md) · [Skills](../../../apps/skills/README.md)

<a id="mac-ws-01"></a>

## 跨仓验收 MAC-WS-01 · 同一台 Mac 上两个项目

| 操作 | 必须核对的结果 |
| --- | --- |
| 在 Mac `mac-a` 配对 OIC，关闭 MCP 发布。通过 RA 的工作区管理分别为 `loom-one` 和 `loom-oi` 选择 Filesystem、Shell、Skills | 初次可发现管理 Service。建立两个不同的工作区 ID、两个独立执行 Service。两个项目复用包且实例和根各自独立。重复同步、重连后身份和数量不变。 |
| 同一 Agent 的 S-A 选 `loom-one`，S-B 选 `loom-oi` | 用各自 Shell 分别执行 `printf 'ONE-A\n' > result.txt` 和 `printf 'OI-B\n' > result.txt`。两次写入完成后，从 S-B 再从 S-A 用文件工具读取 `result.txt`。 |
| 客户端重连后再次读回，并比对 RA ToolCall、OI 回执和两个实际目录 | 两轮依次得到 `OI-B\n` 和 `ONE-A\n`，均以一个 LF 结尾。六次调用各有 `call_id`，落到同一 Host。每个项目的写读在该项目的执行 Service 内完成，来源与实际目录一致。 |
| 两个项目分别放入 `.agents/skills/workspace-check/SKILL.md`，正文含 `ONE-SKILL-A`、`OI-SKILL-B`。同一 Mac 执行账户的获授用户根另有 `shared-check` | 两边各自列举到本项目包和共享包，读取各自的项目引用得到正确标记。S-B 使用 S-A 的项目引用、分页游标或终端句柄时被拒。 |
| S-C 同时选择两个工作区和两个普通 Service，分别调用两个普通 Service 各自独有的成员 | 无须选主工作区。两个工作区别名分别读回正确文件，两份普通 Service 的独有成员均能定位并调用。普通 Service 重复发布同实例、同动作、同范围且同权限的成员时只出现一个工作区工具，权限不同或实例不同的成员独立保留。 |

## 其他跨仓通过条件

| 场景 | 通过条件 |
| --- | --- |
| 首次安装与恢复 | 本机默认工作区自动就绪。另一台空 Host 上能建立首个项目，停用最后一个仍能管理。只装一个兼容 App 也能发布，补装另一款包再选入后，下一 Run 可用。单个 App 故障可定位到具体实例，其他可用成员不受牵连。 |
| 授权与继承 | 仅执行者无法管理。验证全部获授权工作区（含后续新增）、仅指定项和禁用三种策略，普通 Service 默认手动选择。新 Session 继承创建时默认值，显式空集保持为空。修改默认值不追改旧选择。撤权后即使已有 Run 也不能发起新的越权调用。 |
| 多个 OIS 与冲突 | 同一 OIS 经两个地址接入时同一 Service 只登记一次，另一 OIS 的同名 Service 保持独立。别名冲突须明确解决，已有工具不被静默改名。托管发布与人工 Service 重名时保留人工定义，报告冲突。管理或执行插件停用、用途标识失效时不得回落为普通工具。 |
| 生命周期与旧会话 | Host 离线，已有选择保留并显示不可用，新 Session 不能新选。重新上线按固定身份恢复。增减 App、修改绑定或撤销权限后，旧 Run 不能改投其他实例。删除保留文件，同名同路径重建不能承接旧 Session。 |
| 故障与重试 | 重复提交同一次创建只生成一个工作区，过期修订不能覆盖他人更新。OIC 重启、OIS 重启和并发发现后不产生重复实例或 Service。管理操作回执丢失时可回查结果。普通执行结果未知时不自动重放。 |
