# loom-oi beta

让 Agent 通过 oi 调用不同机器上的受控能力。当前支持 HTTP API 和 MCP 两种接入方式；本版本以 MCP 为入口验证完整使用流程，未来会加入更多消费方式。

beta 使用固定配置直接连接 OIS、OIC 与独立 App。

**beta 已完成部署验收。** 首版终端工具可按运行指南部署。[首版验收报告](docs/reports/beta/acceptance-report.md)与[访问模式验证](docs/reports/beta/access-verification.md)分别记录原配置和后续默认配置的结果。Filesystem 与 Browser 的 25 个 Action 和宿主图像支持已在开发分支接通。各平台实测结果见[开发验证](docs/reports/oiapp-expansion/verification.md)。

官方 `shell` App 在 Linux 上使用 Bash，在 Windows 上使用 PowerShell 7。两端提供相同的 `exec_command` 和 `write_stdin`。示例 `workbench` 按固定通道发布两组工具，Agent 根据工具说明选用目标 Host 的命令语法。

## 工作区管理与自动发布

在 OIC 中配置 `workspace_manager` 的环境根和可用包，按需设置首次启动的默认项目。OIC 内置的 [Workspace OIApp](apps/workspace/README.md) 管理项目定义，按项目启动独立的 App 实例。每台已启用的 Host 有一个管理 Service，每个工作区各有一个执行 Service。项目改名或重启沿用同一 ID，删除会保留项目文件。新项目和配置示例见[本机 OIC 配置](scripts/workspace/oic.yaml)。

用 `python scripts/build-workspace.py --os linux --out build/workspace` 构建 OIS、OIC、官方 filesystem、shell 和 skills。Linux 包还包含本机 OIC 的容器入口和配置示例。Windows 使用 `--os windows` 和 PowerShell 7。

OIS 通过一次配对授予工作区访问权，也可以在服务端设置 `workspaces.credential_env`，指向专用的消费者令牌环境变量。每台 Host 仍通过设置了 `expected_host_id` 和 `credential_env` 的独立 Channel 接入。Channel 凭据、工作区凭据和管理员凭据应分别生成。

管理权限单独授予。可以在 OIS 配对页选择对应 Host 的管理 Service，或在 OIS 侧设置 `workspaces.management_credential_env`。消费者通过 HTTP 目录发现已授权的管理和执行入口，再调用各自发布的 Action。

### 原有固定项目的兼容方式

未启用管理 App 的旧 Host 可继续使用原配置。将可写 filesystem 的 `root`、shell 的 `default_cwd` 及可选 skills 的 `workspace` 设为同一项目目录。OIS 根据注册快照按 Host 维护 `ra-workspace-<host>`，在 HTTP 消费目录中列出各项目。

同一 Host 的多个项目使用不同 App 实例，按实际目录配对。可在 OIC 的 `workspace_roles` 下按 App 代码设置 `project` 短名，未命名时使用目录标识生成名称。设置 `disabled: true` 可排除某个实例。Skills 若已配置 `allowed_callers`，还需显式允许 `allow_managed_workspaces: true`。

OIS 默认使用 `<Host 短标识>.<项目名>` 作为 `workspace_ref`。可选的 `workspaces.host_projects` 映射为每台 Host 指定一个直接使用 Host 短标识的项目。例如 `host_projects: {office: default}` 让该机的 `default` 项目使用 `office`，其他项目仍使用 `office.<项目名>`。更改此映射会改变对应的项目引用，已有会话需要重新选择工作区。

## 使用

完整阅读路径见[文档导航](docs/README.md)，其中区分操作指南、项目规范、验收报告和讨论记录。

- [构建、部署和调用步骤](docs/guides/build-and-run.md)
- [HTTP API 调用](docs/spec/reference/ois-api.md#3-rest-执行)与 [MCP 接入](docs/spec/reference/ois-api.md#4-mcp-入口)
- [默认匿名接入与可选 HTTPS / Token](docs/guides/access-configuration.md)
- [访问模式切换的实测记录](docs/reports/beta/access-verification.md)
- [OIS 配置](examples/ois.yaml)、[Linux OIC](examples/oic.linux.yaml)、[Windows OIC](examples/oic.windows.yaml)
- [Shell App 构建说明](apps/shell/README.md) · [旧终端 App 迁移步骤](docs/guides/build-and-run.md#从旧终端-app-升级) · [独立 App 目录](apps/README.md)

```powershell
./scripts/build.ps1
./scripts/deploy.ps1 -SkipBuild
./scripts/acceptance-commands.ps1
```

构建需要 Go 1.25+，Windows 命令执行使用 PowerShell 7。默认部署使用 HTTP、无需 Token 或证书，运行状态保存在忽略提交的 `.local`。MCP 地址为 `http://121.199.175.151:25100/mcp/workbench`。需要时可分别启用 HTTPS 和 Token。

## 项目规范

后续开发从 [docs/spec/README.md](docs/spec/README.md) 进入，按改动范围查阅并维护规范：

- [目标与范围](docs/spec/goals/beta.md)、[概念模型](docs/spec/concepts/model.md)、[设计原则](docs/spec/principles/design.md)、[系统架构](docs/spec/architecture/system.md)
- [CLI](docs/spec/reference/cli.md)、[OIS API](docs/spec/reference/ois-api.md)、[OIS/OIC 配置](docs/spec/reference/configuration.md)
- [App YAML 与 runtime](docs/spec/reference/app-runtime.md)、[终端 Action](docs/spec/reference/terminal-actions.md)、[目录与工程约定](docs/spec/reference/repository.md)
- [Filesystem、Browser 的 25 个 Action、Schema 与 YAML](docs/spec/reference/oiapps/README.md)

## 设计材料与沿革

- [beta 已确认设计共识](docs/goal-shaping/current/beta/design.md)与[首版验收规格](docs/goal-shaping/current/beta/acceptance.md)
- [已归档的首轮设计](docs/goal-shaping/archive/beta/2026-11-10-first-flow/design.md)与[沟通笔记](docs/goal-shaping/archive/beta/2026-11-10-first-flow/notes.md)
- [Filesystem 与 Browser 封板快照](docs/goal-shaping/archive/oiapp-expansion/2026-11-20-initial-scope/design.md)与[发布验收清单](docs/goal-shaping/current/oiapp-expansion/acceptance.md)
- [归档：从 App YAML 到 Agent 调用](docs/goal-shaping/archive/beta/2026-11-10-first-flow/app-to-agent-walkthrough.md)
- [归档：固定调用链图](docs/goal-shaping/archive/beta/2026-11-10-first-flow/diagrams/2026-11-09-v2/README.md)与[早期多 Host 图集](docs/goal-shaping/archive/beta/2026-11-10-first-flow/diagrams/2026-11-09-v1/README.md)

项目规范维护当前口径，讨论归档保留演进过程，验收报告保留实际证据。CU、多目标路由、热更新和跨重启执行恢复不属于本版。
