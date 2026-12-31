package appdocs

import (
	"embed"
	"strings"
)

//go:embed guides/*.md
var guides embed.FS

func guide(id, title, summary, keywords string) Entry {
	body, err := guides.ReadFile("guides/" + id + ".md")
	if err != nil {
		panic(err)
	}
	return NewEntry(Topic{App: "oi", Doc: id, Title: title, Summary: summary, Keywords: strings.Split(keywords, ",")}, string(body))
}

var platform = []Entry{
	guide("app-development", "开发 OIApp · 最小可运行示例", "从零开发工具，编写 app.yaml 和 Python worker，用 OIC 验证。", "OIApp,开发,开发应用,编写,自定义工具,quickstart,create an app,worker,入门"),
	guide("events", "订阅与接收事件 · v2 worker", "从获准的来源订阅，接收 event、幂等处理和确认。", "事件,接收事件,订阅,监听,event,subscribe,事件驱动,发布事件,回执"),
	guide("documentation", "给应用添加使用说明", "应用随包提供索引，或把已有的只读 docs Action 注册为来源。", "使用说明,帮助,文档,docs,index,说明书,documentation,应用指南"),
	guide("distribution", "上架 OIApp 和分发 Bundle", "把已验证的版本发布到 Registry，区分上架、安装和调用。", "上架,发布,registry,分发,release,软件源,交付,Bundle"),
	guide("manifest", "app.yaml 字段与 Action 输入", "清单根字段、Schema、参数映射和 handler 的约束。", "app.yaml,清单,参数,input_schema,handler,action,schema"),
	guide("worker", "worker 通信与错误处理", "stdio JSON Lines 协议及本机排错。", "stdio,JSON Lines,ready,invoke,call_id,错误,调试,协议"),
	guide("testing", "本机验证与接入 OIS", "验证清单、加载运行和授权实测。", "验证,调试,加载,测试,oic test,oic load,oic validate,接入"),
	guide("packaging", "OIApp 打包与版本", "交付清单、运行文件与版本化归档。", "打包,制品,压缩包,zip,packaging,版本"),
	guide("integration", "发现新工具并使用", "按任务找实例、说明和真实输入，再选择已授权的操作。", "工具,使用,新接入,能力,操作,discover,tool,调用"),
}

// Builtin returns the immutable platform reference, available without an OIC.
func Builtin() []Entry { return platform }
