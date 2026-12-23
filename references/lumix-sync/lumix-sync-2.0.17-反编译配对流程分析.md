# LUMIX Sync 2.0.17 反编译分析与配对流程文档

## 1. 样本信息与复现方法

### 1.1 APK 样本元数据

| 项目 | 值 |
| --- | --- |
| 文件路径 | `references/lumix-sync/lumix-sync-2-0-17.apk` |
| 包名 | `com.panasonic.jp.lumixsync` |
| 版本 | `versionName=2.0.17` / `versionCode=20017009` |
| SDK 级别 | `minSdk=30` / `targetSdk=35` / `compileSdk=35` |
| SHA-256 | `6986e22f92c9d7a468ee56e948a6e1960128989a8bd90013231b9a27ab10e377` |
| 核心原生库 | `lib/arm64-v8a/libdlnaCore.so`（含 SSDP / UPnP / DLNA 客户端及服务端实现） |

### 1.2 反编译工具与复现命令

本次分析综合使用 `apktool 2.7.0`、`jadx 1.5.1` 及 `nm` / `strings`（分析 `libdlnaCore.so`）：

```sh
# 1. 反汇编 smali、资源与 native 库
apktool d -f references/lumix-sync/lumix-sync-2-0-17.apk -o /tmp/lumix-sync-apktool

# 2. 反编译为 Java 源码
jadx --no-res -j 4 -d /tmp/lumix-sync-jadx references/lumix-sync/lumix-sync-2-0-17.apk

# 3. 提取 libdlnaCore.so 中的 SSDP / UPnP 关键符号与字符串
strings /tmp/lumix-sync-apktool/lib/arm64-v8a/libdlnaCore.so | grep -iE "M-SEARCH|ST:|LOCATION|4D454930|ddd"
```

> 说明：下文代码路径及行号均基于 `jadx 1.5.1` 反编译输出目录 `/tmp/lumix-sync-jadx/sources`。所有结论均为静态代码证据，真实机型与固件行为仍需以实机验证为准。

---

## 2. 配对入口总览

反编译显示，LUMIX Sync 2.0.17 共有 3 条连接/配对入口，但最终均汇入同一套 **HTTP `/cam.cgi` 鉴权与会话流程**：

| 入口方式 | 关键源码位置 | 作用与特点 |
| --- | --- | --- |
| **1. 局域网 / Wi-Fi 直连（SSDP + HTTP `cam.cgi`）** | `com/panasonic/jp/service/a.java`<br>`com/panasonic/jp/service/c.java`<br>`B5/a.java`、`DlnaWrapper.java` | 纯 IP 网络协议，**不依赖蓝牙**；适用于路由器局域网或手机连入相机 AP 热点。这也是 `fnos-lumix-sync` 采用的主路径。 |
| **2. 蓝牙（BLE）配对与唤醒** | `I5/g.java`、`I5/e.java`<br>`BluetoothSettingActivity.java`<br>`com/panasonic/jp/service/a.java` (`d`) | 扫描主服务 UUID `054ac620-3214-11e6-ac0d-0002a5d5c51b`（及子服务 `054ac620-3214-11e6-0001-0002a5d5c51b`、`6b005f20-...`、`a2e506df-...` 等），通过 GATT 绑定、唤醒相机 Wi-Fi 并交换热点凭证；Wi-Fi 建立后仍调用 `service/a.s()` 走 `DDD → req_acc_g → req_acc_e` HTTP 鉴权。 |
| **3. 二维码配对** | `QrCodeReaderMLActivity.java` | 解析二维码中的 `SSID` 与 `PW`/`PASS`（及多行格式 `MDL`、`CRYPT: PLANE\|BASE64\|AES`、`DeviceID`）自动加入相机 Wi-Fi 热点，随后进入与路径 1 相同的 SSDP + HTTP 鉴权流程。 |

---

## 3. Wi-Fi / 局域网完整配对流程（分阶段详解）

