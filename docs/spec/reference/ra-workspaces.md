# 工作区管理、聚合发布与 HTTP 调用

**当前实现见[现有协议与迁移](#legacy)。以下章节规定已确认、尚待实现的工作区机制。** OI 负责工作区定义、实例、实际环境和发布。Remote Agent（RA）消费同一份 HTTP 目录，维护 Agent 和 Session 的选择。[目标与 MAC-WS-01](../goals/ra-workspaces.md#mac-ws-01) · [连接与配对协议](ois-api.md#消费者连接和配对)

[接入 Core 的目标路径](../architecture/host-events.md#ownership)保留 HTTP 发现和配对。RA 原生调用与回执经目标 OIS 的 Redis 传递，管理和执行成员均须遵守相同的绑定、授权和结果核验规则。不能同时用 HTTP 再执行一遍。

## 哪些记录由谁维护

| 对象 | 维护者 | 身份与职责 |
| --- | --- | --- |
| Host 与 Channel | 部署方、OIS 和 OIC | OIS 核验通道凭据和预期 Host。Host 可有多个工作区。改变连接地址不能改变 OIS 身份或接管另一个 Host。 |
| 工作区定义 | Host 上的官方 `workspace` OIApp | 每个支持的 Host 默认一个管理 App。持久保存稳定的 `workspace_id`、名称、环境、所选 App、配置修订和期望启停状态。改名、重启或增减 App 不改变工作区 ID。 |
| 安装包、App 实例与 worker | OIC | 包标识与版本用于选择实现，实例 ID 拥有独立配置和运行状态。同一个 `app.code` 可同时有多个实例。实例重启不改变逻辑身份，运行进程与句柄可失效。 |
| Service、访问范围与绑定修订 | OIS | 一个管理入口对应一个管理 Service。每个工作区独占一个聚合执行 Service。OIS 根据受信登记更新托管关联、成员和可用性，保留调用来源及回执。 |
| 连接、工具别名、选择与 Run | RA | 用 OIS 持久 `instance_id` 限定工作区和 Service 身份。展示名称、工具别名和地址均不充当跨系统主键。RA 不保存第二份可独立修改的工作区定义。 |

管理 App 决定需要哪些实例，OIC 报告实际启动了哪些实例，OIS 决定此时能发布哪些成员。配置修订用于发现并发修改，绑定修订用于验证本次调用是否仍指向预期目标。名称、展示标签等变更无需替换实例。相同路径上的新工作区也必须拥有独立身份。

## 工作区管理入口

OIC 在 Host 获准接入时登记管理 App，OIS 独立发布管理 Service。RA 用 `GET /api/v1/consumer/services` 找到有权访问的管理入口，再调用其管理 Action。HTTP 客户端使用 `POST /api/v1/exec`，接入 Core 的 RA 发送定向命令。无需 RA 直接访问 OIC、查询管理后台或先创建项目 Service。新 Host 的管理目录可以为空。最后一个工作区被停止或删除时，管理入口仍保留。

下表约定管理 Action 名、输入语义与可核对的结果。它们属于同一个管理 Service。输入中的环境仅能引用该 Host 准许的目录或执行环境及其允许设置的选项。

| Action | 参数 | 效果和结果 |
| --- | --- | --- |
| `list_workspaces` | `cursor, limit` | 分页列出该管理入口下获准查看的全部工作区，含身份、名称、期望与实际状态、修订和关联执行 Service 的发布状态。首请求可省略游标。 |
| `get_workspace` | `workspace_id` | 返回一个工作区的定义、环境范围、所选包、实例与实际成员、失败原因、配置及绑定修订，区分已接受的意图和已经可用的能力。 |
| `list_available_apps` | `environment` | 从 OIC 包清单中列出该环境可实例化的已装包，给出适配条件、配置项和可发布能力。未安装的包先走 OIC 通用安装流程，重新查询后再选。 |
| `create_workspace` | `name, environment, apps` | 校验环境与包的授权及兼容性，持久分配工作区 ID，按所选包请求 OIC 创建实例并准备发布。返回 ID、配置修订和进度。 |
| `update_workspace` | `workspace_id, revision, changes` | 以当前配置修订为条件修改名称、环境、配置或增减 App。修订不符时拒绝覆盖，返回可重新核对的状态。只重建受影响的绑定。 |
| `start_workspace` | `workspace_id` | 记录启动意图，复用有效实例，恢复缺少的实例并核对发布状态。已启动时可重复核对。 |
| `stop_workspace` | `workspace_id` | 停止接受新的执行调用，停止该工作区实例并归还资源。保留定义、执行 Service 归属和文件。再次启动沿用原身份。 |
| `delete_workspace` | `workspace_id` | 撤下该工作区执行入口并释放其独占实例，删除定义。保留项目文件、共享包及其他工作区。删除记录须足以拒绝旧绑定和识别重复请求。 |

- 工作区管理权默认关闭，管理员按管理入口单独授权。目录可见性、管理、工作区执行、普通 Service 消费、OIC 注册和包安装分别核对。具备项目 Shell、看到目录、能使用某个普通 Service 或拥有 RA 管理界面均不能代替 Host 的管理授权。WebUI 操作者使用本人的管理授权。Agent 须另获管理入口授权，并由 Session 启用后才能经搜索和 Code Mode 使用获授的管理 Action。仅有执行权时仍能从授权目录选择相应工作区。
- 调用方在管理请求的受信上下文中保留同一次操作的幂等键，管理 App 按调用方、操作和键关联处理结果。重交同键同参时返回原结果或进度，同键异参报告冲突。回执丢失时先按原请求或对象查询，不能靠名称猜测又创建一次。重试、并发调用和重连不得多开实例或重复发布。配置已保存与实例已就绪分别显示。
- 停止或删除一经受理，先阻止该工作区新增执行。尚未完成的进程回收要报告实际状态，不能提前宣称已停止。停止不删除文件，删除也不级联卸载共享包。仅退出 Session、取消选择或关闭 RA 插件均不改变 Host 上的期望状态。

## 包与实例怎样接入

1. OIC 提供通用包安装、版本查询、实例创建与配置、启停、状态、释放和注册能力。工作区管理 App 通过受限的宿主接口操作自己管理的实例。它不直接启动子 worker，不改写其他 App 清单，不持有 OIS 全局管理令牌。管理 App 自身和通用包管理操作不能通过项目执行 Service 获得。
2. 每个支持工作区的包声明可适配的环境、需要的目录或执行身份、配置映射和可发布 Action。管理 App 按声明选择包并请求实例化。OIC 在 Host 的授权边界内解析环境，按包声明交付实例配置。App 验证配置并返回实际可用成员。新增兼容 App 无需在 RA、OIS 或 OIC 核心增加按包名判断的分支。
3. 同一包在 A、B 两个工作区分别创建实例，独立维护配置、进程、句柄和状态。实例应可从稳定的工作区身份与实例记录恢复。OIC 通过现有通道登记实际实例、所属工作区、能力声明、执行范围标识、成员契约和就绪状态。固定来源保留 `channel/app/action` 的语义。多实例登记与调用还须绑定同一个稳定的实例 ID，从发现、发布、预期来源检查到回执都能区分同包的两个实例。旧单实例来源继续可用。旧引用若匹配了多个实例则报告歧义，禁止按启动顺序选取。
4. 文件工具的相对路径、Shell 的初始目录和项目 Skill 根须映射到同一实际项目。以现有三个包为例，Filesystem 的 `root`、Shell 的 `default_cwd`、Skills 的 `workspace` 由各自的实例配置接收同一项目根，互不覆盖其他项目的配置。OIC 和 App 共同验证绑定，拒绝配置冲突或工作目录越界。Shell 的起始目录本身不隔离进程。承诺的目录、容器、账户或网络限制须由执行环境实际落实，RA 的工作目录和身份不参与。一次进程内的 `cd` 不改变工作区定义。[Filesystem 固定根](oiapps/filesystem.md) · [Shell 进程和句柄](terminal-actions.md)
5. Filesystem、Shell、Skills 是随装的基础组合。工作区允许选择其子集或其他适配包，OIS 不用预置文件、终端或 Skills 的 Action 数量判断工作区身份。一个组件故障时，撤回受影响成员，保留仍有独立有效绑定的能力。配置不兼容、缺包、权限不足或 worker 退出时列明对象、原因及可重试状态。

## 一份目录中的两种托管 Service

即使 RA 不在线，OIC 仍按保存的定义恢复实例，OIS 仍根据实际登记维护发布。OIS 校验管理主体、Host、实际实例登记、归属、发布范围和授权。它为同一 Host 的管理入口、各工作区的执行入口分别持久记录托管关系。重复登记只更新原记录，不能按显示名认领人工 Service。若目标 Service ID 已被占用，保留原配置并报告冲突，由管理者明确解决。普通 `loom-oi.apply_service` 和 `delete_service` 不直接修改托管资源。

| Service 声明 | 目录中可核对的事实 | 消费方式 |
| --- | --- | --- |
| `loom.workspace.manager.v1` | 所属 Host、管理入口身份、可调用管理成员、可用性和诊断 | 用于查询和修改本机工作区，即便没有执行 Service 也能独立发现。管理 Action 不随工作区选择注入。 |
| `loom.workspace.v1` | 所属 Host、稳定工作区 ID、关联管理入口、名称、可用性、绑定修订、实际成员及各自实例和执行范围 | 每个工作区一份聚合执行 Service。新 Session 根据获准且可用的条目选择，调用直接抵达对应实例。 |
| 普通 Service | 既有业务发布名、成员契约、固定来源和访问策略 | 沿用普通 Service 的授权和选用方式，可按已有规则跨 Host 组合。 |

OIS 根据已核验的托管关系在 `metadata.capabilities` 中发布用途声明。两种工作区声明互斥。未声明工作区用途的普通 Service 沿用原规则。既有托管记录的声明丢失、冲突或版本无法识别时，暂停该入口并说明原因。现行按 Host 托管的条目按[兼容规则](#legacy)处理。以下为目录条目节选的设计示例，字段布局不代表现行线上格式。

```json
{
  "instance_id": "ois_example",
  "services": [
    {"id": "manager-a", "metadata": {"capabilities": ["loom.workspace.manager.v1"]}, "host": "mac-a", "ready": true},
    {"id": "project-a", "metadata": {"capabilities": ["loom.workspace.v1"]}, "host": "mac-a", "workspace_id": "ws_a", "manager_service": "manager-a", "name": "loom-one", "revision": "r3", "ready": true},
    {"id": "project-b", "metadata": {"capabilities": ["loom.workspace.v1"]}, "host": "mac-a", "workspace_id": "ws_b", "manager_service": "manager-a", "name": "loom-oi", "revision": "r1", "ready": true}
  ]
}
```

- 实际发布成员取工作区选定范围、OIC 已确认的实例能力和 OIS 允许发布范围的交集。可见成员再按消费身份过滤。一个工作区内部的成员发布名须唯一，冲突对相应成员报错，不允许后到覆盖先到。
- 创建中、停止中、停用、无可用成员或发布失败时，管理目录仍可查看该工作区和原因，执行入口不可被新选。部分可用时仅发布可验证的可用成员。删除完成后撤下执行 Service，不能把旧 ID 转给新项目。
- Host 离线或管理 App 失联时，OIS 和 RA 保留有权查看的上次状态及时间，标为离线或过期。不能将查询失败解释成空清单，也不能把离线管理操作报告为成功。失去执行登记时停止派发。重连后核对实际登记并恢复原身份。消费目录读取失败时不覆盖最后一次完整目录，原授权已撤回时不得继续按缓存调用。

<a id="ra-selection"></a>

## RA 选择、去重和 Run

1. **只同步一次。** RA 的 OI 连接端按 OIS 的持久 `instance_id` 与 `service_id` 识别一份 Service。多个地址或多次发现不重复登记，权限仍以本次连接的实际消费身份为准。管理、工作区执行和普通 Service 三种用途互斥。按可信声明分发，不能按名称猜测。对应插件关闭、声明冲突或不支持其版本时禁用对应入口并提示原因，不得降级为普通工具。
2. **在获授范围内选择。** Agent 默认允许选择全部已接入且获授权的工作区（含以后新增），也可限制为指定集合或禁用。普通 Service 默认手动选择。管理权限另授，Agent 默认关闭管理能力，显式获授后还需在该 Session 启用。Agent 可在允许范围内设置多个默认工作区和多个默认普通 Service。Session 创建时未指定的集合继承当时默认值，显式空集表示不选。此后可在 Agent 获授范围内分别增减，修改时未提交的集合保持原值。默认值变化和新增项目不追改已有 Session。无需主工作区。已选项离线时保留选择并标记不可用，新 Session 不得借默认值选入失效项。
3. **先按来源核对，再命名。** 比较同一 OIS、Host、App 实例、Action、实际执行范围以及等价的有效权限。全部一致才去重，同时经普通 Service 与已选工作区提供时保留工作区入口。不同范围、不同权限或无法证明等价的来源分别保留，不扩大权限。工作区工具使用 `{workspace_alias}_{action}`，普通工具使用 `{service}_{action}`，`service` 默认取 Service ID，可指定稳定别名。`action` 取实际发布名，去重时仍核对底层来源。别名独立于显示名，冲突必须由用户明确解决，不能自动改名、合并异源工具或切换既有目标。
4. **按 Run 装配。** 基础工具默认支持 direct 和 Code Mode，可调为仅 Code Mode。工作区扩展成员和普通 Service 默认通过 `search_tools` 查找后在 Code Mode 调用。两种方式共用同一工具身份、来源与授权。Run 启动固定当次选择、成员、来源和绑定修订。改选、增授权和新增 App 从下一 Run 生效。授权整个工作区时自动包含新增的获授成员，按成员授权时不扩大范围。变更不重写已开始的 Run，撤权立即阻断后续派发。
5. **逐次核验。** RA 用受信快照构造调用的目标、预期来源和工作区绑定，模型只填业务参数。OIS 复核实例身份、当次权限、Service 成员、Host、工作区、预期来源和绑定修订，OIC 复核实际实例与执行范围。失配时拒绝调用，不能换项目、换默认 OIS 或改用另一个 Service。用 `call_id`、原来源和工作区绑定关联 RA ToolCall 与回执。结果未知时仅在执行方明确支持查询或幂等重交时恢复，其他情况保留未知状态。
6. **句柄不能跨范围复用。** `exec_command` 返回的进程句柄属于原实例、工作区和执行身份。`write_stdin` 复核归属，进程退出或 worker 重启后报告原句柄已结束或失效。终端句柄、RA Session ID 和工作区 ID 相互独立。

## 通过 Workspace 读取 Skills

官方 Skills App 的每个实例绑定一个 `workspace` 和一个 `home`。它按 OIS 传入的可信身份核对允许的根。工作区执行沿用当前项目绑定，模型无须传入文件根。普通 Service 仍按 `allowed_callers` 和可选的 `root_ids` 限制读取。[官方 Skills App](../../../apps/skills/README.md)

| 范围 | 在所选 Host 上解析 | 可见性 |
| --- | --- | --- |
| 项目 `workspace` | 所选项目的 `./.agents/skills`、`./.codex/skills` | 只查询当前项目获授的根。不同项目中的同名包各自保留。 |
| 用户 `home` | 当次工作区绑定的 OI 执行账户的 `~/.agents/skills`、`~/.codex/skills`，或显式配置的该账户主目录 | 同一执行账户、同一用户根且都获授时可跨项目看到同一份包。 |

默认 `.agents/skills` 的产品标记是 `shared`，`.codex/skills` 是 `codex`。显式配置 `roots` 会替换默认根清单，两个范围均以所选 Host 和工作区配置为准。项目目录缺失时跳过该根。执行端必须拒绝改指其他项目的绑定，RA 服务的工作目录和主目录不参与查找。

1. `list_skills({product?, limit?, cursor?})` 先返回名称、简述、范围、产品、`root_id`、`ref`，有后页时返回游标。省略 `product` 查询全部获授权根。模型据此选择包，列表只携带目录信息。
2. `read_skill({ref})` 按需返回当前 `SKILL.md` 全文与配套文件列表，`read_skill({ref, resource})` 读取其中一份包内文本。每次读取重新检查消费身份、允许的根、包与实际文件边界。包或文件被移除时返回找不到。
3. 现有固定实例的 `ref` 形如 `workspace-shared/包目录`，不同项目可以产生同样的字符串。进入工作区 Service 后，对外返回的 `ref` 和分页游标须携带或映射到原来的来源及 Workspace 绑定，执行端在读取或翻页时验证。调用方把 A 的项目引用交给 B 时须拒绝，即使两边存在同名包。切换 Workspace、绑定失效或分页 worker 重启后，重新从当前 Workspace 列举。两个项目各自列举到获授的同一 `home` 包时，分别使用本次返回的引用读取。

在双项目验收中，两个项目各放一个同名 `workspace-check`，各自正文含 `ONE-SKILL-A` 或 `OI-SKILL-B`，用户根放 `shared-check`。两边分别列举、打开对应项目包，再验证共享包和跨工作区引用的行为。[Mac 双项目验收](../goals/ra-workspaces.md#mac-ws-01)

## 本机 OIC 与 Mac 交付

RA 的标准安装器随装独立 OIC、管理 App 和官方 Filesystem、Shell、Skills 包。首次与指定 OIS 授权配对时核对通道与预期 Host，复用已有本机 OIC 身份，按同一套创建机制准备本机默认工作区。安装器以已登记身份和初始化记录核对首次创建，不能因重启、RA 扩容或列表为空而重复创建或重置用户的停用、删除决定。待配对、包未就绪或环境不支持时显示实际状态。容器内目录以 OIC 所在环境的可见挂载为准。

目前三个基础 App 的官方发行说明覆盖 Linux、Windows。本次还须提供能在目标 Mac 原生安装、加载的 OIC、管理 App 及三个基础 App，并在同一机器的两个项目验收文件、Bash 和 Skill 读取。[现有 OIC 命令](cli.md) · [MAC-WS-01 验收步骤](../goals/ra-workspaces.md#mac-ws-01)

<a id="legacy"></a>

## 现有协议与迁移

以下描述当前可用实现，解释新机制如何接续现有绑定。

- **现有接入。** `/.well-known/loom-oi` 提供 `loom-oi-connect.v1` 与持久实例 ID。HTTP 目录、配对授权和执行独立于 MCP 发布。OIS 可通过配对范围 `workspaces` 或专用 `workspaces.credential_env` 授予现有工作区访问权。OIC 仍使用设置了 `expected_host_id` 和 `credential_env` 的通道注册。[配置参考](configuration.md) · [现有 HTTP API](ois-api.md)
- **现有组合。** 当前 OIC 按 `app.code` 装载和恢复单个实例。官方 App 报告角色，OIC 核验固定目录，OIS 以已认证 Host、通道及根标识配对 `files`、`terminal` 和可选 `skills`，按 Host 维护 `ra-workspace-<host>` 一类托管 Service。一个 Service 的 `workspaces[]` 可包含多个 `workspace_ref`，各有 `host, channel, revision, members`。目录只提供有效项目，失联后撤回。当前实现以固定的 9 个文件和终端工具，或加上 2 个 Skills 工具进行组合。[OIS 现有实现](../../../internal/ois/workspace.go) · [OIC 现有声明](../../../internal/oic/workspace.go)
- **现有派发。** 通过 `POST /api/v1/exec` 同时提交 `service, action, arguments, expected_source` 和 `workspace: {workspace_ref, revision}`。使用 `Loom-Expected-Instance` 核验 OIS。发布名与预期来源、项目或修订不符时拒绝派发。保留原有 `content.v1`、取消和回执语义。
- **迁移要求。** 升级时以旧 OIS 身份、原 Service、原项目引用及已验证的实际绑定建立到新工作区及执行 Service 的明确映射。一个旧项目最多迁移一次。原有使用权不得扩大为管理权。可确定的旧选择继续落在原项目，新旧目录并存时同一能力不重复登记。无法证明同一绑定的选择标为待确认，禁止按名字或目录相似度改投。旧 Run 和回执保留原身份，已失效的引用不得绑到新建项目。人工 Service、普通 HTTP、既有 MCP 和独立单实例 App 的用法保持兼容。
