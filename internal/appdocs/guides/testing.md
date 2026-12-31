# 本机到消费端

对照 app-development 的示例。先用 oic validate app.yaml 静态检查，再在已运行的 OIC 使用 oic load app.yaml 和 oic test hello.ping --input '{"name":"Ada"}'。重载已加载的实例用 oic reload <instance>。验证失败时先检查程序路径、worker 日志、handlers 及输入类型。

从 OIS 获取真实实例引用和已发布成员，再用消费端身份调用。HTTP 目录 GET /api/v1/consumer/instances，执行 POST /api/v1/exec，传 instance_ref、action、arguments 和 expected_source，后者取自对应 actions[].source。有实例 revision 时将其作为 expected_revision 传入，不要传 action_revision。MCP 用本次 tools/list 返回的真实名字。可见、已授权、运行就绪和实测成功分别检查。