```text
[1] 设备发现 (SSDP M-SEARCH / 已知 IP 直连)
       │  ST: urn:schemas-upnp-org:device:MediaServer:1 (MX: 2)
       │  解析 LOCATION 或直连 http://<ip>:60606/Lumix/Server0/ddd
       ▼
[2] 解析 DDD XML & 能力判定 (q5/C2651d + q5/C2650c + u5/c)
       │  校验 manufacturer == "Panasonic"，按 UDN 去重
       │  读取 friendlyName、modelName、X_FirmVersion、X_CamCapability、serviceList
       │
       ├── X_CamCapability 以 "1" 结尾 ──► 加密模式 (d.a.Encrypt)
       │       [3a] GET /cam.cgi?mode=accctrl&type=req_acc_g  (获取 32 位十六进制密钥，仅一次)
       │       [3b] XOR 变换 clientUUID 与原始 deviceName (key==0 回退 0x9032782C)
       │       [3c] 循环轮询 GET /cam.cgi?mode=accctrl&type=req_acc_e&value=<encUUID>&value2=<encName>
       │
       └── 其他情况 ──────────────────────► 旧版明文模式 (d.a.Normal)
               [3'] 循环轮询 GET /cam.cgi?mode=accctrl&type=req_acc&value=<UUID>&value2=<urlEncName>
       ▼
[4] 轮询状态机 (service/a$b.d, 每 1 秒一次，复用同一组参数)
       ├── ok_under_research        ──► 提示用户在相机屏幕确认，1s 后继续轮询
       ├── ok_under_research_no_msg ──► 静默等待处理，1s 后复用同一密钥继续轮询
       ├── 用户取消                 ──► GET /cam.cgi?mode=accctrl&type=req_acc_can&value=<encOrPlainUUID>
       ├── err_user_refused         ──► 相机端用户拒绝，结束
       ├── err_others_requesting    ──► 其他设备正在请求连接，结束
       └── ok,<name>,<mode>,<f3>[,<sessionId>]
               │  按 friendlyName 合并含逗号字段 (B5/a.a0)
               │  若 >=5 字段取 fields[4]（去 \r\n）作为 X-SESSION_ID
               ▼
[5] 配对后握手与保活 (service/a$c + service/c.w + service/c.v)
       ├── (可选/静态相机) setsetting&type=device_name / raw_img_send
       ├── getinfo: capability → allmenu → curmenu → lens
       ├── getstate (带 X-SESSION_ID 校验 <result>ok</result> 与过热标记)
       └── CameraWatchLoop: 定时轮询 getstate 保活与监测掉线（断线后每 5s 重搜重连）
```

### 阶段 1：设备发现与 DDD XML 获取

- **SSDP 搜索**：
  - `DlnaWrapper.java:579-613`（`g(mx, startPort, endPort)`）调用原生 `libdlnaCore.so` 的 `deviceSearch`，固定使用搜索目标：
    ```text
    ST: urn:schemas-upnp-org:device:MediaServer:1
    MAN: "ssdp:discover"
    MX: 2
    HOST: 239.255.255.250:1900
    ```
  - `com/panasonic/jp/service/a.java:172-206`（`C0256a.d()`）在未找到设备时以 1 秒间隔循环重试搜索，并在多组端口（`50000`, `50050`, `49900`, `62000`, `50010`, `50060`）间切换。
  - `libdlnaCore.so` 解析 SSDP `HTTP/1.1 200 OK` 响应中的 `LOCATION:` 头并抓取 DDD XML；在已知 IP 的直连路径（`B5/a.java:832-842` 的 `T()`）中，直接请求 `http://<相机 IP>:60606/Lumix/Server0/ddd`（超时 3000ms，最多重试 5 次）。
