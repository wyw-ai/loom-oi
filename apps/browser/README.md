# Browser oiapp

Browser 的 21 个 Action 共用一个 stdio worker。每个会话启动带沙箱的独立无头 Chromium，使用专用 profile。解压对应平台的发行包，将其中的 `app.yaml` 交给 OIC 加载。程序目录可以只读，状态和 profile 放在服务账户能读写的私有本机目录。人工接管只能由不同于会话所有者的可信身份凭一次性 token 认领，并在会话开始关闭时立即失效。

## 构建与验证

原生构建基线为 Node.js 24.13.0 x64，目标系统为 Windows 11 x64 和 Ubuntu 24.04 x64。在 Linux 上使用非 root 账户、可用的 Chromium 沙箱和系统共享库。主机管理员可用 `npx playwright-core install-deps chromium` 安装所需系统库。

容器内运行而宿主镜像不提供这些系统库时，发行流程可把与基础镜像同发行版的共享库闭包并入包内 `runtime-libs/`，保持根文件系统布局（`lib/<triple>`、`usr/lib/<triple>`，如 `usr/lib/x86_64-linux-gnu`）。worker 启动时把当前平台存在的这两个目录加入 Chromium 的 `LD_LIBRARY_PATH`；目录不存在则不做任何事。库闭包不得包含 glibc 家族文件，也不得覆盖基础镜像已有的库。发布工具若支持依赖层，应以其摘要固定该目录。

基础镜像没有字体时，同一层可放入 `etc/fonts/fonts.conf`（其中的字体目录指向层内 `usr/share/fonts`）与字体文件；worker 发现该文件后把它设为 `FONTCONFIG_FILE`，否则不做任何事。没有字体，Chromium 仍能读取 DOM，但截图里不渲染文字。

worker 在报告 ready 之前先用同一配置实际启动并关闭一次 Chromium。启动失败时实例不会就绪，OIC 日志给出分类原因：`BROWSER_RUNTIME_MISSING`（缺某个系统库）、`BROWSER_SANDBOX_UNAVAILABLE`（宿主禁止非特权 user namespace，且无 SUID 沙箱）、`BROWSER_EXECUTABLE_MISSING`（包内缺 Chromium）、`BROWSER_START_FAILED`。因此运行健康即代表 Chromium 可启动。

worker 内的 Chromium 启动依次排队（自检与 `create_session` 共用同一队列）。同时到达的多个 `create_session` 各自登记会话后等待，启动预算从真正开始启动时计算，排队不占用调用方的 `timeout_ms`；排队期间被取消或已进入关闭的会话在轮到时直接跳过，不会启动 Chromium，其 profile 随即释放。未分类的瞬时启动失败以剩余预算重试一次，已分类的运行库、沙箱、可执行文件错误直接报告。设置 `OI_BROWSER_TEST_LAUNCH_TRACE=1` 时 worker 日志记录每次启动的开始与结束，供测试核对不重叠。

```sh
npm ci
npm run install-browser
npm test
npm run package
```

安装命令将 Playwright 锁定的 Chromium 下载到本 App 的 `browsers/`。加载 App 时不下载浏览器，创建会话时启动包内程序。打包脚本针对当前原生系统生成 `dist/browser-windows-x64.zip` 或 `dist/browser-linux-x64.tar.gz`。包内包含 Node、`worker/main.cjs`、`worker/node_modules`、Chromium、契约、许可证和文件校验和。脚本实际启动浏览器核对版本，将构建输入 SHA-256 和可取得的源码 commit 写入 `release-lock.json`。在脱离 Git 的构建目录，可通过 `OI_SOURCE_COMMIT` 传入原检出版本。Node 许可证来自安装目录或随源码提供的对应版本，`OI_NODE_LICENSE` 可显式指定。

解压后，可在源码目录把 `OI_BROWSER_TEST_ROOT` 设为包含 `app.yaml` 的解压目录，再运行 `npm test`。同一组测试将调用归档内的 Node 和 worker。Linux 清单启动 `./runtime/node ./worker/main.cjs`，Windows 清单启动 `./runtime/node.exe ./worker/main.cjs`。

## 配置与调用

在 OIC 中至少配置 `app_config.browser.state_dir`，再在 OIS 绑定需要开放的 Action。启动前创建状态目录。Linux 要求当前账户拥有该目录，权限设为 0700。Windows 要求私有 DACL，目录所有者与允许访问的主体限定为当前服务账户、SYSTEM 或本机 Administrators。持久 profile 使用独立目录和别名，名单须同时匹配可信的 `access_identity` 和 `instance_ref`。使用同一 profile 新建会话可复用网站登录态。[配置及 21 项输入输出契约](contract/schemas.json)

`chromium_sandbox` 默认 `true`，每个 Chromium 进程使用自身沙箱。只有当 worker 的运行时事实满足强隔离 Linux 容器边界（非 root、只读根文件系统、丢弃全部 capabilities、`no-new-privileges`）时，站点才可显式设为 `false`；worker 在就绪前校验这些事实，不满足则不加载。此时 Chromium 失去进程内沙箱，容器成为唯一边界；worker 日志会记录 `sandbox=off`。

`screenshot` 使用 `content.v1` 交付一帧可见视口图像。显式 CSS 像素 `clip` 返回原像素无损 PNG。网页 confirm 等原生弹窗可用 `handle_dialog` 处理，再用 `list_tabs` 查询原操作的终态。网页文件上传下载、整页截图和系统桌面不在此 App 的接口范围内。

遇到需要普通人工验证的页面时，会话所有者调用 `create_handoff`，获得一次性、短时的持有凭证。操作者用自己的可信调用身份执行 `claim_handoff`，之后只对该 session 获得操作权；原所有者的页面变更被 `HANDOFF_ACTIVE` 拒绝，但仍可观察、关闭会话或随时 `end_handoff` 撤销。凭证默认 5 分钟、最长 15 分钟，worker 只保存 SHA-256 摘要，认领、结束、过期或关闭 session 后立即失效。该协议传递的是同一受控 session 的临时操作权，不提供宿主桌面、任意 CDP 或绕过网站验证的能力。
