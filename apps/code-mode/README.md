# Code Mode OIApp

OIC 运行这个独立进程。调用者把短程序交给 `execute`，或调用已发布的程序 Action。每次执行只看见本次委托的目录，子调用沿原请求回到负责授权和派发的宿主。调用者无须持有包管理权限。

## 构建和接入

运行 `cargo test --locked` 和 `cargo build --release --locked`。将构建的 `loom-code-mode` 与 [app.yaml](app.yaml) 放在同一目录。Windows 版在 Windows 上使用 `x86_64-pc-windows-msvc` 工具链构建，清单中的命令为 `./loom-code-mode.exe`。先用 `oic install <app.yaml>` 安装，再用 `oic run code-mode --set state_dir=<持久目录>` 启动。不同实例使用不同的目录，每个目录只交给一个活动进程。

[Registry 工作流](../../.github/workflows/registry.yml) 的 `windows-code-mode` 任务会解压待发布的 ZIP，用临时状态目录启动其中的程序。程序须报告 `ready` 和 `execute`，执行 `return 6*7` 得到 `42` 并正常退出，工作流才会上传该包。

由 OIS 为执行器所在通道启用 `delegate_actions: [code-mode.execute]` 并发布 `execute`。向作者另行开放程序管理 Action。以 [真实设备集成测试](../../internal/integration/code_mode_device_test.go) 为例，调用方只获得 `read_pair`，看不到 `save_program`。向调用方授权后再刷新工具目录。

## 程序接口

`input` 是调用输入。`tools.search` 和 `tools.describe` 查询委托目录，`tools.call` 调用单项。`tools.parallel` 只接受一个数组，包含 1 到 16 项，按输入顺序返回结果。传入多个参数、稀疏数组或混用命名字段会在派发前报错。下面的两个名称必须来自本次目录。

```lua
local results = tools.parallel({
  {id="local_read_file", args={path=input.first}},
  {id="local_read_file", args={path=input.second}}
})
return results
```

沙箱只开放 [sandbox.rs](src/sandbox.rs) 列出的 Lua 函数。源码上限为 65,536 字节，每次执行最多发起 64 个子调用，每批并发最多 16 个。Lua 钩子检查指令预算、取消信号和 90 秒时限。对外部已经产生的副作用，调用者需要按原请求核对。

临时 `execute` 可在两次只读查询之间调用 `tools.sleep(ms)`，每次传一个 不超过剩余等待预算的正整数，每次执行累计最多 15000 毫秒。取消会中断等待。沙箱不提供 `os`、`io` 或 `pcall`。先查 `tools.describe(name).input_schema` 核对参数。若签名要求 `arguments`，将业务参数放在该对象内，外层 `target` 只用于选择目标。收到拒绝后先检查目录和权限，避免原样重试。

例如，已取得操作号，且目录中有接受 `id` 并返回 `state` 的 `status` 读取工具时，可限次查询。尚未完成就交回原操作号和最近的结果，后续继续查同一操作。

```lua
local latest
for attempt = 1, 4 do
  if attempt > 1 then tools.sleep(1500) end
  latest = tools.call("status", {id=input.id})
  if latest.state ~= "running" then break end
end
return {id=input.id, latest=latest}
```

## 从草稿到发布

1. `save_program` 保存代码、输入 schema、说明和依赖，返回不可变修订。用 `get_program` 和 `list_programs` 查看。
2. `test_program` 使用模拟依赖试跑。`publish_program` 指定修订后刷新实例的 Action 清单。OIS 单独核对 Service 发布范围和调用权。
3. `list_executions` 查看执行与子调用记录。进程在执行中退出时保留未核实的状态，避免重复写入。
4. 用 `unpublish_program` 下架，再用 `delete_program` 退役。已受理的执行保留原修订。断点、重放和修订切换见 [worker 测试](tests/worker.rs)。

## 个人工具库

