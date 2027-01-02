# Loom Login

同一部署内，OIS 可选地为多个有服务端的 Loom 应用确认人的身份。按 `(issuer, subject)` 识别人，`name` 只供显示。应用自行决定是否接纳及是否授予管理员权限。协议仅支持已登记的保密客户端，不提供 OIDC 发现、ID Token 或通用访问令牌。

登录与 OIS 的[管理、消费和设备接入](ois-api.md)分别验证。应用仍需区分委托人、实际执行的 Agent 和工具的调用凭据。Memory 管理人物关系与信任，RA 负责工具三态，OIS 按实例与成员授权。参见[目标与验收](../goals/host-events.md#loom-login)。

## 配置

省略 `loom_login` 即关闭。启用时必须通过 `admin.token_env` 或 `admin.token_file` 设置独立的 OIS 管理凭据，避免以匿名模式公开管理路由。下例用于回环开发。

```yaml
version: 1
server:
  listen: 127.0.0.1:18680
  public_url: http://localhost:18680
admin:
  token_env: OIS_ADMIN
loom_login:
  issuer: http://localhost:18680
  users:
    alice: {name: 小林, token_env: ALICE_TOKEN}
    bob: {name: 小叶, token_env: BOB_TOKEN}
  clients:
    ra:
      secret_env: RA_SECRET
      redirect_uris: ['http://127.0.0.1:18681/api/loom-login/callback']
    devops:
      secret_env: DEVOPS_SECRET
      redirect_uris: ['http://127.0.0.1:18682/api/loom-login/callback']
```

- `issuer` 必须等于 OIS 的公开源地址，只有协议、主机和可选端口，不带末尾斜线。发行方和回调地址使用小写主机名，省略 HTTPS 的默认端口 443 和 HTTP 的默认端口 80。生产环境使用 [OIS HTTPS 监听](configuration.md)，保持请求 Host 与发行方一致。仅本机开发允许回环 HTTP，请求的对端也必须来自回环。转发头不能替代 TLS 或回环检查。
- `users` 的键是稳定的主体 ID，`clients` 的键是客户端 ID。使用 1 至 128 个字母、数字、点、下划线或连字符，以 ASCII 字母或数字开头。新用户分配新 ID，停用后的 ID 不转给他人。回调必须逐项登记完整地址和固定路径，不允许通配符、用户信息、查询串或片段。
- 每人、每客户端各自生成独立随机凭据，避免与任何 OI 凭据复用。只配置环境变量名，值使用 32 至 256 个可见 ASCII 字符，不含空格。可在 PowerShell 7.4 中为每个变量分别执行类似 `$env:ALICE_TOKEN = [Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))` 的命令。通过私密渠道仅向本人交付个人令牌，应用后端仅持有自己的客户端密钥。
- 设置变量后执行 `ois --config ois.yaml start --foreground`。增删用户或客户端、轮换凭据后重启。生产中让登录使用独立的可信主机名，浏览器 Cookie 不隔离同一主机的不同端口。

## 从应用进入

1. 应用后端生成独立的随机 `state`（32 字节编码为 64 个十六进制字符）和 PKCE `code_verifier`（43 至 128 个 ASCII 字母、数字或 `-._~`）。将它们与发起浏览器的一次登录绑定，短时保存。用 SHA-256 计算验证串摘要，按无填充 base64url 编码得到 `code_challenge`。浏览器顶层导航至发行方 `GET /loom-login/authorize`，查询串包含且只包含 `client_id`、`redirect_uri`、`state`、`code_challenge`、`code_challenge_method=S256`，每项仅一次。
2. OIS 按原文精确匹配客户端和回调。已有会话时直接继续，否则本人在 OIS 的页面输入个人令牌。浏览器向原地址同源提交表单，字段为 `token`。完成后返回 303，目标为已登记的回调地址，查询串含 `code` 和原 `state`。不向未验证地址跳转。
3. 应用先核验浏览器、有效期与一次性 `state`，再由后端向固定发行方 `POST /loom-login/exchange`。只用 `application/json`，不要从浏览器调用。请求与成功响应的格式如下。

```json
{"client_id":"ra","client_secret":"<应用密钥>","redirect_uri":"http://127.0.0.1:18681/api/loom-login/callback","code":"<收到的码>","code_verifier":"<原验证串>"}
```

```json
{"actor":{"issuer":"http://localhost:18680","subject":"alice"},"name":"小林"}
```

4. 应用核对发行方后，按精确身份建立本地会话。交换失败时从应用重新发起。授权码有效期 60 秒，绑定登录会话、客户端、回调与 PKCE，最多使用一次。日志不要记录表单、查询串、密钥、Cookie 或交换内容。

## 注销和多副本部署

发行方使用仅本主机的 HttpOnly、SameSite=Lax 会话 Cookie，HTTPS 下附加 Secure。登录会话最多 8 小时。访问发行方 `GET /loom-login/` 核对身份，使用同源表单 `POST /loom-login/logout` 退出。注销后本会话及关联的未兑换码失效。已经建立的各应用会话由各自应用独立过期与撤销，切换账号时也要在应用内退出。

登录使用 OIS 当前的存储方式，无需另配登录服务。

- 未配置 Core 时，登录状态只在本进程内有效，重启后重新登录。启用本地 Core 时复用单机 SQLite，有效会话随数据库保留。
- 多副本按 [Core 与共享部署](configuration.md#core-与共享部署) 配置同一 PostgreSQL 数据库、`core.realm`、`core.endpoint` 和 Redis。所有副本使用同一公开源、用户、客户端、回调和对应凭据，各自保留本机控制目录。配置示例见下方。入口保留原始 Host，HTTPS 请求须以 TLS 到达 OIS。登录、授权、交换和退出可以分别到任意副本，无需粘性会话。
- 从进程内存切换到共享存储时，先将统一登录入口切到使用共享库的副本。仅在原进程内存中的会话和未兑换码需要重新登录获取。此后滚动替换副本保留未过期的共享会话和授权码。变更登录配置时，先让仍使用旧凭据的副本退出流量，确保在服副本配置一致。删除用户或轮换个人令牌后，更新后的副本拒绝其旧会话和授权码。轮换客户端密钥或移除回调后，原授权码不能在新配置下兑换。仅更改显示名不改变身份。

```yaml
core:
  realm: example
  endpoint: ois
  database_env: OIS_POSTGRES_URL
  redis_url_env: OIS_REDIS_URL
```

[登录记录](../../../internal/ois/loom_login_store.go)按部署命名空间与发行方隔离。OIS 只保留 Cookie 和授权码的摘要、凭据绑定校验值及必要的授权信息，不保存原始令牌、密钥或验证串。每个作用域最多保留 4096 个会话和 4096 个授权码，办理时清理已过期记录。PostgreSQL 使用数据库时钟。同一作用域的兑换、退出和换号在数据库事务中串行生效，同一码只允许一次兑换。存储不可用时返回 HTTP 503，不能把失败的退出当成已注销。恢复后重新发起登录或退出。