- **DDD XML 字段解析（`q5/C2651d.java:86-128`）**：
  - `<root><device>` 下的 `deviceType`、`friendlyName`、`manufacturer`、`modelName`、`modelNumber`、`serialNumber`、`UDN`、`X_AdditionalFunction`、`X_FirmVersion`、`X_CamCategory`、`X_CamCapability`。
  - `<serviceList><service>` 下的 `serviceType`、`serviceId`、`SCPDURL`、`controlURL`、`eventSubURL`。
- **设备筛选与去重**：
  - `u5/c.java:134-152`：要求 `manufacturer` 忽略大小写等于 `Panasonic`，`X_AdditionalFunction` 为 `CPRemoteView`（相机）或 `MovieRemote`（摄像机）。
  - `com/panasonic/jp/service/c.java:702-715`：按 `UDN` 忽略大小写去重。
- **新/旧配对模式判定（`q5/C2650c.java:92-98`）**：
  - `i()` 检查 `X_CamCapability != null && X_CamCapability.endsWith("1")`。
  - 返回 `true` 时走 `d.a.Encrypt`（`req_acc_g` + `req_acc_e`），返回 `false` 时走 `d.a.Normal`（`req_acc`）。

### 阶段 2：客户端身份、密钥获取与参数编码

- **客户端 UUID（`N5/l.y()`、`libdlnaCore.so`）**：
  - 格式固定为 `4D454930-0100-1000-8001-<12位十六进制种子>`，种子由 `dlnaMakeUUIDSeed` 生成并持久化在偏好设置 `Dlna_UUID_Seed`。
  - **关键点**：相机以该客户端 UUID 识别已授权设备，持久化同一 UUID 后再次连接可免去或简化重复确认。
- **客户端设备名（`service/c.java:723-738`）**：
  - 从私有偏好设置 `com.panasonic.jp.lumixsync.privatekey` 读取 `LUMIXSync.Network.Name`，默认 `Build.MODEL`。
  - **重要纠正（与旧版静态笔记的差异）**：
    - `req_acc_e`（加密模式）在 `service/c.java:737` 中传入 `N5/o.b(string, key)` 的是**原始设备名 `string`**，而非 URL 编码后的 `d02`。
    - `req_acc`（旧版明文模式）才使用 `N5/l.d0(string)`（UTF-8 URL 编码，且空格编码为 `%20`、`*` 为 `%2A` 等 RFC 3986 形式）。
    - 连接成功后发送 `mode=setsetting&type=device_name` 时（`service/a.java:339`），同样使用 UTF-8 URL 编码（`+`→`%20`、`*`→`%2A`、`%7E`→`~`）。
- **获取临时密钥 `req_acc_g`（`service/c.java:726-735`、`B5/a.java:844-855`）**：
  - 调用前先清空静态 `X-SESSION_ID`（`m.m("")`）。
  - 请求：`GET /cam.cgi?mode=accctrl&type=req_acc_g`（带 `User-Agent: LUMIX Sync`，不带 `X-SESSION_ID`）。
  - 响应：`ok,<32位十六进制密钥>`（去除 `\r\n` 后按十六进制解析）。
- **加密变换算法 `N5/o.b(String str, int key)`（`N5/o.java:50-75`）**：
  1. 若 `key == 0`，替换为默认密钥 `-1875740628`（无符号 32 位 **`0x9032782C`**）。
  2. 在字符串末尾不断追加字符 `0xFF`，直到长度为 4 的倍数。
  3. 每 4 个字符按大端拼成 32 位无符号整数 `word = (c0<<24)|(c1<<16)|(c2<<8)|c3`。
  4. 与无符号 32 位 `key` 异或：`x = word ^ key`。
  5. 对 `x` 的 4 个字节做字节序反转（大端 ↔ 小端），格式化为 8 位小写十六进制 `%08x` 拼接输出。
