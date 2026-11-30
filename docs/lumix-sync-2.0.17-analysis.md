# LUMIX Sync 2.0.17 静态分析

## 样本和范围

- 样本：`references/lumix-sync/lumix-sync-2-0-17.apk`（本地参考文件，不提交）。
- 包名 `com.panasonic.jp.lumixsync`，版本 `2.0.17`，versionCode `20017009`；SHA-256：`6986e22f92c9d7a468ee56e948a6e1960128989a8bd90013231b9a27ab10e377`。
- 使用 `apktool 2.7.0` 反汇编 smali、`jadx 1.5.1` 反编译 Java 源码，并分析 `lib/arm64-v8a/libdlnaCore.so` 符号与字符串。以下类名与行号基于 `jadx 1.5.1` 输出。
- 这只是静态证据，不代表任意机型、固件或连接模式均支持；不能把涉及蓝牙自动发送的控制流程当作纯局域网必经流程。

## 发现与设备描述（SSDP + DDD）

- `com.panasonic.jp.core.dlna.DlnaWrapper.g()` 通过 `libdlnaCore.so` 的 `deviceSearch` 发送 SSDP `M-SEARCH`，搜索目标为 `ST: urn:schemas-upnp-org:device:MediaServer:1`、`MX: 2`；`com.panasonic.jp.service.a$a.d()` 以 1 秒为间隔循环重试搜索直到发现设备或超时。
- `libdlnaCore.so` 解析 SSDP 响应的 `LOCATION` 并拉取 DDD XML；已知 IP 直连时（如 `B5/a.java:832` 的 `T()`），直接请求 `http://<相机 IP>:60606/Lumix/Server0/ddd`。
- `q5/C2651d.java:86-128` 解析 `<root><device>` 下的 `deviceType`、`friendlyName`、`manufacturer`、`modelName`、`modelNumber`、`serialNumber`、`UDN`、`X_AdditionalFunction`、`X_FirmVersion`、`X_CamCategory`、`X_CamCapability` 及 `serviceList`（含 `ContentDirectory` 与 `ConnectionManager` 的 `controlURL`/`eventSubURL`）。
- `u5/c.java:134-152` 校验 `manufacturer` 忽略大小写等于 `Panasonic`，`X_AdditionalFunction` 为 `CPRemoteView` 或 `MovieRemote`，并按 `UDN` 去重（`service/c.java:709`）。
- `q5/C2650c.java:92-98`（`i()`）检查 **`X_CamCapability.endsWith("1")`**，以此决定采用新版加密配对（`req_acc_g` + `req_acc_e`）还是旧版明文配对（`req_acc`）。

## 配对、轮询与会话

- 客户端身份：`N5/l.y()` 构造 `4D454930-0100-1000-8001-<Dlna_UUID_Seed>`（12 位十六进制种子持久化保存）。
- 密钥与参数编码（`com.panasonic.jp.service.c.u()`、`B5/a.java:844`、`N5/o.java:50-75`）：
  - 调用配对前清空旧 `X-SESSION_ID`。
  - **加密路径（`X_CamCapability` 以 `1` 结尾）**：调用 `GET /cam.cgi?mode=accctrl&type=req_acc_g` 获取十六进制 32 位密钥；`N5/o.b()` 若密钥为 `0` 则回退默认密钥 `-1875740628`（`0x9032782C`）。随后用该密钥对客户端 UUID 和**原始设备名**（非 URL 编码）分别按 4 字节 `0xFF` 补齐、大端 32 位异或、字节序反转、输出小写十六进制。
  - **旧版路径（`req_acc`）**：不调用 `req_acc_g`，直接发送明文客户端 UUID 与 `N5/l.d0()`（UTF-8 + RFC 3986 百分号编码，空格为 `%20`）编码后的设备名。
- `B5/a.java:940-981`（`m()`）：所有 `mode=accctrl` 请求（含 `req_acc_g`、`req_acc_e`、`req_acc`、`req_acc_can`）若收到 `Content-Type: text/xml` 且 `<result>` 为 `err_busy` 或 `err_reject`，最多重试 5 次（间隔 1 秒）；收到 `text/plain` 逗号分隔文本则直接返回。
- 轮询与取消（`com.panasonic.jp.service.a$b.d()`，`a.java:248-300`）：
  - **`req_acc_g` 仅在轮询前调用一次**，加密得到的 `value`/`value2` 在整个轮询期间复用（`ok_under_research` 与 `ok_under_research_no_msg` 均每秒复用同一组参数重试，不重新调用 `req_acc_g`）。
  - 用户取消时调用 `service/c.c(str2)` 发送 `GET /cam.cgi?mode=accctrl&type=req_acc_can&value=<encoded_or_plain_uuid>`，关闭相机端确认弹窗。
