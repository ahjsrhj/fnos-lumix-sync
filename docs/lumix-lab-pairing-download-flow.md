# LUMIX Lab 配对、连接与下载：代码证据

以用户提供的 LUMIX Lab 3.1.0 APK 的 `classes2.dex` 静态反汇编为主；样本哈希和复现方法见 `references/lumix-lab/获取与分析状态.md`。以下路径相对于该文档中 `/tmp/lumix-lab-analysis/smali2`。这是 APK 的静态代码，不是相机实测，也不表示 S9 一定执行所有分支。

## 发现与配对

1. `H5/j.smali` 的扫描器按服务 UUID `054ac620-3214-11e6-ac0d-0002a5d5c51b` 过滤，并通过 Android `connectGatt` 发起 BLE GATT 连接。
2. `H5/d.smali` 的服务发现回调遍历 characteristic，对具有通知属性的 characteristic 调用 `setCharacteristicNotification`，并保存包括 `APP_INFO`、`APP_UUID`、`WIFI_SSID`、`WIFI_PASSWORD`、`INITIAL_INFORM`、`ACTION_MODE` 和 `CER_FINGER_PRINT` 在内的 characteristic。代码中也有 characteristic 读写队列（`H5/j.smali`）。
3. `H5/d.smali` 的 characteristic 读取回调分别处理 Wi-Fi SSID、密码和初始化信息；SSID 被按 UTF-8 解码。这些内容均属敏感数据，不能写入日志或版本库。
4. `z5/s1.smali` 构造一条回调链：`S1 → d2 → c2 → e2 → x1`。其中 `S1` 读取 `INITIAL_INFORM`；`z5/M1.smali` 将其结果保存到设备信息的 `d` 字段，再执行 `d2`。后者读取或生成应用 UUID（无连字符的 32 位十六进制），转换成 16 字节，按 `z5/k2.d/e` 填充、倒序及异或后写入 `APP_UUID`。
5. `c2` 把 `LUMIX LUT Creators APP ` 加版本号写入 32 字节、零填充的 `APP_INFO`；`e2` 将 Android 设备型号编码后写入 UUID `05a797b6-9c2f-4d18-99a7-fa61a3880bfe`。这条回调链出现在特定连接分支，不能据此断言所有设备的首次配对、用户确认或重连分支相同。
6. `z5/x1` 在条件满足时经 `i2` 写入字节 `02` 到 UUID `36f99090-e79b-4060-9ac7-89f3f8bf88d5`；另一分支跳过该写入。其状态影响和前置条件仍需实机确认，不应默认执行。随后 `z5/w1` 发起按顺序读取 Wi-Fi SSID、密码及其他特征的链。
7. `z5/N1` 读取 `CER_FINGER_PRINT`，`z5/M1` 的回调从以冒号分隔的 ASCII 十六进制解析指纹并调用 `setCerFingerPrint`；`h6/d` 将它与 TLS 服务端第一张证书 DER 的 SHA-256 比较。**来源已静态追到 BLE 特征，BLE 连接是否已认证、如何抵抗冒充仍待验证**。
8. `H5/d.onServicesDiscovered` 把 `09b2bddf-452b-48e8-96de-92954f48c21b` 赋给字段 `H5/j.i`；`H5/j.m` 向该字段写入，而 `f5/o`、`f5/b1` 存在分别写入单字节 `02`、`03` 的调用。UUID 映射表将其命名为 `AUTO_TRANSFER_START_CMD`，不能误认为普通配对确认，也不能直接在首次配对时发送这些值。`ACTION_MODE_RESULT` 通知回调会处理首字节，但具体状态机及用户确认语义尚未完整复原。

## 网络连接与 HTTPS 认证

- `h6/b.smali` 包含默认地址 `https://192.168.54.1/`；`I5/c.smali` 等路径会使用网络网关。它是内部网络连接线索，不是要求用户在应用页面输入的固定地址，也不证明相机可自动加入家庭网络。
- `f5/C.smali`、`bean/AuthRequestBean.smali` 和 `h6/a.smali` 定义 `POST auth`，请求字段为 `AppInfo`、`Uuid`、`FriendlyName`。
- `bean/AuthResponseBean$HeaderBean.smali` 定义 `ResponseCode` 为整数、`Messages` 为字符串。`f5/B.smali` 和 `i6/p.smali` 将 `ResponseCode == 200` 且非空 `AuthToken` 视为认证成功，`401` 分支清除令牌。不能只看 HTTP 200 或只看令牌是否存在。
- `h6/f.smali` 和 `h6/h.smali` 显示 App 的自定义 TLS 处理和证书 SHA-256 指纹比较。本项目提供显式传入可信指纹的 TLS 客户端，握手时必须匹配证书指纹；不会自动把未经认证的 BLE 读取结果当作可信来源，默认客户端仍采用系统 TLS 验证。

## 图库与下载

- `h6/a.smali` 声明 `POST media/gallery/count`、`POST media/gallery/info`；分页请求使用 `StartIndex`、`Limit`，响应的 `Data` 包含 `DataList`、`StartIndex`、`Limit`。`GalleryInfoResponseBean$DataBean$DataChild.smali` 包含 `ImageId`、`OriginalFileName`、`Date`、`DateWithMs`、`Size`、`RawSize`、`Type`、`SlotInfo` 等字段。
- `f5/X.smali` 构造缩略图 JSON：`ImageId` 和 `ThumbnailCategory`，调用 `h6/a.h` 的 `POST media/gallery/thumbnail`，请求 Content-Type 为 `application/json`，响应为二进制。连拍分支使用的 `BurstId` 需单独确认。
- `service/LlcService.smali` 构造 `media/image` 请求：`ImageId`、`Type`，连拍时包含 `BurstId`，并按条件加入 `ImageSize`；`h6/a.smali` 声明 Content-Type 为 `application/octet-stream`、响应为二进制，可携带 Range。字段枚举、RAW/JPEG 对应关系及 Range 边界仍需实机确认。
- App 还存在 `media/transfer/notify` 和自动传输相关路径，具有潜在状态影响；本项目当前不调用。

## 当前项目状态与下一步

Go 客户端已修正响应头字段类型、认证成功码和缩略图请求格式；`internal/ble/labcodec.go` 实现静态确认的报文编码、应用信息和指纹解析，并以测试向量验证。`internal/ble/bluez_linux.go` 提供 BlueZ 系统 D-Bus 只读发现、连接、服务枚举和特征读取，已经通过模拟总线测试，但尚未在 fnOS/相机上验证。这些代码不发出 GATT 写入，也不构成端到端相机支持；界面配对按钮保持禁用。同步引擎尚未与配对、连接和真实下载组成任务。

接下来需要继续追踪配对确认、分支条件、通知及异常恢复，并在真实设备上验证 Linux BLE 适配器及完整交互与 BLE 身份绑定。重连还依赖真实相机网络模式及系统蓝牙/Wi-Fi 能力，不能从引用的另一套 LUMIX Sync `cam.cgi` Python 脚本推断。