- **底层 HTTP 重试策略（`B5/a.java:940-981`、`r5/b.java`、`r5/e.java`、`r5/h.java`）**：
  - 所有 `/cam.cgi` GET 请求统一设置 `User-Agent: LUMIX Sync`，会话非空时设置 `X-SESSION_ID: <session>`；默认连接与读取超时均为 `10000ms`。
  - `B5/a.m()` 对 `mode=accctrl` 请求最多重试 5 次（间隔 1000ms）：
    - 若响应 `Content-Type: text/xml` 且 `<result>` 为 `err_busy` 或 `err_reject`，睡眠 1s 后重试；
    - 若响应 `Content-Type: text/plain`，直接返回逗号分隔响应体。

### 阶段 3：配对轮询、响应规范化与取消

- **请求格式（`B5/n.java:33-139`、`service/c.java:576-590`）**：
  - 加密模式：`GET /cam.cgi?mode=accctrl&type=req_acc_e&value=<encUUID>&value2=<encName>`
  - 旧版模式：`GET /cam.cgi?mode=accctrl&type=req_acc&value=<UUID>&value2=<urlEncName>`
  - 取消请求：`GET /cam.cgi?mode=accctrl&type=req_acc_can&value=<encOrPlainUUID>`
- **轮询循环（`service/a.java:266-300`）**：
  - `u()`（含 `req_acc_g` 与加密）在 `while` 循环**之前只执行一次**。
  - 循环内每秒调用一次 `f()`（发送 `req_acc_e` 或 `req_acc`）；无论返回 `ok_under_research` 还是 `ok_under_research_no_msg`，都**复用同一对 `value`/`value2`** 继续轮询，直到结果改变或用户取消。
  - 若任务被取消，立即调用 `g7.c(str2)` 发送 `req_acc_can` 通知相机退出确认弹窗。
- **含逗号相机名规范化（`B5/a.java:873-899` 的 `a0()`）**：
  - 按 `,` 拆分响应；若至少 4 段且 `fields[1]` 不等于 DDD 中的 `friendlyName`，则向后拼接 `fields[1..i]` 直到忽略大小写匹配 `friendlyName`，再重组为 4 段或 5 段数组：`[status, friendlyName, mode, flag (, sessionId)]`。
- **全部响应状态码与字段语义（`service/a.java:528-584`、`service/c.java:262-272,583-589`）**：

| `fields[0]`（忽略大小写） | 含义与处理 |
| --- | --- |
| `ok` | 配对/鉴权通过。`fields[1]` 为相机名；`fields[2]` 为工作模式（`normal`、`upload`、`upload_bt`、`transfer`）；若 `len >= 5`，取 `fields[4]`（去 `\r\n`）写入全局 `X-SESSION_ID`；若 `len == 4`（旧机型），无会话令牌。 |
| `ok_under_research` | 相机 LCD 正在显示确认对话框，`fields[1]` 为提示信息；通知 UI 后每秒继续轮询。 |
| `ok_under_research_no_msg` | 相机正在处理/等待连接且无提示消息；复用同一密钥每秒继续轮询。 |
| `err_user_refused` | 相机端用户点击了拒绝，终止配对（回调码 `5`）。 |
| `err_others_requesting` | 相机正被其他设备请求连接，终止配对（回调码 `6`）。 |
| `err_param` / `err_reject` / `err_non_support` | 参数错误、拒绝或旧机型不支持 `accctrl`（回调码 `18`）。 |
| `ret_empty`（响应为空） | 连接中断或无响应（回调码 `12`/`15`）。 |

### 阶段 4：配对后握手、保活与自动重连

- **连接初始化（`service/a.java:332-372`、`service/c.java:742-823`）**：
  1. 若为相机设备（`u5/c.i()`），发送 `mode=setsetting&type=device_name&value=<urlEncName>`。
  2. 订阅 UPnP `ConnectionManager` 事件通知（`A()`），睡眠 200ms。
  3. 按 App 偏好发送 `mode=setsetting&type=raw_img_send&value=enable|disable`。
  4. 依次请求 `mode=getinfo&type=capability`、`allmenu`、`curmenu`、`lens`（按需）并校验 `<result>ok</result>`。
  5. 请求 `mode=getstate`（重试 3 次）校验响应及过热状态（`<temperature>high</temperature>` 返回 `hightemp`）。
