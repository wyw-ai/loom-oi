# 常驻 worker

每行一个 UTF-8 JSON 对象，输出及时 flush，日志走 stderr。先收 start（protocol=1 和 config），返回 {"type":"ready","protocol":1,"handlers":["ping"]}。清单 v2 仍用协议 1。调用帧含 type=invoke、call_id、handler、input 和 context。每个调用以原 call_id 发 type=result 和 result 或 type=error 和 error（code、message）。一个进程可连续处理多次调用；不要每次退出。业务代码不能伪造调用者身份。遇到取消按调用 ID 停止对应工作。

完整示例见 app-development。若处理事件见 events。
