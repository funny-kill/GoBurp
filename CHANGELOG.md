# 更新记录

本项目所有值得记录的变更都写在这里。发布 tag 时，工作流会自动提取对应版本的条目，写进 GitHub Release 页面。

格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循语义化版本。

## [1.2.0] - 2026-12-12

### 新增

- **Intruder 爆破模块**（Burp Intruder 的核心用法）：在请求模板里用 `§…§` 圈出要爆破的位置（`§` 里的原文就是默认值），可圈多处；`username=admin&password=§1§` 这样写即可。
- **两种攻击方式**：`sniper` 逐个替换单个位置（两边同段时用同一字典逐一遍历）、`ram` 把同一份字典同时填进所有位置（做撞库、同值复用）。
- **三种 Payload 来源**：字典（一行一个，支持去重）、数字区间（起始 / 结束，自动识别零填充宽度）、字符集枚举（字符集 + 最短 / 最长长度，可加前后缀）。
- **字典导入两条路**：把 `.txt` / `.csv` 直接拖进字典框（或拖到整张 Payload 卡上），也可以从「插入文件」的缓存里挑一个导入；单文件超 20MB、或内容含 `\0` 会拒绝。
- **并发与节奏控制**：worker 池并发（默认 10，上限 64）、每条之间的固定延迟、单请求超时（默认 15 秒）、连续失败 N 次自动停止（`stopAfter`，0 不启用）；跑的过程中可以随时停。
- **规模保护**：单任务硬上限 20 万条；超过 10 万条要勾「强制开跑」才会执行，避免手滑打出天文数字。
- **结果表**：按字典 / 枚举的原始序号排序（不按完成顺序，并发下也与字典顺序一致），可按「只看命中」过滤、只渲染前 1500 行保证不卡；顶部显示进度、命中数、停止原因。
- **命中判定**：状态码变化、响应长度差超过阈值、关键字包含、正则匹配，四种可任意组合（与基线请求对比）。
- **点结果行看报文**：弹层里分「请求 / 响应」两个分段，显示的是**实际发出**的报文（`Content-Length` 已按真实 body 重算），可复制、可一键重放。
- **命中进 History**：来源标记为 `intruder`，可在 History 页按来源过滤；MCP 的 `goburp_history_list` 同样支持 `intruder`。
- 新增 `GET /api/files/text`：把缓存文件的文本读回来，供字典导入使用（超过 8MB 只取前 8MB 并标注截断）。

### 修复

- **字典框占位提示看不清**：原来是一整行用 `；` 连起来的长句，在 320px 侧栏里被裁切、还带横向滚动条。改成多行短句，并让输入框 `white-space: pre-wrap`，长 payload 自动折行不再横向滚动。

### 说明

- 爆破会真实发出大量请求，请只在授权范围内的目标上使用；并发与延迟调低一些对目标更友好。
- 结果详情只保留最近 200 条的完整报文（单条响应最多截 48KB），超出窗口的旧记录只能看摘要，重放时会按模板本地还原请求。

## [1.1.0] - 2026-12-11

### 新增

- **内置 MCP 服务**：走 Streamable HTTP（`POST /mcp`，协议版本 `2025-06-18`），无状态 JSON-RPC，其他 Agent 可以直接调用 GoBurp 的发包、编解码、加解密、History、代理、拦截、文件下载能力，不用装 SDK，也不依赖浏览器界面。
- **14 个工具**：`goburp_send`（发原始报文，自动按真实 body 长度重算 Content-Length，可打 HTTPS）、`goburp_build`、`goburp_parse`、`goburp_convert`（curl / raw / JSON / urlencoded 互转）、`goburp_crypto`（b64 / url / hex / AES / JWT 等）、`goburp_history_list`、`goburp_history_get`、`goburp_proxy_state`、`goburp_proxy_start`、`goburp_proxy_stop`、`goburp_proxy_config`、`goburp_intercept_list`、`goburp_intercept_resolve`、`goburp_files_list`。全部复用界面同一套内部实现，没有引入第三方 MCP SDK。
- **控制台新增「MCP」页签**：展示接入地址（一键复制）、协议版本与工具数、三种接入片段（Claude Code 命令 / `mcp.json` 配置 / `curl` 自测，点代码块即复制），以及 14 个工具的卡片说明。
- `GET /api/mcp/info` 暴露接入信息，方便脚本和界面共用。
- MCP 发出的请求默认记进 History，来源标 `mcp`；History 的来源过滤下拉增加 `mcp`。
- 启动横幅额外打印 MCP 接入地址。

### 修复

- **拦截改包后转发目标不对**：拦截里改过报文再放行时，转发目标与 History 记录仍在用改前的 URL / Host。现在按改后的报文重算 scheme、Host 与完整 URL，转发会打到改后的目标，History 里显示的也是改后的地址。

### 说明

- MCP 服务与界面共用同一个监听端口，安全边界同现有控制台：默认只监听本机，不要直接暴露到公网。

## [1.0.0] - 2026-12-03

### 新增

- 首个版本：Repeater 手动发包、抓包代理（含 HTTPS 解密与证书签发）、History、加解密工具台、一键格式转换、Host 碰撞（连 IP 打指定域名）、选中文本右键编码、右键插入文件。
- 拦截改包：待处理请求列表，中间分割线可拖动，双击复位，`←/→` 微调。
- 单文件可执行、零依赖；Windows / macOS / Linux × amd64 / arm64 六个平台产物随 tag 自动构建并挂到 Release。
