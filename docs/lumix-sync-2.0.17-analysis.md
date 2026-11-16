# LUMIX Sync 2.0.17 静态分析

## 样本和范围

- 样本：`references/lumix-sync-2-0-17.apk`（本地参考文件，不提交）。
- 包名 `com.panasonic.jp.lumixsync`，版本 `2.0.17`，versionCode `20017009`；SHA-256：`6986e22f92c9d7a468ee56e948a6e1960128989a8bd90013231b9a27ab10e377`。
- 使用 apktool 2.5.0 反汇编，临时结果位于 `/tmp/lumix-sync-2-0-17-analysis`。下列文件路径相对于该目录；行号是此工具版本生成的 smali 行号。
- 这只是静态证据，不代表任意机型、固件或连接模式均支持；不能把涉及蓝牙自动发送的控制流程当作纯局域网必经流程。

## 配对与会话

- `smali/B5/a.smali:3820` 请求 `req_acc_g` 并处理逗号分隔的响应；`smali_classes2/com/panasonic/jp/service/c.smali:1777` 根据设备能力选择 `req_acc_e` 或旧版 `req_acc`。参考 Python 实现的是新版路径。
- `smali_classes2/N5/l.smali:124` 有 `Dlna_UUID_Seed`，`smali_classes2/com/panasonic/jp/service/a$c.smali:137` 从配置读取设备名并先做 UTF-8 URL 编码。当前应用使用固定 ASCII 名称，避免对非 ASCII 名称的变换作未经验证的假设。
- `smali_classes2/com/panasonic/jp/service/a$b.smali:165` 对 `ok_under_research`、`ok_under_research_no_msg` 循环，每秒重试；有消息时回调 UI。取消分支调用 `req_acc_can`，这是会改变相机状态的请求，当前项目**没有发送**。
- `smali/B5/a.smali:3974` 按相机名称修正逗号分隔结果；`smali/q5/d.smali:241` 和 `smali/q5/c.smali` 表明该名称来自设备描述的 `friendlyName`。`smali_classes2/com/panasonic/jp/service/a.smali:715` 在规范化后的结果至少有五个字段时取索引 4 作为会话。项目已按此处理，并保留参考脚本两字段响应兼容分支；实际设备格式仍需验证。
- `smali/r5/b.smali:202` 在会话非空时附加 `X-SESSION_ID`；`smali/r5/e.smali:131` 的 HTTP GET 使用 `User-Agent: LUMIX Sync`。不应假设该头用于所有独立网络实现。

## Browse 和资源

- `smali/z5/a.smali:838` 的 `l` 构造 SOAP `BrowseDirectChildren`，请求 `http://<相机地址>:60606/Server0/CDS_control`，带 `pana:X_FromCP` 值 `LumixLink2.0`。循环的起始索引以 50 递增，`RequestedCount` 是总数减起始索引，并非始终固定 50。
- `smali/B5/m.smali:76` 的 `BrowseCall` 使用 POST，`Content-Type: text/xml; charset="utf-8"`、`Accept-Charset: UTF-8`、不带引号的 SOAPAction `urn:schemas-upnp-org:service:ContentDirectory:1#Browse` 和 `User-Agent: Panasonic MIL DLNA CP UPnP/1.0`。这条调用未设置 `X-SESSION_ID`。项目中的离线 Browse 原型现按这条证据修正，尚未接入任务。
- `smali/com/panasonic/jp/core/dlna/DlnaWrapper.smali:600` 还声明通过原生 DLNA 库的浏览路径，并传入 `BrowseDirectChildren`、`LumixLink2.0`。该库的具体行为不能仅凭 Java 包装层断言与上述 HTTP 分支完全一致。
- `smali/A5/a.smali:75` 的相机浏览服务构造时把当前对象 ID 初始化为 `0`；`smali/A5/a.smali:1118` 的浏览入口先通过 `B5/a.n` 发送 `camcmd` 的 `playmode` 值。`smali/B5/n.smali:33` 将其编码为 `mode=camcmd&value=playmode`。这是会改变相机工作状态的命令，已实现独立方法但未由配对或同步自动调用，副作用与设备兼容性需实机确认。该浏览服务的 native DLNA 分支还支持分组过滤和排序，不能假定和自动发送分支的 SOAP 请求完全相同。
- `smali/z5/a.smali:479` 读取 `item` 的 `id` 和 `res` 的 `protocolInfo`。`smali/z5/a.smali:545` 挑选包含 `CAM_ORG`、`CAM_RAW_JPG`、`CAM_RAW`、`CAM_AVC_MP4_ORG`、`CAM_HSP_JPG`、`CAM_HSP_RAW`、`CAM_HSP_RAW_JPG` 或 `CAM_AVC_MP4_4K_ORG` 的资源，提取资源文本 URL，并从 `protocolInfo` 查找 `OriginalFileName`。这些标记的排他性和全部机型语义尚未验证。
- `smali_classes2/com/panasonic/jp/service/ImageAppTotalService$d.smali:415` 调用上述 Browse；其解析器日志名为 `BluetoothAutoSend`，因此这条分支的触发条件和普通手动浏览的关系仍需进一步追踪，不能据此启用任何 BLE 或自动发送操作。

## 下载调用链

- `smali_classes2/com/panasonic/jp/service/ImageAppTotalService.smali:545` 从解析器取资源 URL、对象 ID 和原始文件名，交给 `L5/a`；经 `L5/b` 和 `smali/C5/a.smali:364` 创建 `r5/d`。
- `smali/r5/d.smali:213` 对某些尺寸转换选项设置 `X-CONVERT`；默认完整下载不因这些分支自动设置该头。`smali/r5/e.smali:59` 基于资源 URL 创建 HTTP GET 并设置 `User-Agent: LUMIX Sync`，通用请求层按需加入 `X-SESSION_ID`，`smali/r5/d.smali:390` 从输入流复制到文件。
- 以上没有证明下载 URL 的固定端口、目标网络拓扑或所有重定向行为。项目接入下载前必须校验资源 URL 不离开已发现的相机，并拒绝不安全重定向，继续使用临时文件和不覆盖策略。

## 尚未确认

- 普通浏览分支可见根对象 `0` 和 `playmode` 命令，但纯 Wi-Fi S9 是否需要该命令、其副作用、分组过滤、分页边界及空页行为仍待实机确认。
- 相机 SSDP 广播是否匹配现有发现原型、不同网络模式下的相机可达性、关闭后是否自动重连。
- session 字段的全部分支、失效恢复、JPEG/RAW 对应、下载大小与校验、真实 S9 的响应。
- Sync APK 的 native `libdlnaCore.so` 内仍有未追踪路径；没有相机抓包或实机测试，以上结论不能替代验收。
