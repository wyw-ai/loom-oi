# 持续执行的三种部署方式 · 2026-12-16

Windows amd64 上的[回环试验](../../internal/integration/placement_test.go)使用真实 Code Mode 和 computer-use 子进程，仅操作 `sandbox` 的虚拟光标。两个 OIC 通过各自的 WebSocket 连接。双副本在同一测试进程中运行两个 OIS，分别持有控制和设备通道，使用临时 SQLite WAL、miniredis 与 Core 的实际转交路径。所有组件位于同一台电脑，未操作真实键鼠。

## 结果

每种配置启动 10 次，每次确认 3 步后由设备所属实例受理撤销，再分别核对程序终态和设备独立回执。每组 30 个观察、30 个有效输入，无上报队列丢弃、未知结果或超预算操作。仅对有效输入序列计数，未独立测媒体丢帧或断线补报。下表双数值按最近秩给出 P50 / P95。

| 绑定 | OIS 向设备派发 | OIC 双向总字节 | 最后一次采集到有效输入，毫秒 | 发出撤销到设备收到，毫秒 | 持键时设备收到到释放 |
| --- | ---: | ---: | ---: | ---: | --- |
| 同 OIC | 0 | 958227 | 1.188 / 1.717 | 0 / 0.543 | 低于计时分辨率 |
| 双 OIC、单 OIS | 70 | 1228837 | 1.045 / 1.670 | 0 / 0.567 | 低于计时分辨率 |
| 双 OIC、双 OIS | 70 | 2091479 | 46.020 / 56.562 | 5.671 / 6.759 | 低于计时分辨率 |

每个延时指标每组 10 个样本。帧龄与释放耗时在设备端按单调时钟计，撤销延时用同机墙钟差。三组均有 10 次持键中止，回执确认已释放，纳秒字段的 P50、P95 均读到 0。读数为 0 仅表示两次采样落在同一时钟刻度。OIC 总字节包括查询轮询、控制、进度及 WebSocket 帧开销，起止为首次启动前至最后回执核对。不同耗时带来的轮询次数不同。未计 HTTP 客户端、数据库和 Redis，未测离机字节。转发计数包含观察、输入和停止，按实际写入设备通道的调用累计。

首次启动到调用方看到首步分别为 19.532、14.757、114.571 毫秒。后续 9 次启动的 P50 / P95 分别为 18.239 / 21.549、18.269 / 21.241、88.209 / 110.950 毫秒。启动指标包含状态轮询，两个进程都已加载，未计安装与进程冷启动。

## 条件与复测

程序体为 `return {keys={'d'},duration_ms=100}`，周期 120 毫秒。仅授权 `device` 的固定观察、输入、查询及停止成员。允许按键 w、a、d，最多 240 次观察和 100 步输入，授权期 15 秒，单次持键至多 100 毫秒，帧龄上限 250 毫秒。试验按收到撤销 500 毫秒、设备释放 100 毫秒记录超预算次数。轮询等待单项结果的上限为 3 秒。程序体一致，固定来源中的设备通道不同，修订摘要随之变化。

| 项目 | 摘要 |
| --- | --- |
| Code Mode 调试可执行文件 SHA-256 | `d91af968b08146520f1d530bda065f955f575c929606e256ad0447ae5d952c4b` |
| computer-use 可执行文件 SHA-256 | `358cbce74db03237424defb89ed328f4b176d6cb74c2f1f19874e20666072da1` |
| 同 OIC 修订 | `ffc70b99202196d0dc0fb87200a59a71865564d3ccdee946b6ea00d91ebc2b75` |
| 双 OIC 修订 | `2dfa3b346d091452cf998d32f69a8487c24684326a77c20246e4bb8b8381f33b` |

将 `LOOM_TEST_CODE_MODE`、`LOOM_TEST_COMPUTER_USE` 指向相应可执行文件的绝对路径，在仓库根目录运行：

```powershell
go test ./internal/integration -run 'TestExecutionPlacement|TestExecutionWorkers' -count=1 -v
```

[故障试验](../../internal/integration/execution_test.go)在三种部署下覆盖重复意图、过时意图、撤销、同号换参、控制程序异常退出后拒绝旧操作及新操作重新取得独占设备。首次测得控制器异常退出到新操作首步约 253、259、468 毫秒，各 1 次，包括进程重载。尚未验证跨物理机、独立窗口随机标记、异地媒体输入、共同续签、断线补报或全部[联验故障项](../spec/goals/host-events.md#placement-trial)。

## Windows 设备切换 OIS 后的读取验证

2026-12-16 的历史记录中，Windows 测试 OIC 通过 SSH 转发先后连接 Linux 上的 B、C 两个 OIS。会话 `ses_b7ce2dab3bd4458da4fa21b2e4a832ac` 两次读到了设备改写的文件。该记录使用当时的配置。

2026-12-28 在 Windows 本机重新构建 OIS、OIC、filesystem、Code Mode 和 RA，使用独立 PostgreSQL 17、Redis 7、临时文件夹和模型测试替身。两个 OIS 进程共享同一部署身份。两端目录只授予 `filesystem.read_file` 和 `code-mode.execute`。设备首次通过 `oic install --run` 安装并以只读根目录运行 filesystem。RA 从实例目录固定执行器和来源，再从 Agent 的可用能力中选择文件实例的 `read_file`。测试停掉接在 B 的 OIC，等两端目录确认离线，改写文件后重启相同设备并连接 C。

本机会话 `ses_fe8049a13d984bd3b335d75dafcc13d6` 两次核对文件标记均通过，重连前后的实例引用及来源一致。两次运行均核实了 Core 传输、Code Mode 与读取调用的父子关系和文件内容。另一次在同机分进程走 `--paired` 握手，以回环 TCP 代替 SSH 和 Unix 套接字，两次核对也通过。此次未复测 Linux 容器和跨机转发。试验只覆盖显式断开后重连读取，未验证无缝切换、键鼠或跨机媒体。

### 同机复测

指定临时独占的 `LOOM_TEST_POSTGRES_URL`、`LOOM_TEST_REDIS_URL` 和 RA 可执行文件 `LOOM_TEST_BIN`。在仓库根目录运行下列命令，`$bin` 放置新构建的 OIS 和 OIC，另两个路径指向包含平台可执行文件的应用包清单。

```powershell
python -B scripts/e2e/replica_ra.py --ra ../loom-remote-agent --bin "$bin" --filesystem "$filesystemManifest" --code-mode "$codeModeManifest"
```

### 跨机复测入口

[Windows 端](../../scripts/e2e/replica_device.py) 需要 `--ra`、`--bin` 和 `--ports B C`，其中二进制目录包含 `oic.exe`、`filesystem.exe` 和 `loom-code-mode.exe`。在 `--` 后传入启动 [Linux 端](../../scripts/e2e/replica_host.py) 的 SSH 命令。将两个本机回环端口分别转到远端私有目录中的 `relay/ois-b.sock` 和 `relay/ois-c.sock`，保留标准输入输出供测试握手。

Linux 端传入 `--ra` 指向 RA 测试目录的上级、`--lock` 指向预加载的 Kit 发行锁、`--private` 指向测试用户拥有的空 0700 目录。容器使用锁中的 runtime、PostgreSQL 和 Redis 镜像。[双副本控制程序](../../scripts/e2e/replica_ra.py) 在容器内启动独立进程，不接入个人 OIC。