- 响应规范化与状态码（`B5/a.java:873-899`、`service/a.java:528-584`、`service/c.java:262-272,576-590`）：
  - 所有状态码均忽略大小写比较。
  - `a0()` 按 DDD 中的 `friendlyName` 合并含逗号的相机名称字段。
  - 响应字段格式：`[status, cameraName_or_msg, mode, flag, sessionId]`：
    - `ok`：若至少 5 字段则取 `fields[4]`（去 `\r\n`）作为 `X-SESSION_ID`；若仅 4 字段（旧机型无会话令牌）则不设置 `X-SESSION_ID`；`fields[2]` 表示相机模式（如 `normal`、`upload`、`upload_bt`、`transfer`）。
    - `ok_under_research`：相机端展示确认提示，每秒重试。
    - `ok_under_research_no_msg`：相机端处理中/无消息，每秒复用同一密钥重试。
    - `err_user_refused`：相机端用户拒绝。
    - `err_others_requesting`：相机正被其他设备请求连接。
    - `err_param` / `err_reject` / `err_non_support`：不支持或拒绝。
- `r5/b.java:202` 在会话非空时附加 `X-SESSION_ID`；`r5/e.java:40` 的 HTTP GET 设置 `User-Agent: LUMIX Sync`。

## 配对后握手与保活

- 鉴权通过后，`service/a$c.d()`（`a.java:332-372`）与 `service/c.w()`（`c.java:742-823`）依次执行：
  1. 若为静态相机（`i()`），发送 `mode=setsetting&type=device_name&value=<RFC3986_encoded_name>`。
  2. 订阅 UPnP `ConnectionManager` 事件；按偏好发送 `mode=setsetting&type=raw_img_send&value=enable|disable`。
  3. 请求 `mode=getinfo&type=capability`、`allmenu`、`curmenu`、`lens`（按需），以及 `mode=getstate`（校验 `ok` 与过热 `temperature=high`）。
  4. 启动 `CameraWatchLoop`（`service/c.v()`，`c.java:275-400`），定时轮询 `mode=getstate` 维持相机会话在线并监测断线；掉线后进入 `service/c.y()` 每 5 秒重搜并按相同客户端 UUID 重连。
- 本项目遵循只读与低侵入原则：配对完成后验证 `mode=getstate` 并以低频只读 `mode=getstate` 心跳维持会话与监测离线，不自动发送会修改相机状态的 `raw_img_send` 或 `playmode`。

## 其他配对入口（供对照，本项目不使用）

- **蓝牙（BLE）配对与唤醒**（`I5/g.java`、`BluetoothSettingActivity.java`）：扫描并连接主服务 `054ac620-3214-11e6-ac0d-0002a5d5c51b` 等 GATT 服务完成蓝牙绑定、唤醒相机 Wi-Fi 与凭证交换，建立 Wi-Fi 后仍走 `service/a.s()` 的 HTTP `DDD → req_acc_g → req_acc_e → capability` 流程。
- **二维码配对**（`QrCodeReaderMLActivity.java`）：解析 `SSID` / `PW` / `PASS`（及 `MDL`/`CRYPT: PLANE|BASE64|AES`）加入相机热点，随后仍走上述 SSDP + HTTP `cam.cgi` 配对流程。

## Browse 和资源

- `z5/a.java` 构造 SOAP `BrowseDirectChildren`，请求 `http://<相机地址>:60606/Server0/CDS_control`，带 `pana:X_FromCP` 值 `LumixLink2.0`。
- `B5/m.java:57-122` 的 `BrowseCall` 使用 POST，`Content-Type: text/xml; charset="utf-8"`、`Accept-Charset: UTF-8`、不带引号的 SOAPAction `urn:schemas-upnp-org:service:ContentDirectory:1#Browse` 和 `User-Agent: Panasonic MIL DLNA CP UPnP/1.0`，未设置 `X-SESSION_ID`。
- `A5/a.java` 浏览入口默认对象 ID 为 `0`，并发送 `mode=camcmd&value=playmode`；本项目仅保留独立方法，不由配对或同步自动触发。
- `z5/a.java` 挑选包含 `CAM_ORG`、`CAM_RAW_JPG`、`CAM_RAW`、`CAM_AVC_MP4_ORG`、`CAM_HSP_JPG`、`CAM_HSP_RAW`、`CAM_HSP_RAW_JPG` 或 `CAM_AVC_MP4_4K_ORG` 的资源，并从 `protocolInfo` 提取 `OriginalFileName`。

## 下载调用链

- `ImageAppTotalService.java` 提取资源 URL、对象 ID 与原始文件名，经 `L5/a` → `L5/b` → `C5/a` → `r5/d` 下载；`r5/e.java` 设置 `User-Agent: LUMIX Sync`，`r5/b.java` 在会话非空时附加 `X-SESSION_ID`。
- 本项目下载客户端继续校验资源 URL 不离开已发现的相机、拒绝跳转，并使用临时文件与不覆盖策略。

## 尚未确认（需真机实测）

- 真实 S9 / 其他 LUMIX 机型在纯路由器局域网与相机 AP 模式下的 SSDP 广播行为、`X_CamCapability` 实际取值与 `req_acc_can` 响应。
- 纯 Wi-Fi 同步是否需要手动或自动调用 `playmode`、`raw_img_send`，以及真实图库的容器层级、组合 RAW/JPEG 与下载边界。
- 进程重启后会话恢复策略与 fnOS 目标设备上的安装、统一网关鉴权验收。