只需编写、验证和反复使用纯计算工具时，可为独立实例配置 `pure_library: true` 和专用 `state_dir`。此时使用[个人库清单约束](../../docs/spec/reference/code-mode.md#personal-library)缩小目录。One 的 `scripts/workbench.py` 已负责生成清单和配置。调度器不授予子调用、临时执行、访问文件或控制设备的权限。

例如用 `save_program` 保存 `{"id":"square","description":"计算 x 的平方","code":"return {square=input.x*input.x}"}`。用返回的 `revision` 和 `id` 调用 `test_program`，输入 `{"x":2}`，期望 `{"square":4}`。确认 `passed=true` 后再按同一修订调用 `publish_program`。个人库回执 `active=true` 表示作者可以通过 `run_program` 传入该修订和新对象 `{"x":3}`，取得 `result={"square":9}`。新草稿需重新验证，旧修订在发布切换或下架前保持生效。个人库不要求把每项程序对外发布为独立 Service。

## 持续程序

在 Windows 上运行 `python -B tests/continuous_worker.py -v`。脚本编译并启动 Rust 和 Go 两个 worker，以标准输入输出验证程序和虚拟设备。首次需先执行 `cargo fetch --locked`。它用 [Lua 示例](tests/continuous_worker.py)读取 16 × 8 灰度图，每步只提议一个方向。走到目标后必须在下一帧看见重叠才结束。停止、撤权、意图切换、过期和释放回执丢失均有独立断言。真实 OIS 和 OIC 另见 [同机与跨机联验](../../internal/integration)。

1. 为设备的四个成员 `capture_surface`、`input_step`、`stop_input`、`get_input_state` 配置同名依赖。每个依赖的 `service`、`action` 和 `expected_source` 与 OIS 成员一致。保存时的 `dependencies` 必须与实例 `approved_dependencies[程序名]` 中批准的依赖一致。只观察可省略输入权。OIS 另配持续执行策略，每次请求由 Host 注入授权，Lua 无权设置。
2. 发布后调用 `start_program`，传入不可变的 `revision`、`program_id`、唯一 `operation_id`、`surface_id`、`intent_revision=1`、`intent` 和程序配置 `input`。可选 `read_only=true` 限制本次仅观察。每轮等待 `interval_ms` 毫秒，默认 60，范围 10 至 1000。观察次数 `max_observations` 和输入步数 `max_steps` 独立核算。最后一帧只能验证，不能再发输入，观察耗尽时返回 `observation_budget_exhausted`。
3. 宿主每轮提供 `input.observation`、`input.settings`、`input.intent`、`input.state`、上次设备回执 `input.receipt` 和待发的 `input.step_seq`。Lua 返回对象，可含状态 `state`、短摘要 `summary`、一种短时操作提议或 `done=true`。提议须给出 `duration_ms`，可以组合 `keys` 与相对位移 `move`，单击 `click` 必须单独一步。每轮输出上限 8 KiB。宿主只持久化进度摘要，禁止程序直接调用工具。
4. `update_program` 提交原操作号、`request_id`、`expected_intent_revision`、递增一的 `intent_revision` 和完整 `intent`。设备新帧确认后 `effective_intent_revision` 才前进，旧意图下的 Lua 状态随之清空。切换程序、设备或授权范围需先停旧，再另行申请。
5. `get_program_state` 按原操作号查询。传入 `after` 轮次可看快照是否变化、合并的中间轮数和已持久化位置。每次执行有容量 8 的异步摘要队列，满时增加 `reports_dropped`。设备输入按 `steps` 和 `device_steps` 核对，`observed_after_step` 表示取得了后续帧。程序完成不代表现实目标已达成。
6. `stop_program` 阻断后续调度，另查 `fenced` 和 `release_confirmed`。失联、设备回执丢失或进程重启时保留缺口。重启后原操作显示 `unknown`，不会继续发输入。

### 连续观察和操作虚拟桌面

在 `sandbox-desktop` 上可以向 `start_program` 传入顶层字段 `"interaction_guard":"sandbox-selection"`。它在本次操作中固定有效，启动及每次更新均须传入布尔字段 `intent.watch` 与 `intent.finish`。两者不能同时开启。省略此护栏时，Code Mode 继续将意图交给相应程序解释。

- `watch=true` 时，运行时会在发送前拦截所有输入提议并终止违规程序。纯观察操作仍应在启动时设置 `read_only=true`，从授权中移除输入权限。
- `finish=true` 时只允许一次左键单击。漏点时终止并释放设备，布局变化或重复更新不会补发点击。两项均关闭时可持续移动和点选。护栏只接受指针移动和左键。
- 护栏根据设备后续帧生成摘要。只有本次操作发出单击、同一布局在对应步骤后显示选中标记时才返回 `selection_verified=true`。单次任务若发现已有选中状态，会以 `already_selected` 结束，`selection_verified=false`。另查设备释放回执，不能从选中状态推断已松手。可运行 `python -B tests/continuous_worker.py Selection -v` 验证违规操作、虚假报告和正常点选。

在 [共享虚拟桌面](../computer-use/README.md#共享虚拟桌面) 运行 [desktop-select.lua](examples/desktop-select.lua)。初始 `intent={}` 时，程序根据灰度样本估算控件中心和光标位置，每步最多移动 8 像素。居中后只单击一次，等到后续帧出现选中指示才报告 `selected`。布局修订变化会清空上次识别状态和输入回执，再从新画面定位。可加 `finish=true` 在选中后结束。

第二个操作用 `read_only=true` 及 `intent={"watch":true}` 观察同一画面。先停止前一个控制操作，再用新号和 `intent={"exercise":true}` 练习短时双键加移动。失焦或人工接管时设备主动释放，程序以 `interrupted` 结束。回执中的 `frame_age_ms` 是设备提交最近一步时距取样的时间，无法当作完整决策时延。`moves`、`key_steps` 和 `clicks` 分别统计输入类型，同一步可同时包含按键和移动。

在 OI 根目录指定两个 worker 绝对路径，运行 `go test -count=1 -run '^TestExecutionWorkersDesktop$' -v ./internal/integration`。该测试通过一个 OIS 分别连接一个或两个本机 OIC，验证变更布局后重新定位、观察授权、撤销、失焦和设备回执。测试只接入模拟设备。

### 从连续示范发现目标

在 Windows 上运行 `python -B tests/continuous_worker.py Discovery -v`。两个隔离的 [sandbox-discovery](../computer-use/README.md#连续示范) 进程各演示一次从不同方向接近目标的操作。测试器负责提交示范按键、核对设备步骤号并停止示范。它把每段 7 帧、6 步的记录交给 [discovery.lua](examples/discovery.lua)。输入中没有标注框、对象名称、预定灰度值或按键含义。

1. 用 `execute` 传入 `input.demonstrations` 数组。每段的 `frames` 按序提供 `samples,frame_ref,frame_seq,observed_after_step`，`steps` 提供 `key,frame_ref,step_seq`。一帧对应一次单键，最后一帧核实末次位移。程序拒绝重复帧、缺失动作、互相矛盾的按键效果和缺少不同起始视角的示范。
2. 程序从灰度直方图分开前景与底色，以图块四个区域的平均亮度识别候选。用图块宽度归一化位置，以多数图块的位移估算镜头运动，检查哪个图块跟随示范按键移动。两次接近后都要有唯一且相同的最近目标和一致的停靠距离。结果只含目标、受控图案、按键效果、距离、反例和样本计数。
3. 保存同一程序修订，用返回值作 `settings`，以 `test_program` 回放，再发布并把返回值用作 `start_program.input`。新进程复测时不传示范帧。每步先排除占用的位置及会越过停靠距离的输入，再比较剩余动作的距离收益和转向成本。目标丢失或重影时不输入，重现后先用连续两帧确认。预测位移未发生时报告 `effect unconfirmed` 并停下，直到收到新意图。新增反例只在当前意图内积累。发送 `intent.pause=true` 后继续观察，需要终止则撤权或调用 `stop_program` 并核对设备释放。
4. 在 OI 根目录设置 `LOOM_TEST_CODE_MODE` 和 `LOOM_TEST_COMPUTER_USE` 为构建产物绝对路径，执行 `go test -count=1 -v -run '^TestExecutionWorkersDiscovery$' ./internal/integration`。这会在同一个 OIC 及同机两个 OIC 的配置下分别运行示范、学习、回放、发布、控制、暂停与撤销。[联验入口](../../internal/integration/discovery_execution_test.go)

2026-12-28 按 `instance_ref` 授权复测。同一 OIC 和双 OIC 均在第 19 帧核实 7 步移动，从启动返回到进度核对约 0.85 秒。两个复测视角均在目标首次移动前后保持一格距离。单独在首步仍按住时撤权，设备报告 `held_at_stop`、`fenced` 和 `release_confirmed`，总输入为一步。计时包括轮询与分帧等待。本例使用手写 Lua、测试器示范、高对比方形图案、主要为静止背景的模拟画面。尚未验证模型自编识别器、自然画面、真人示范或物理异机控制。

### 让本地模型改写选步程序

在本目录先运行离线重放。它用已有的选步函数、Go 模拟设备和 Rust Code Mode 核对两份修订及三段轨迹，无须模型。每次重放都要指定新输出目录。

```powershell
python -B tests/discovery_author.py --replay tests/fixtures/discovery-qwen --output "$env:TEMP/selector-fixture"
```

如需生成新策略，另行准备本机 GGUF 和 llama.cpp。Windows 试验只启动隔离的模拟设备。模型进程只绑定本机回环地址，使用 CPU 和独立的短期凭据。

```powershell
$model = '../../../loom-one/data/local-inference'
python -B tests/discovery_author.py --gguf "$model/Qwen3.5-9B-Q4_K_M.gguf" --server "$model/llama/llama-server.exe" --output "$env:TEMP/selector-trial"
python -B tests/discovery_author.py --replay "$env:TEMP/selector-trial" --output "$env:TEMP/selector-replay"
```

[试验器](tests/discovery_author.py) 只把选步函数的输入契约、示范得出的移动向量和当前需求交给模型。模型独立编写 `choose(view)` 的函数体。手写控制器负责发现图案、核对预期位移、排除碰撞或越过停靠距离的候选。没有可行动作时直接停下。每份语法有效的草稿都保存成新的代码修订，先在无副作用的 `test_program` 中换键名回放，回放合格后才发布到模拟设备。离线试跑失败时提供实际偏移和失败动作，每阶段最多三次生成。

首次需求偏好水平靠近。第一版实际运行后逐帧重放，用设备执行的按键逐个核对回放。第二次要求在纵向移动的目标侧边停靠，模型获得第一版源码和回放记录。修订后先在同一起点复核，再在未参与生成的另一视角测试同一修订。模型最后阅读三份运行记录并评审。程序断言单独检查失去目标、重新保持距离、输入步数、帧与动作对应关系和松键。测试器负责将候选送审、发布到隔离模拟器和收回执行权。输出的 `generation-*`、`failure-*`、`revision-*`、`trial-*`、`holdout.json` 和 `review.json` 分开记录生成、失败、源码与摘要、逐帧核对、复测和评审。重放使用已记录的函数体重新执行，跳过推理。

2026-12-16 在本机 CPU 上运行 Qwen3.5-9B Q4_K_M。最初三轮共九份草稿因位移符号、候选顺序或停靠条件未通过试跑。改为控制器先筛掉不可行动作后，模型依据两次需求写出下列修订。示范用脚本输入，修改需求明确说明了目标纵向移动和改变靠近顺序。此处验证了模型按要求编程、读取回放和修改策略，未验证其能独立发现需求、编写整套感知程序或自主部署。

| 运行 | 步数 | 第 16 到 20 帧 | 核对 |
| --- | --- | --- | --- |
| 第一版 `f9943462` | 6 | 重合后持续丢失目标 | 设备确认释放 |
| 修订版 `0afaea3b` | 7 | 先发现位移，第 17 帧追一步，末三帧保持距离 | 设备确认释放 |
| 反向起点，仍用 `0afaea3b` | 7 | 方向相反，末三帧保持距离 | 设备确认释放 |

三次都在第 4 到 7 帧遮挡与同形干扰时暂停输入。模型评审只看回放摘要，不能据此独立核实模拟器内部状态。[随附记录](tests/fixtures/discovery-qwen) 保留当时的请求、函数体和评审。

2026-12-28 离线重放时，依赖改用 `instance_ref`，两次保存的修订号依次变为 `7e8888d5`、`593a86fd`。仅替换修订号即可复现历史两份源码记录及三段各 20 帧轨迹的全部摘要。已将 `checks.json` 更新为当前修订对应的 SHA-256，摘要计算用键名排序、无多余空格的 JSON。复测未调用模型。

### 视觉示教与跟随

在本目录运行 `python -B tests/continuous_worker.py Visual -v`。它启动真实的 Code Mode 和 computer-use 两个工作进程。后者使用独占的 `sandbox-vision` 模拟场景，只有灰度帧和设备回执进入程序。测试驱动器代替 OIC 在两者之间转发，另有 [真实 OIS/OIC 联验](../../internal/integration/visual_execution_test.go)。

1. **取样。** 在只读授权下拿到片段后，标注需要识别的目标、自己和工具栏的冷却与可用图案。将 [校准程序](examples/visual-teach.lua) 传给 `execute`。输入 `frames` 是二维灰度数组的列表，`labels` 将每个名称映射到至少两个不同帧的 `{frame,x,y,scale?}`，位置从 1 开始，`tolerance` 是允许的灰度偏差。不同标签不可混淆。此程序返回三段灰度模板和容差，不返回画面或标注坐标。
2. **复验。** 把结果合入[参数](examples/visual-follow.json)，把 [Lua 跟随程序](examples/visual-follow.lua) 保存成普通程序修订。用 `test_program` 传 `observation.samples`、`settings`、`intent` 和 `state` 回放。试验同时给出反例，检查镜头移动、两种缩放、没有可走方向、找不到自身或同时出现相反的技能提示时的行为。
3. **运行。** 验证后发布修订，在 OIS 批准的设备和按键范围内启动。用上述参数作 `input`，首轮 `intent` 给 `{"target":"river","reserve":false,"standoff":1}`。程序逐帧扫描模板，以自身的图案尺度估计相对位移。至少连续两帧匹配才跟随，遮挡或出现相同图案时停止追赶。脚下出现警示时先排除危险方向，再按接近程度、转向和距离比较剩余动作。没有可信的可用提示时不提议 `q`。
4. **更改。** 用 `update_program` 送入新意图 `{"target":"fern","reserve":true,"standoff":1}`，用新观察重新确认并保留技能。传 `{"pause":true}` 可停下观察。需要阻断和松键时调用 `stop_program` 或由授权方撤销，并核实设备回执。

在 OI 根目录设置 `LOOM_TEST_CODE_MODE`、`LOOM_TEST_COMPUTER_USE` 为两个本机编译产物的绝对路径，运行 `go test -count=1 -v -run '^TestExecutionWorkersVision$' ./internal/integration`。测试比较同一 OIC 与本机两个 OIC 实例的路由，核对切换目标和撤销结果。模板适配本例的条纹图案，标注由测试提供，警示区域的采样方式和可用按键需事先给定。此处未启用真实设备、模型自主发现目标、任意游戏三维感知或公网延迟测试。
