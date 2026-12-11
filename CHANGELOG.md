# 更新记录

本项目所有值得记录的变更都写在这里。发布 tag 时，工作流会自动提取对应版本的条目，写进 GitHub Release 页面。

格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循语义化版本。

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