- **保活监控与断线重连（`service/c.java:275-486`）**：
  - `CameraWatchLoop`（`c.v()`）每隔 1 秒发送 `GET /cam.cgi?mode=getstate`（带 `X-SESSION_ID`）保持相机会话活跃；超时（>30s）或连续失败则判定断线。
  - 断线后进入 `c.y()` 自动重连循环：每 5 秒执行一次 M-SEARCH，按 `UDN` 匹配上次相机，使用同一持久化客户端 UUID 重新执行 `req_acc_g` → `req_acc_e` → `q()` 完成无感重连。
- **同步任务进入回放模式（`A5/a.l()`、`B5/a.n()`、`B5/a.F()`、`B5/a.z()`）**：
  1. 发送 `mode=camcmd&value=playmode`；`err_busy` / `err_reject` 最多重试 5 次，间隔 1 秒；`ok` 或 `wifi_reset` 视为成功。
  2. 随后发送 `mode=getstate` 做状态稳定握手，最多 3 次；`err_busy` 间隔 1 秒重试。不能在 `playmode` 成功后立刻发 `get_content_info`，否则相机从 `cammode=rec` 切换期间可能返回 `err_critical`。
  3. 再轮询 `mode=get_content_info`；`total_content_number` 为 `-1`/`4294967295` 时等待 1 秒重试，`err_db` 视为媒体库不可用。
  4. 媒体库就绪后才执行 UPnP `Browse`；根目录返回 UPnP 701 时应重新执行上述回放就绪流程后重试。

---

## 4. 关键反编译证据索引

| 源码位置（相对于 `/tmp/lumix-sync-jadx/sources`） | 关键职责 |
| --- | --- |
| `com/panasonic/jp/core/dlna/DlnaWrapper.java:579-613` | 封装 `deviceSearch`，指定 `ST: urn:schemas-upnp-org:device:MediaServer:1` |
| `q5/C2651d.java:86-128`、`q5/C2650c.java:92-98` | 解析 DDD XML 及 `X_CamCapability.endsWith("1")` 加密能力判定 |
| `u5/c.java:134-152` | Panasonic 厂商、`CPRemoteView`/`MovieRemote` 设备类型判定 |
| `N5/l.smali:3947,6682`（`d0`, `y`） | 客户端 UUID 构造（`Dlna_UUID_Seed`）与旧版名称 RFC 3986 编码 |
| `N5/o.java:50-75` | `req_acc_e` 异或加密算法及 `key==0 → 0x9032782C` 默认密钥 |
| `B5/a.java:832-899,940-981` | 直连 DDD (`T`)、`req_acc_g` (`U`)、含逗号字段合并 (`a0`)、`accctrl` 重试 (`m`) |
| `B5/m.java`、`r5/b.java:202`、`r5/e.java:40` | HTTP GET `User-Agent: LUMIX Sync`、`X-SESSION_ID` 注入与 SOAP `BrowseCall` |
| `com/panasonic/jp/service/a.java:129-372,528-584` | 搜索重试、配对轮询、响应码分发、取消发送 `req_acc_can`、连接初始化 |
| `com/panasonic/jp/service/c.java:262-486,558-590,720-823` | Session 提取、`CameraWatchLoop` 保活、断线重连、`req_acc_e`/`req_acc` 调度 |
| `I5/g.java`、`QrCodeReaderMLActivity.java` | BLE GATT 唤醒配对与二维码 SSID/PW 解析入口 |

---

## 5. 与当前项目（`fnos-lumix-sync`）对照及补全汇总

