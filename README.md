# GoBurp

![Go](https://img.shields.io/badge/Go-1.26%2B-00ADD8) ![Platform](https://img.shields.io/badge/platform-Windows%20%7C%20macOS%20%7C%20Linux-lightgrey) ![License](https://img.shields.io/badge/license-MIT-blue) ![release](https://img.shields.io/github/v/release/funny-kill/GoBurp)

用 Go 写的一个类 Burp Suite 的发包 / 抓包工具。单个 exe，零依赖，界面在浏览器里操作。

[![GoBurp Repeater 界面](docs/screenshots/repeater.png)](https://raw.githubusercontent.com/funny-kill/GoBurp/main/docs/screenshots/repeater.png)

> 仅供授权范围内的安全测试与自有系统调试使用，详见文末[免责声明](#免责声明)。

各版本改了什么见 [CHANGELOG.md](CHANGELOG.md)，Release 页面上的「更新记录」就是从这里抽的。

## 快速开始

不想编译就去 [Releases](https://github.com/funny-kill/GoBurp/releases/latest) 下对应平台的文件，直接运行（macOS / Linux 先 `chmod +x`）；想自己编译见下一节。

| 文件 | 平台 |
| --- | --- |
| `GoBurp-windows-amd64.exe` | Windows x64 |
| `GoBurp-windows-arm64.exe` | Windows on ARM |
| `GoBurp-darwin-amd64` | macOS Intel |
| `GoBurp-darwin-arm64` | macOS Apple Silicon |
| `GoBurp-linux-amd64` | Linux x64 |
| `GoBurp-linux-arm64` | Linux ARM64 |

## 运行

双击 `GoBurp.exe` 即可：会弹出一个控制台窗口，同时自动用默认浏览器打开控制台界面。

```
  ◆  GoBurp v1.3.0 —— HTTP 发包 / 抓包工具
  ────────────────────────────────────────────
   控制台   http://127.0.0.1:8899/
   MCP      http://127.0.0.1:8899/mcp   （给其他 Agent 调用）
   CA 证书  C:\Users\你\.goburp\goburp-ca.crt
   数据目录 C:\Users\你\.goburp
  ────────────────────────────────────────────
```

关闭控制台窗口即退出程序。

命令行参数：

| 参数 | 默认 | 说明 |
| --- | --- | --- |
| `-port` | `8899` | 控制台端口，被占用会自动顺延 |
| `-no-browser` | `false` | 启动后不自动打开浏览器 |

自己编译（需要 Go 1.26+，无第三方依赖，前端已 `go:embed` 进二进制）：

```bash
git clone https://github.com/funny-kill/GoBurp.git
cd go-burp
go build -trimpath -ldflags "-s -w" -o dist/GoBurp.exe .   # Windows
go build -trimpath -ldflags "-s -w" -o dist/goburp .       # macOS / Linux
```

Windows 上也可以直接双击 `run.bat`，它会编译到 `dist\` 再启动。

交叉编译示例：

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/GoBurp.exe .
```

## 功能

### Repeater —— 手动发包

- 直接编辑原始 HTTP 报文，所见即所发；`Ctrl + Enter` 发送
- 工具栏「自动换行」开关（默认开启，偏好存在浏览器本地）：开启后超长单行（长 JSON、大参数）自动折行，不再横向滚动；关闭则恢复单行 + 横向滚动条。开关全局生效，拦截改包、断点替换报文、加解密、Intruder 模板等文本编辑区一并跟随
- 粘一个 URL 到地址栏回车，自动生成请求模板
- 改包后自动重算 `Content-Length`，不用手动数字节
- 响应 6 种视图：**Pretty**（自动美化 JSON / XML）、**JSON**（可折叠树）、**Raw**（原始报文）、**Hex**（十六进制）、**Headers**（响应头表格）、**Render**（按 HTML 渲染）
- 响应工具栏「敏感信息」：一键提取响应正文里的**手机号、用户名、身份证号、邮箱、银行卡号、IP 地址、URL 链接、密钥 / Token**（用户名支持 `username` / `user_name` / `account` / `nickname` / `login` / `real_name` 等字段、中文键名与 XML 标签；URL 支持 http / https / ftp；Token 支持 JWT、Bearer、常见 API Key 及 `password` / `token` / `secret` 字段），按类别分页签显示条数，表格列出 `#` 与具体内容，底部支持正则搜索；末尾「JSON」页签给出分组 JSON 列表（`{ total, groups: [{ type, label, count, values }] }`），也可一键复制 JSON
- 右上角 `⧉` 一键复制当前视图内容
- 自动处理 chunked 与 gzip / deflate

### 一键格式转换

请求报文区点「转换 ▾」，按当前报文一键转格式（转换后会自动重算 `Content-Length`）。

**源格式自动识别，可任意互转**：JSON / 表单 / XML / URL 参数 / 纯文本五种源类型先统一解析成中间结构，再输出成目标格式，所以「表单 → XML」「XML → 表单」「参数 → JSON」都能直接转，不需要先转成 JSON 绕一圈。

| 菜单项 | 作用 |
| --- | --- |
| 请求体 → JSON | 任意源格式 → 2 空格缩进 JSON；源本身是 JSON 时只做美化 |
| 请求体 → 表单 | 任意源格式 → `a=1&b=2`；嵌套对象压成单行 JSON 字符串 |
| 请求体 → URL 参数 | 任意源格式 → query string，方法改为 GET，清掉 body 相关头 |
| 请求体 → multipart | 任意源格式 → `multipart/form-data`，自动生成 boundary 并回写 Content-Type |
| 请求体 → XML | 任意源格式 → 缩进 XML；源本身是 XML 时保留原根节点名，只格式化 |
| 整包 → JSON | 把 method / url / headers / body 展开成 JSON 结构 |
| cURL / Python / Go | 生成可直接运行的调用代码，弹窗里可一键复制 |

编码（Base64 / URL）统一走「加解密」页，转换菜单不再重复放一份。

源类型判断顺序：`Content-Type: multipart/*`（boundary 从头部取，取不到用 body 首行兜底）→ `{` / `[` 开头当 JSON → `<` 开头当 XML → `Content-Type: x-www-form-urlencoded` 或单行 `k=v&k=v` 当表单 → 空 body 时取 URL 参数 → 其余按纯文本处理（纯文本转 JSON 会得到合法的 JSON 字符串）。

multipart 当源时逐段解析，文件段取名下的内容作为字符串（文件名不参与转换）；multipart 当目标时重新生成 boundary 并回写 `Content-Type`，源本身就是 multipart 时保留原始分段（文件名、分段头都不动），只重算 `Content-Length`。纯文本、JSON 数组这类不是键值结构的源也能转 multipart，会自动落到 `data` 字段上（数组每个元素一个同名段）。

编辑器里的换行会被归一成 LF，而 multipart 的分段边界必须是 CRLF，所以解析报文时如果整包只有 LF 且 `Content-Type` 是 multipart，会自动补回 CRLF，保证发出去服务端能正常解析。

空请求体也能转：body 为空且 URL 没有参数时按空对象处理，转 JSON 得到 `{}`、转 XML 得到 `<root/>`、转表单得到空 body、转 URL 参数得到干净 URL，目标格式需要 body 的会一并把方法改成 POST。

同名参数会合并成数组（如 `role=a&role=b` → `"role": ["a","b"]`），再转回表单时会重新展开成两个键；JSON 键顺序按原文保留，不会被字典序打乱。URL 参数转 body 类格式时会把参数从 URL 摘掉并改为 POST，避免两处重复。

### 选中文本右键编码（类似 Yakit）

在任何输入框（请求报文、拦截改包、加解密输入/输出）里选中一段文本，右键弹出原位菜单：

- 上面四个是原生编辑项：剪切 / 复制 / 粘贴 / 全选（带快捷键提示）
- 下面按「编码 / 解码」成对排列，只留四对：URL、Base64、Hex、Unicode

其中 **URL 编码是强制编码**（走 `url.encodeStrict`），每个字节都转成 `%XX`，英文和数字也会被编码，不保留 `-_.~`；**Unicode 转义是全量转义**（`unicodeEncode` 对 ASCII 同样输出 `\uXXXX`，换行/回车/制表符输出 `\n` `\r` `\t`，反斜杠输出 `\\`），所以任意输入都一定有变化，且能和解码严格互逆。

点一下直接**就地替换选中的那段文本**，结果保持选中，可以连续解（例如先 Base64 解码，再 URL 解码）。替换走 `execCommand('insertText')`，所以 Ctrl+Z 还能撤销，请求区改完会自动重新解析报文。没有选中文本时编码项置灰，只留编辑项。

### 插入文件（右键 → 插入文件…）

二进制没法直接粘进文本框，右键菜单里的「插入文件…」专门解决这个：把文件拖进弹窗（或点击选择），工具会在**光标处**插入一个占位符，报文其他内容一个字都不动。

```
POST /api/rpc HTTP/1.1
Host: demo.com
Content-Type: application/x-java-serialized-object
Content-Length: 23

AAAA{{@file:978ac976}}A
```

发送时后端把 `{{@file:id}}` 换成文件真实字节，再按实际长度重算 `Content-Length`（在 `DoRequest` 里、`Build()` 之前完成），所以任意二进制（图片、压缩包、Java 序列化流、含 `\x00` 和非法 UTF-8 的内容）都能原样发出。

行为细节：

- **不构造报文结构**：不加 `multipart` 分段头、不改 `Content-Type`，纯粹把占位符插在光标 / 选区处 —— body 是纯二进制（如 `payload.ser`）、JSON、XML、multipart 都同样适用
- 插入时会顺带把 `Content-Length` 按占位符文本长度同步一下（方便肉眼核对），发送时仍按真实字节重算
- 插入多个文件时每个占位符各占一行，可分别替换
- 文件只存在内存（单文件上限 100MB、总计 512MB，超出按插入顺序淘汰），弹窗里能看到已缓存文件并可「点击重新插入」或「清空缓存」
- 程序重启后缓存清空，旧报文里的占位符会失效，发送时给出「文件占位已失效…请重新拖入文件」的提示，而不是发一个残缺的包

### Intruder —— 爆破

把 Burp 里最常用的 Intruder 搬了过来：一条请求模板 + 一份 payload，批量打出去，按响应差异挑出可疑的那几条。

**1. 圈出爆破位置**：在请求模板里用 `§` 把要替换的地方包起来，框里的原文就是默认值，可以圈多处：

```
POST /login HTTP/1.1
Host: demo.com
Content-Type: application/x-www-form-urlencoded
Content-Length: 30

username=admin&password=§123456§
```

**2. 选 payload**：

| 来源 | 写法 |
| --- | --- |
| 字典 | 一行一个，可直接把 `.txt` / `.csv` 拖进框里，也能从「插入文件」的缓存里导入；勾「去重」自动去掉重复行 |
| 数字区间 | 起始 / 结束两个数字，按原始位宽零填充（`0001` → `0002`） |
| 字符集 | 给定字符 + 最短 / 最长长度穷举，可加固定前后缀（如 `admin` + 枚举 + `@corp.com`） |

**3. 选攻击方式**：

- `sniper`：逐个位置替换、其余位置保持默认值，适合单点爆破（一个密码框）
- `ram`：同一份 payload 同时填进所有位置，适合撞库、多字段同值

**4. 跑**：并发（默认 10，上限 64）、每条之间的延迟、单请求超时可调；连续失败 N 次自动停（`stopAfter`，0 不启用），也可随时手动停。单任务硬上限 20 万条，超过 10 万条要勾「强制开跑」确认一次。

**命中判定**：与模板直发的基线响应对比，可组合使用——状态码变化、响应长度差超过阈值、body 含关键字、body 匹配正则。命中的行会高亮，勾「只看命中」只留这些。

**看报文**：点任意结果行弹出详情，分「请求 / 响应」两段，请求是**实际发出**的报文（`Content-Length` 已按真实 body 重算），可以复制，也可以一键重放；模板丢了（刷新过页面）也能重放。

结果按字典 / 枚举的**原始序号**排序，并发跑完也是字典顺序，不会乱；命中会写进 History，来源标 `intruder`。

[![Intruder：左边模板与结果，右边 payload 与判定](docs/screenshots/intruder.png)](https://raw.githubusercontent.com/funny-kill/GoBurp/main/docs/screenshots/intruder.png)

### Proxy —— 抓包代理

- 一键启动 HTTP/HTTPS 中间人代理（默认 8080，可改端口、可开放局域网）
- **Intercept 拦截**：请求在代理处挂起，可查看、修改、放行或丢弃，改完的包会真的发给目标服务器
- 下半区左右各占一半：「待处理请求」与「编辑并放行」中间的分割条默认在正中，可自由拖动（20%~82%），松开后比例记在浏览器里，下次打开还是这个宽度；双击分割条恢复正中，点中它也能用 `←` `→` 微调
- 列表宽度只由分割条决定，跟数据包多少、URL 多长无关：超长 URL 单行省略，不会把列表撑出横向滚动条
- 拦截关键字过滤：留空拦全部，填 `api.xxx.com,login` 只拦匹配的
- **上游代理 / 代理池**：支持 HTTP、HTTPS、SOCKS4、SOCKS5（含账号密码认证）四种上游协议；「上游」输入框可临时填单条（如 `socks5h://user:pass@192.0.2.10:1080`），留空则走代理池
- 所有流量自动进 History

[![Proxy 拦截：左边待处理请求，右边直接改包放行](docs/screenshots/proxy.png)](https://raw.githubusercontent.com/funny-kill/GoBurp/main/docs/screenshots/proxy.png)

#### 上游代理池

点 Proxy 面板上游行右侧的「代理池」打开管理弹窗，Repeater / Intruder / MCP 等所有出站请求也统一走它。

- **协议**：`http`、`https`、`socks4`（`socks4a` 归为 socks4）、`socks5`（`socks5h` 归为 socks5）；HTTPS / SOCKS5 支持 `user:pass@` 认证
- **单条开关 / 批量开关**：列表里每个代理独立开关；顶部「批量启用 / 批量停用」作用于当前页签（全部 / HTTP / HTTPS / SOCKS4 / SOCKS5）
- **轮换策略**：
  - `rotate` 轮换：用户填次数（默认 5），当前代理发满 N 次请求后自动换下一条启用中的代理，用完一轮从头再来
  - `fixed` 不轮换：固定用当前这条
- **失效自动切换**：代理连接 / 握手失败自动标记失败并切到下一条启用代理（同一代理 30 秒冷却，避免反复撞死代理）；全部停用或不可用时回落直连
- **一键验证 / 删除失效**：点「一键验证」逐个经代理访问测试地址（`www.baidu.com:80` 的 `HEAD` 请求，单代理超时 5 秒、并发 16），验证通过的会清除失效标记，**验证不通过的自动把开关调成关闭**并在状态列标「失效」（鼠标悬停看失败原因）。「删除失效」一键删除当前页签下验证失效的代理（删除前按钮会带上数量，没有失效项时置灰）；验证范围与批量开关一致，跟随当前页签。失效标记持久化在 `upstream_pool.json`，重启后仍可删除
- **导入自动解析**：点「导入」粘贴代理列表，每行一条，自动识别延时与归属地并去重。支持的格式：
  - 纯 `IP:端口`（无前缀时按导入弹窗里选的默认类型，默认 socks5，可改 http / https / socks4）
  - 带协议前缀与凭据：`socks5h://user:pass@192.0.2.10:1080`、`http://192.0.2.10:8080`
  - 前面可带延时（纯整数按纳秒换算成毫秒，如 `544844900` → `545ms`；或直接写 `545ms`）和归属地文本（如 `示例地区 示例运营商`）；表头行与非代理行自动忽略
- 配置持久化在数据目录 `upstream_pool.json`（名单、开关、模式、次数、当前代理），重启后仍在
- 代理池有启用代理时，单条手动上游优先；清空手动上游立即回到代理池

### 断点 —— URL 命中自动替换请求 / 修改响应

类似 HTTPCanary Pro 的断点注入：提前把改好的请求包和响应处理方式存成规则；抓包时代理看到请求的 URL 命中规则，就**自动替换请求报文和/或修改服务端返回的响应**，不停下来等手动改包。比如返回包是 `{'aaa'='200'}`，规则里配置把 `{'aaa'='200'}` 换成 `{'aaa'='0'}`，命中该 URL 的响应正文就会自动变成 `{'aaa'='0'}`。

**用法**

1. 顶部「断点」页，打开总开关「断点注入」
2. 点「＋ 新建规则」，填匹配条件：
   - 请求方法：任意 / GET / POST / PUT / PATCH / DELETE / HEAD / OPTIONS
   - 主机包含（可选，留空=任意主机），如 `api.example.com`
   - URL 路径（含查询串）+ 匹配方式：包含 / 前缀 / 完全相同 / 通配（`*` `?`） / 正则；如 `POST` + 路径包含 `/api/login`
3. 在「替换报文」里写好要替换成的整包请求——可以先在 Repeater 里调通，再点「← 取 Repeater 报文」搬过来，**方法 / 主机包含 / URL 路径 / 匹配方式会按报文首行与 `Host` 头自动填好**（备注名留空也会带上）；如果不改请求、只想改返回包，这里可以留空
4. 在「响应修改」里选择对返回包的处理方式（默认「不修改响应」）：
   - **正文查找替换**：填「查找」与「替换为」，命中后把响应正文里的查找内容全部替换（如 `{'aaa'='200'}` → `{'aaa'='0'}`）；可勾「正则」，替换内容里用 `$1` `$2` 引用分组，替换为留空表示删除
   - **整包替换响应**：写一份完整响应报文（状态行 + 头 + 正文），命中后先转发请求，再把上游返回的响应整包换成它（状态码、响应头、正文都能改）
5. 也可以直接在 **History 页右键一条流量 →「发送到断点」**：自动新建一条未保存规则，并把该请求的报文与匹配条件一起带过去，确认后点「保存规则」即可
6. 保存，Proxy 页启动代理后命中即生效

**行为**

- 多条规则**从上往下匹配，第一条命中的生效**；每条右上角的 `↑` `↓` 调顺序，开关可单独停用某条
- 模板发出前会：裸 LF 统一成 CRLF、按实际 body 重算 `Content-Length`、把 `{{@file:id}}` 换成真实文件字节、统一成 origin-form；**模板没写 `Host` 头时沿用原请求的 Host**（目标主机不变），写了别的 Host 或绝对 URL 就按模板的目标发
- **响应修改**在拿到上游响应后、发回客户端前执行：正文查找替换会自动解 `chunked` 与 `gzip` / `deflate`（改完去掉 `Transfer-Encoding` / 压缩标记并重算 `Content-Length`，其余响应头保留）；整包替换响应同样按实际正文重算 `Content-Length`（`{{@file:id}}` 也支持）；查找不到时原样返回并在备注里说明
- **优先于手动拦截**：命中断点的请求直接替换转发，不会进「待处理请求」队列；没命中的照常走拦截开关与关键字
- 命中的请求在 History 里来源标 `breakpoint`（可筛选），备注是 `断点替换: 规则名` / `断点: 规则名`，改了响应会追加 `响应正文已替换` / `整包响应已替换`；点开能看到**实际发出**的报文和**实际返回**给客户端的响应
- 每条规则记录命中次数与最近命中时间；规则与总开关持久化在数据目录的 `breakpoints.json`，重启后仍在
- **History 右键菜单**：除「发送到断点」外，还能「重发」（按当时实际发出的报文直接再打一次，结果记入 History）和「发送到加解密」（把请求体 / 响应体文本送进加解密页输入区）

### MCP —— 让别的 Agent 直接调用

GoBurp 自带一个 MCP（Model Context Protocol）服务，把发包、加解密、抓包改包做成工具，Claude Code / Cursor / WorkBuddy 这类 Agent 接上去就能直接调用，不用再各写一遍 HTTP 客户端。

- 地址 `http://127.0.0.1:8899/mcp`，协议版本 `2025-06-18` 的 **Streamable HTTP**，无状态、不需要会话，也不提供 SSE 推流与资源订阅
- 只监听 `127.0.0.1`：程序运行期间本机上任何进程都能调用，不对外网开放，关掉程序即失效
- Agent 发出的请求同样记进 History，来源标签为 `mcp`

| 工具 | 作用 |
| --- | --- |
| `goburp_send` | 发原始 HTTP 报文，返回状态码 / 头 / body；自动重算 `Content-Length`，可打 HTTPS |
| `goburp_build` | 由 URL（可带 body）生成请求报文模板 |
| `goburp_parse` | 把报文拆成 method / URL / 头 / body |
| `goburp_convert` | 报文互转：JSON / 表单 / 查询串 / XML / multipart / cURL / Python / Go |
| `goburp_crypto` | 编解码、哈希、HMAC、AES/DES/RC4 加解密、JWT 解析 |
| `goburp_history_list` | 按来源、关键字列出历史请求 |
| `goburp_history_get` | 取某条历史的完整请求与响应 |
| `goburp_proxy_state` | 查代理状态、根证书路径 |
| `goburp_proxy_start` / `goburp_proxy_stop` | 启停 MITM 代理 |
| `goburp_proxy_config` | 开关拦截、设拦截关键字、设单条上游代理 |
| `goburp_proxy_pool` | 管理上游代理池：列出、导入解析、单条开关、批量开关、一键验证（不通过自动停用）、删除失效、轮换模式与次数、删除、清空 |
| `goburp_intercept_list` | 列出被拦下等待处理的请求 |
| `goburp_intercept_resolve` | 改包放行或丢弃 |
| `goburp_files_list` | 列出已插入的文件与 `{{@file:id}}` 占位符 |

接进 Claude Code：

```bash
claude mcp add --transport http goburp http://127.0.0.1:8899/mcp
```

接进 Cursor / VS Code 等支持 `mcp.json` 的客户端：

```json
{
  "mcpServers": {
    "goburp": {
      "type": "http",
      "url": "http://127.0.0.1:8899/mcp"
    }
  }
}
```

不装客户端也能验证（返回工具清单）：

```bash
curl -s -X POST http://127.0.0.1:8899/mcp \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

[![MCP 页：接入地址、接入方式与 15 个工具](docs/screenshots/mcp.png)](https://raw.githubusercontent.com/funny-kill/GoBurp/main/docs/screenshots/mcp.png)

### 页签直达

地址栏支持 `#repeater` / `#intruder` / `#proxy` / `#history` / `#crypto` / `#mcp` / `#breakpoint` 这样的锚点，切换页签时地址栏会跟着变，可以直接收藏某一页。

### 加解密 —— 编解码工具台

顶部「加解密」页签，左边输入、右边输出，`Ctrl + Enter` 执行，支持 `⇄ 交换` 把结果回填到输入区继续套娃。

[![JWT 解析：Header / Payload / Signature 分段展开](docs/screenshots/crypto.png)](https://raw.githubusercontent.com/funny-kill/GoBurp/main/docs/screenshots/crypto.png)

**编码 / 解码**

| 类型 | 说明 |
| --- | --- |
| URL 编码 | 三种：标准 query（空格变 `+`）、Component（空格变 `%20`）、**强制编码**（每个字节都转 `%XX`，字母数字也不放过，绕 WAF 常用） |
| URL 解码 | 兼容 `%XX` 与 `+` |
| Base64 | 标准 / URL-safe 编解码，解码自动兼容缺省 `=` 填充和 `-_` |
| Hex / Base32 | 大写、小写、带空格容错 |
| HTML 实体 | 命名实体与 `&#十进制;` `&#x十六进制;` |
| Unicode 转义 | `\uXXXX`，非 BMP 字符自动拆代理对；解码兼容 `%uXXXX`、`\u{XXXXX}` |
| JSON 转义 | 生成 / 还原 JSON 字符串字面量 |
| 全角化 / 半角化 | ASCII 与全角互转 |
| Gzip + Base64 | 压缩后 Base64，反向解压 |

**哈希（单向）**：MD5、SHA-1、SHA-256、SHA-512、CRC32
**HMAC**：HMAC-MD5 / SHA1 / SHA256（需填密钥）

**对称加密**（密文可输出 Base64 或 Hex）

- AES：CBC / ECB / CTR / GCM，密钥 16/24/32 字节；长度不合规会用 SHA-256 自动派生并提示
- DES / 3DES：CBC
- RC4、XOR：加密解密分开两个操作，可直接回环验证
- IV 留空为全零；AES-GCM 的 nonce 前置在密文里，解密时自动取

**JWT 解析**：拆出 Header / Payload / 签名长度，Header 与 Payload 自动美化（只解码，不校验签名）

### Host 碰撞 —— 连 IP 打指定域名

一个 IP 挂多个虚拟主机时，直接访问 IP 只会拿到默认站，必须带对 Host 头。全部操作都在 Repeater 里完成：

**1. 单个请求：改 Host + 指定连接目标**

- 在报文里把 `Host` 改成目标域名
- 工具栏「连接目标」填 `IP:端口`（如 `10.0.0.1:8080`），TCP 就连这个地址，Host 头保持报文里的域名；留空则照常按 Host 解析
- 点发送，响应直接出来。HTTPS 也支持，SNI 仍按 Host 域名走

**2. 批量碰撞**

点工具栏「碰撞」：

1. 确认连接目标（自动带入 Repeater 里填的），选协议、并发数
2. 粘贴候选域名，一行一个，也支持逗号分隔、`#` 注释
3. 点「开始碰撞」，并发请求后跟原 Host 的响应对比

差异判定：状态码不同、长度相差超过 1/6、或页面标题不同。命中行高亮标「差异」，点右侧「填入」把该 Host 写回报文、保留连接目标并立即重发，右侧就是那个站点的完整响应。

### History

- 按来源（Proxy / Repeater）、URL、状态码过滤
- 点任意一条即带着响应回填到 Repeater
- 「导出项目」：把全部历史（元信息 + 请求 / 响应 / 响应正文原文，二进制不失真）导出为 `goburp-project-日期-时间.json`
- 「导入项目」：选择项目文件导入，或直接把 `.json` 文件拖进 History 页（拖入时有高亮提示）；重复记录自动跳过，导入后可继续点开回填、重发、发送到断点

[![History：来源、方法、URL、状态码、长度、耗时一览](docs/screenshots/history.png)](https://raw.githubusercontent.com/funny-kill/GoBurp/main/docs/screenshots/history.png)

## 抓 HTTPS 的配置

1. Proxy 页点「一键安装到信任区」——把根证书装进当前用户的受信任根证书区（不需要管理员权限）
2. 重启浏览器
3. 系统代理或 SwitchyOmega 指向 `127.0.0.1:8080`
4. 用完把代理关掉；证书可在同一页面点「移除证书」删掉

手动安装（可选）：

```cmd
certutil -user -addstore -f Root "%USERPROFILE%\.goburp\goburp-ca.crt"
```

CA 私钥放在 `%USERPROFILE%\.goburp\goburp-ca.key`（权限 0600）。删掉 `.crt` 和 `.key` 后重启会重新生成一套，需要重新安装。

> 抓 HTTPS 的原理是客户端与 GoBurp 建 TLS（用 GoBurp 现签的证书），GoBurp 再与真实服务器建另一条 TLS。所以证书必须被信任，这是所有 MITM 抓包工具的通用做法，只能抓自己的流量。

## 项目结构

```
main.go      启动入口、内嵌前端资源、自动开浏览器
server.go    JSON API（send / build / parse / convert / crypto / file / proxy / reproxy / intercept / history / ca）
convert.go   报文格式转换（JSON / 表单 / XML / cURL / 脚本 / 编码）
crypto.go    加解密工具台（编码 / 哈希 / HMAC / 对称加密 / JWT）
collide.go    Host 碰撞：字典清洗、标题提取、差异判定
intruder.go   Intruder 爆破：§ 模板切分、payload 展开、并发调度、命中判定
breakpoint.go 断点注入：URL 命中规则 → 替换请求报文 / 修改响应（正文查找替换或整包替换），规则落盘
files.go      插入文件：内存文件缓存、报文占位符 {{@file:id}} 注入
rawhttp.go   原始 HTTP 报文解析、序列化、收发
proxy.go     MITM 代理、拦截队列、请求转发
mcp.go       内置 MCP 服务：把发包 / 加解密 / 抓包做成工具给其他 Agent 调用
ca.go        根证书生成与动态签发叶子证书
store.go     历史记录存储
web/         前端（原生 HTML + CSS + JS，无构建步骤，编译时内嵌进 exe）
docs/        截图（README 用）
run.bat      Windows：编译到 dist\ 并启动
dist/        构建产物（已 gitignore，不提交）
.github/     CI：推 tag 自动编译并挂到 Release
```

## 实现要点

- **报文保真**：收发不走 `net/http` 的 Client，直接 socket 读写字节，请求头顺序、重复头、畸形报文都能原样保留；只有 `Content-Length` 会对齐实际 body 长度。
- **消息边界**：`readMessage` 按 `Content-Length` / `chunked` 精确切分，并识别 `HEAD`、`1xx`、`204`、`304` 这类无 body 的响应，不会卡到超时。
- **代理连接**：每个上游请求独立建连、读完即关；客户端侧按 `Connection` 头和消息边界决定复用还是关闭。
- **前端零依赖**：原生 JS，`go:embed` 打进二进制，改前端后重新 `go build` 即可。
- **MCP 无状态**：`/mcp` 就是一层 JSON-RPC 分发到已有的内部函数，没有引入任何第三方 SDK，也没有会话状态；客户端每次 POST 都是独立的。
- **保序 JSON**：转换没有用 `map[string]any`（会按字典序重排字段），而是用 `json.Decoder` 流式逐 token 构建节点树，键顺序与原文一致。
- **连接目标与 Host 解耦**：`DoRequest` 把 TCP 连接地址（connectTo）和报文里的 `Host` 头分开处理，SNI 仍取 Host 域名，所以 HTTPS 也能「连 IP 打域名」；批量碰撞复用同一条报文，只替换 Host 头，逻辑目标和连接目标始终一致。
- **并发碰撞**：后端用信号量控制并发（默认 8，上限 32），只读响应体前 256KB 提取 `<title>`，跟原 Host 的基线比状态码 / 长度 / 标题。
- **碰撞判定**：每个 Host 单独建连、只读响应头 + 前 256KB，`Accept-Encoding: identity` 避免压缩干扰长度比较；基线用 IP 自身作 Host，与之比对状态码、长度（1/6 容差）和 `<title>`。

## 已知限制

- 仅 HTTP/1.1。TLS ALPN 强制协商 `http/1.1`，HTTP/2 站点会被降级（功能不受影响，但看不到 h2 帧）。
- WebSocket 能拦截和转发握手，升级后的帧不解析。
- 上游代理支持 HTTP / HTTPS / SOCKS4 / SOCKS5（含代理池轮换与失效切换），不支持自动重定向跟随。
- MCP 接口无鉴权：只监听 127.0.0.1，本机进程都能调用，适合本机 Agent，不适合当作对外服务。

## 免责声明

仅用于授权范围内的安全测试和自己系统的调试。抓别人的流量是违法的。

## 许可证

[MIT](LICENSE)。可自由使用、修改、分发，保留版权声明即可。
