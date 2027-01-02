# loom-oi

基础 App 与 Workspace Bundle 的 Loom DevOps 发布输入由
`scripts/build-devops-input.py` 和 `deploy/release.py` 构建。不可变制品、
来源绑定探针和站点审批边界见 `docs/devops.md`。

OI 让不同机器上的应用发布能力，供获准的 Agent、程序和其他应用发现与调用。OIS 管 Service、固定来源、授权和路由。独立 OIC 管设备、包、实例和 worker。已有程序可嵌入 OIC SDK。业务逻辑留在应用内，OI 可以独立运行。

## 首次使用

在安装了 Docker Compose 的机器上克隆本仓库，进入根目录执行以下命令。

```sh
docker compose up -d
docker compose ps
docker compose logs --tail=30 devops
```

首次构建从官方公开仓库获取固定版本的代码和依赖。看到 `DevOps ready` 后，在自己的终端执行 `docker compose exec devops cat /state/devops/console.token`，用显示的令牌登录 [DevOps 管理台](http://127.0.0.1:8850/)。令牌只用于本地登录，请勿转发。

标准安装会准备 PostgreSQL、Redis、OIS、OIC、可读写的本机工作区（文件、Shell、技能）和 Code Mode。DevOps 默认带管理台、执行器、OIApp 和官方软件源。要与 Agent 对话，可在应用商店安装 Remote Agent。完成后在本机读取 `/state/devops/ra.token`，打开 [RA](http://127.0.0.1:7331/webui/)。模型凭据单独配置。使用 DeepSeek 时可在启动前设置 `DEEPSEEK_API_KEY`。

只克隆 [Remote Agent](https://github.com/wyw-ai/loom-remote-agent) 并执行相同的 Compose 命令，也会准备这套环境，并由 DevOps 安装 RA。两个入口共用本机 `loom-seed` 项目和卷。已有标准环境优先在原管理台继续安装，其他现有环境按[复用规则](docs/spec/reference/application-deployment.md#standard)核对。端口冲突时可以设置 `LOOM_DEVOPS_PORT` 和 `LOOM_WEB_PORT`。停止请用 `docker compose down` 并保留数据卷。

启动前可用 `LOOM_SEED_INSTALL` 选择一个商店条目。填写 `loom/ra`，或用 `ra` 简写，都表示请求 DevOps 安装 Remote Agent。要使用其他软件源，填写实际的 `软件源/条目ID`。例如交付目录中带有非官方应用 `editor` 时可指定 `delivery/editor`。DevOps 先复用已有服务，检查应用清单，按依赖顺序安装同源中唯一可用的缺失提供方。未指定时，OI 仓库仅启动基础环境，RA 仓库还会安装 RA。指定的条目无法安装时，可打开管理台核对来源、缺少的制品或运行条件，再继续安装。

标准环境自带[本机 Registry 与包构建服务](docs/spec/reference/application-deployment.md#registry)。在 DevOps 预览并构建 OIApp 或 Bundle 后，可核对候选再上架。上架不改变已有设备的安装版本。

官方软件源的「Loom 全家桶」包含 PostgreSQL、Redis、OIS、OIC、Registry、RA、Chat 和 DevOps。安装时会复用已就绪的服务，首次启动和安装这套公开应用都无需登录 GitHub。

需要额外应用时，在 DevOps「设置 → 软件源管理」添加对应的软件源。私有源需要在「设置 → GitHub App 绑定」授权读取目录仓库和要安装的应用仓库。绑定 GitHub 不会自动订阅软件源，各源的套件独立安装。

离线发行方可提供[只读交付目录](docs/spec/reference/application-deployment.md#delivery)。工作区 Shell 按容器账号运行，标准安装面向可信的本地操作者，未向容器挂载宿主机 Docker 套接字。

## 选择接入方式

| 需要做什么 | 从哪里开始 |
| --- | --- |
| 给同一部署的多款应用提供个人登录 | 在 OIS 启用 [Loom Login](docs/spec/reference/loom-login.md)。每款应用各自管理用户权限。 |
| 查看已授权目录，调用或订阅 | [HTTP API、MCP 与 SSE](docs/spec/reference/ois-api.md)。HTTP 和 MCP 调用 Action，SSE 下行交付获准事件。 |
| 让设备或已有服务提供能力 | [独立 OIC](docs/spec/reference/cli.md) 与 [Go SDK](sdk/oic/README.md) 使用 WS/WSS。[Rust SDK](sdk/rust/README.md) 可复用宿主的 Core，通过 Redis Streams 接入 OIS。 |
| 从设备上的事件调用已有 Action | [应用清单与订阅](docs/spec/reference/app-events.md) · [微信和 Today Use 联验](docs/spec/goals/host-events.md#wechat-today-use)。 |
| 部署工作区、安装应用、发布程序 | [Workspace](apps/workspace/README.md) · [内置管理 App、Bundle 和可选 Registry](docs/spec/reference/packages.md) · [Code Mode](apps/code-mode/README.md)。 |
| 同时使用 Remote Agent | [双向接入](docs/spec/architecture/host-events.md) · [工作区与普通 Service](docs/spec/reference/ra-workspaces.md) · [多台设备上的同名操作](docs/spec/goals/ra-workspaces.md#environment-targets) · [RA 管理与自身维护](docs/spec/reference/remote-agent.md)。 |

## 单独构建工作区发行包

安装 Go 1.26+ 和 Python 3，把 [loom-core](https://github.com/wyw-ai/loom-core) 与本仓库放在同一父目录。按目标平台构建发行目录。Windows 上使用 Shell App 还需要 PowerShell 7。

```powershell
python scripts/build-workspace.py --os windows --out build/standalone
./build/standalone/install.ps1 -Workspace C:/work/loom
```

在 Linux 上使用 `--os linux`，进入构建出的目录后，选择 `./install.sh --workspace /absolute/path` 或 `docker compose up -d --build`。检查 [Compose 定义](scripts/standalone/compose.yaml)中的端口和挂载，容器中的 OIC 只能使用实际挂载的环境。独立安装脚本会创建本地 OIS 与 OIC，按需初始化工作区。指定项目根前先确认目录范围，状态和凭据放在项目之外。

只需把另一台机器接到已有 OIS 时，在这台机器上用 `oic connect <url>`，由管理员确认配对范围。设备上线、管理设备、发布应用与消费 Service 分别授权。可以先不配 Registry。要管理项目时在该 Host 安装[工作区组合](scripts/workspace/bundle.yaml)，核对管理入口和各工作区的执行入口。

从 Registry 安装的 App 和 Bundle 默认自动检查更新，等待你确认。运行 `oic packages` 看上次检查结果，`oic updates` 立即检查。可逐项选择手动检查、提醒或空闲升级，也可让已获委托的 Agent 预览和执行。参见[设备更新与回滚](docs/spec/reference/packages.md#device-updates)。

## 开发与验证

- [规范入口](docs/spec/README.md)列出当前接口、设计边界、实现依据和待验证场景。[架构与部署](docs/spec/architecture/system.md)说明各进程的职责和数据流。
- [文档导航](docs/README.md)区分构建指南、已确认的目标和历史验收。首版双机脚本绑定特定示例环境，不用于新装。
- [独立 App 目录](apps/README.md)和[应用清单与协议](docs/spec/reference/app-runtime.md)说明如何接入新应用。
