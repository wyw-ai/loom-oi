# 合成声音中止模拟设备持续输入

[TestExecutionAudioInterrupt](audio_execution_test.go) 在 Windows 上启动 Python media-use、Rust Code Mode、Go computer-use 三个独立工作进程。OIS 和 OIC 是同一 Go 测试进程内的实际服务实例，走本机回环 HTTP 和通道。双 OIS 用临时共享 SQLite 和 miniredis。只启动 `sandbox` 模拟设备，不打开麦克风、播放器、桌面、账号或外部服务器。

## 复测

从 `loom-oi` 根目录运行。旁边应有 `loom-oi-apps/apps/media-use`，Python 环境应已有 Pillow。可直接指定两个已有构建产物的绝对路径，省略对应构建命令。临时目录须为可写的测试位置。

```powershell
$env:LOOM_TEST_MEDIA_PYTHON = (Get-Command python).Source
cargo build --offline --locked --manifest-path apps/code-mode/Cargo.toml
$env:LOOM_TEST_CODE_MODE = (Resolve-Path apps/code-mode/target/debug/loom-code-mode.exe).Path
$env:LOOM_TEST_COMPUTER_USE = Join-Path $env:TEMP "audio-test-computer-use.exe"
go -C apps/computer-use build -o $env:LOOM_TEST_COMPUTER_USE ./cmd/worker
go test ./internal/integration -run '^TestExecutionAudioInterrupt$' -count=5 -v
```

## 每轮核对

1. 在计时前从消费目录分别绑定 Code Mode 和 media-use，按 `instance_ref` 和消费身份向临时媒体库导入素材，只授予分析权。输入为五份预先合成的 16 kHz 单声道 PCM16 WAV，每份 240 ms。持续移动程序每轮提议模拟按下 `d` 100 ms，两次控制循环间等待 120 ms。
2. 在新的设备步骤已确认后，宿主向设备侧 OIS 提交一份片段，调用 `detect_sound`，核对回执所指的材料。控制侧 OIS 通过 Code Mode `execute` 运行手写 Lua，只给它观测与缺口。判定要求连续四个 60 ms 窗口依次为 600、600、1000、1000 Hz，容差各 10 Hz。
3. 倒序音、标记缺失 60–120 ms 的正序音、静音和末音为 980 Hz 的近似信号均须继续移动。完整约定音触发 Lua 返回 `stop=true`，测试宿主据此向控制侧调用 `stop_program`。若设备已自动松键才收到命令，`held_at_stop` 为假，验收失败。
4. 核实 `fenced`、`release_confirmed`、设备按键次数、步骤号和路由计数，按请求号复查媒体回执。迟到的意图更新须返回 HTTP 403。再等 400 ms，确认授权不再有效且设备与控制器都没有新增步骤。

## 2026-12-28 实例授权复测

三种部署各五轮，共 15 次完整约定音均在按键仍按下时停止，60 份对照均未触发停止。下表单位为毫秒，范围取五轮最小和最大值。

| 部署 | 片段提交至确认，中位数 | 片段提交至确认，范围 | Lua 返回至确认，范围 | 设备末步按住时长 |
| --- | ---: | ---: | ---: | ---: |
| 同一 OIC | 20.25 | 16.72–21.47 | 3.60–4.16 | 17–21 |
| 同机两个 OIC | 21.98 | 20.27–23.51 | 3.60–4.73 | 20–22 |
| 同机两个 OIC、两个 OIS | 49.70 | 44.33–53.14 | 29.99–39.80 | 28–46 |

## 证据边界

计时从提交**完整片段**到收到确认，包含分析、Lua 决策、停止调用和状态轮询。合成、录制、音频采样与片段到达耗时均未计入。设备内部的 `release_latency_ns` 可能因计时分辨率显示 0，此时仍用宿主单调时钟衡量端到端耗时。双 OIS 的停止命令仍需从控制侧转到设备侧。迁移初测每次轮询都重新查询目录，其中一轮在检测到中断前已到 100 ms 自动释放。上表为提前绑定目录后重新进行的五轮，沿用相同的 100 ms 门槛。结果受主机负载影响。

此用例验证约定音、受信测试宿主转发和模拟设备控制。尚未验证持续拾音、自然语言命令、One 自主决定是否干预、真人输入、真实游戏或异地网络下的延迟。
