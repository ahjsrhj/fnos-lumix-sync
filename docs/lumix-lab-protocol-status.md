# LUMIX Lab 3.1.0 协议静态分析

配对、连接与下载的调用点及当前未完成项见 [`lumix-lab-pairing-download-flow.md`](lumix-lab-pairing-download-flow.md)。

基于用户提供的 Android APK 的 `classes2.dex` 反汇编；样本哈希、证书及复现方法见 [`references/lumix-lab/获取与分析状态.md`](../references/lumix-lab/获取与分析状态.md)。**这是静态证据，不是 S9 实机验证**：型号、固件、连接模式和用户操作可能改变可用流程。

## BLE 发现与连接线索

`H5/j` 的扫描器按服务 UUID `054ac620-3214-11e6-ac0d-0002a5d5c51b` 过滤。`H5/a` 存在下列 UUID 到名称的映射；这些是代码中的标签，不代表已确认每个 characteristic 的读写权限、报文格式、执行顺序或 S9 支持情况。

| 标签 | UUID |
| --- | --- |
| WIFI_SSID | `657edba2-5bc8-42dd-974f-21871d7dbcd1` |
| WIFI_PASSWORD | `42d509f7-f122-4816-92d1-5e402d9453cb` |
| INITIAL_INFORM | `239c7203-922f-43e9-bdf1-6d1fedf6f43f` |
| APP_INFO | `ed8b1352-5aa7-4155-b7c9-521292dd1932` |
| APP_UUID | `bff12e7f-5944-4eb6-a90f-48d8786157ea` |
| ACTION_MODE / ACTION_MODE_RESULT | `7644371c-1ddc-4b16-832f-f07c322e311b` / `6c875728-7636-425e-818a-f1d93a39e075` |
| AP_STATE | `dcba3a74-80bc-4919-8ef4-0c9f99cc20dd` |
| AUTO_TRANSFER_START_CMD | `09b2bddf-452b-48e8-96de-92954f48c21b` |
| AUTO_TRANSFER_START_NOTIFY | `52f8c131-dd62-4e34-9283-3086db261fad` |
| AUTO_TRANSFER_OBJ | `30185b4a-f18f-44c1-9b19-1bf787956185` |
| CER_FINGER_PRINT | `1be8a9e3-178b-46c4-b6b3-43d4a5311fc1` |

应用的数据模型含相机 SSID、密码和蓝牙地址等字段，应视为敏感信息。标签表明可能存在相机 AP 和自动传输控制路径，但**不能由此推断 S9 会加入家庭 Wi-Fi，或可以无人值守唤醒**。

## HTTPS 和认证

`h6/b` 默认基础地址为 `https://192.168.54.1/`；部分调用会根据 Android Wi-Fi DHCP 网关动态替换地址（`I5/c.d`、`Y5/h`），因此此 IP 不应作为所有连接方式的固定值。应用还有 PTP 连接分支，不应假设所有连接都使用 HTTPS。

Retrofit 接口 `h6/a` 将 `auth` 标为 POST，JSON 请求模型字段大小写为 `AppInfo`、`Uuid`、`FriendlyName`。一个调用点使用 `LUMIX LUT Creators APP` 作为 `AppInfo` 的前缀，构造器还追加空格及版本信息；`Uuid` 与友好名由应用状态提供。响应模型包含 `Header.ResponseCode`、`Header.Messages`、`Data.AuthToken`。对于后续带 Authorization 的请求，辅助函数 `util/v.J` 实际拼接的是 **包含两端单引号的** `'<Bearer 和 token>'`，即形如 `'Bearer <token>'`；不要擅自移除引号，仍需实机确认服务端要求。

应用自定义 `X509TrustManager` 的 `checkServerTrusted` 不做链校验，但 `h6/h` 配置的自定义 `HostnameVerifier` 对服务端第一张证书的 DER 计算 SHA-256，并与应用保存的证书指纹比较。存在名为 `CER_FINGER_PRINT` 的 BLE UUID 映射，但本次尚未完整证明指纹的来源和可信绑定流程。实现时应验证配对获得的可信指纹，**不要仅照搬空的信任管理器或关闭 TLS 验证**。

## 媒体接口

以下路径均为 `h6/a` 中的 POST 相对路径；除认证外，相关声明接收 `Authorization`。JSON 请求按代码中的字段名区分大小写。

| 路径 | 静态证据 |
| --- | --- |
| `media/gallery/count` | 相机图库计数接口。 |
| `media/gallery/current-sd` | 调用点构造 `{"CurrentSd":...}`，切换或指定卡槽的具体语义待验证。 |
| `media/gallery/info` | 分页请求包含 `StartIndex`、`Limit`，可选 `Rating`、`Date`。 |
| `media/gallery/thumbnail` | 缩略图接口；二进制响应。 |
| `media/transfer/count` / `media/transfer/info` | 传输列表计数与分页；后者请求含 `StartIndex`、`Limit`。 |
| `media/image` | 获取图像内容；请求体含 `ImageId`、`Type`、`ImageSize`，连拍条件下还有 `BurstId`；可带 `Range: bytes=<起点>-<终点>`。声明的请求 Content-Type 是 `application/octet-stream`，代码传入 JSON 字符串，响应按二进制处理。 |
| `media/transfer/notify` | 请求含 `Value`、`ImageId`；取值含义及是否影响相机状态未验证。 |
| `auto-transfer/get-content-info` | 自动传输内容信息接口；请求和响应语义仍需分析。 |

图库和传输列表响应模型包含 `Data.DataList`、`StartIndex`、`Limit`，条目中包含 `ImageId`、`OriginalFileName`、`Date`、`DateWithMs`、`Size`、`RawSize`、`Type`、`SlotInfo` 等。不要假定 `ImageId` 跨格式化或重启永久稳定；增量同步应结合相机身份、卡槽和文件元数据，在实机验证后确定去重键。`Type`、`ImageSize` 的数字映射、Range 边界及 RAW 对应关系尚未确认。

## 后续验证

1. 在用户授权的 S9 上记录固件、连接模式和操作，先只观察 BLE 广播与只读特征，脱敏记录服务/特征属性及配对流程；不要公开 SSID、密码、令牌、MAC、证书或照片。
2. 跟踪 `CER_FINGER_PRINT` 的获取与校验绑定，确认是否能安全地建立 HTTPS；不要用关闭证书验证作为生产方案。
3. 经配对后逐项验证认证、计数、分页和小范围下载，记录状态码、字段、Range 与错误处理；先不要调用会修改相机状态的通知或自动传输命令。
4. 分别验证相机 AP 与家庭网络实际拓扑、相机休眠/重启后的行为；现有静态证据不足以保证全自动 NAS 同步。

本仓库另有 LUMIX Sync 的旧 `cam.cgi` 研究，参见 [`references/lumix-auto-save/docs/apk-analysis.md`](../references/lumix-auto-save/docs/apk-analysis.md)；它与本样本的 HTTPS 接口是不同证据，兼容性需逐机验证。

## 当前实现边界（2026-11-16）

离线实现已提供可注入 HTTP 客户端、认证/图库/缩略图/完整媒体下载、分页异常检测、只读能力开关和统一错误模型。同步引擎使用保守去重键、0600 JSON 状态库、同目录临时文件及不可覆盖落位；BLE 仅实现服务过滤、连接/发现/断开状态机和脱敏日志。以上均由测试桩验证，不代表 LUMIX S9 实机兼容性。Range、BLE 写入、自动传输、真实任务接入和无人值守网络行为继续保持关闭，直至授权实机完成第 4 节验证。