对照上述反编译结论，已识别并修复当前项目原配对实现中的 9 项差距（保留纯局域网与只读设计原则，不引入蓝牙，不自动下发 `raw_img_send`；仅在同步/图库进入回放时按 `A5/a.l()` 下发 `playmode`）：

| 编号 | 对比项 | 原实现不足 | 补全修复与对应代码 |
| --- | --- | --- | --- |
| 1 | SSDP 发现与 `LOCATION` | 仅发单次 `ST: ssdp:all`，忽略 `LOCATION:` | 双发 `MediaServer:1` 与 `ssdp:all` 并支持重发；解析并校验同源私网 IP `LOCATION:`（防 SSRF）与 `UDN` 去重（`internal/lumixsync/discovery.go`） |
| 2 | 手动地址直连 | 设置页可填 `cameraAddress`，但 `runPairing` 完全未读取 | 填写 `cameraAddress` 时调用 `ProbeAddress` 直连 DDD 绕过 SSDP，并修复 `Config.Validate()` URL 校验顺序（`internal/lumixsync/discovery.go`、`internal/server/pairing.go`、`internal/server/runtime.go`） |
| 3 | `X_CamCapability` 与旧版协议 | 未解析能力字段，写死只走 `req_acc_e` | 解析 `X_CamCapability`、`X_FirmVersion`、`serviceList`，按能力选择 `req_acc_e` 或旧版 `req_acc`（`internal/lumixsync/discovery.go`、`internal/lumixsync/pairing.go`） |
| 4 | `key == 0` 默认密钥 | 未处理 `0` 密钥回退 | `encodeValue` 中 `key == 0` 时使用 `0x9032782C`（`internal/lumixsync/pairing.go`） |
| 5 | `accctrl` 的 `err_busy` 重试 | 收到 XML `err_busy` 直接失败 | `req_acc_g` 自动退避重试（最多 5 次）；`Poll` 遇 `err_busy` 返回 `pending`（`internal/lumixsync/pairing.go`） |
| 6 | `ok_under_research_no_msg` 密钥复用 | 每次收到 `pending` 置 `pairing = nil` 反复请求 `req_acc_g` | 与官方一致，单次 `req_acc_g` 后全程复用同一组加密参数轮询（`internal/server/pairing.go`） |
| 7 | 状态码细分与 4 字段旧机型 | 大小写敏感、错误统一笼统、4 字段无 session 会报错 | 全部忽略大小写；细分 `ErrUserRefused` / `ErrOthersRequesting` / `ErrPairingRejected`；兼容 5 字段、4 字段（无 session）及 2 字段响应（`internal/lumixsync/pairing.go`、`internal/server/pairing.go`） |
| 8 | 取消配对 `req_acc_can` 与前端按钮 | 取消仅终止 context，未发 `req_acc_can`，前端无取消按钮 | 新增 `Pairing.Cancel()` 发送 `req_acc_can` 关闭相机确认框；前端连接页接入「取消配对」与 1s 快速状态轮询（`internal/lumixsync/pairing.go`、`internal/server/pairing.go`、`internal/server/web/ui/views/connection.js`、`internal/server/web/ui/app.js`） |
| 9 | 配对后只读保活监测 | 配对后 `Connected` 恒为 `false`，无保活心跳 | 新增只读 `mode=getstate` 心跳（每 1s；共享相机 I/O 协调器保证与任务/图库严格串行，媒体流由读循环同步保活；连续失败 3 次标记断线），退出时清理协程（`internal/server/pairing.go`、`internal/server/runtime.go`） |

---

## 6. 尚未在真机确认的事项

- 真实 LUMIX S9 及其他目标机型在路由器局域网 / 相机 AP 模式下 SSDP 广播、实际 `X_CamCapability` 取值与 `req_acc_can` 行为。
- 实机图库浏览是否需要 `playmode` / `raw_img_send`、进程重启后的自动重连机制，以及 fnOS 目标设备上的统一网关与 FPK 安装验收。
