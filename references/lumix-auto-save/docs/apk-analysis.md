# LUMIX Sync APK 协议分析

分析对象：`apk/LUMIXSync.apk`

SHA-256：`82b0f2fbf0d0937d309171c8b94496f12579df5b635e30481985d40618feaeea`

## 已确认的新版配对流程

APK 在相机能力字段满足新版条件时使用 `req_acc_e`，否则使用旧版
`req_acc`。S9 2.01 会走新版路径。

1. 请求 `GET /cam.cgi?mode=accctrl&type=req_acc_g`。
2. 将响应的第二个逗号分隔字段按 16 进制解析为 32 位密钥。
3. 构造客户端 ID：

   ```text
   4D454930-0100-1000-8001-<12 位十六进制种子>
   ```

   官方 App 从偏好设置 `Dlna_UUID_Seed` 读取这 12 位种子，因此它是
   客户端标识，不是相机 UDN。
4. 客户端名称使用 App 偏好设置 `LUMIXSync.Network.Name`；没有设置时使用
   Android 设备型号。名称先经 UTF-8 URL 编码。
5. 对客户端 ID 和名称分别进行新版参数变换：

   - 以 `0xFF` 补齐至 4 个字符的倍数；
   - 每 4 个字符以大端组成 32 位整数；
   - 与第 2 步的密钥异或；
   - 对结果字节序反转；
   - 每组输出 8 位小写十六进制。
6. 请求：

   ```text
   GET /cam.cgi?mode=accctrl&type=req_acc_e&value=<客户端 ID 变换值>&value2=<名称变换值>
   ```

   APK 对所有相机 HTTP 请求设置 `User-Agent: LUMIX Sync`。S9 会接受没有该头的
   认证请求，但媒体浏览可能保持 `err_busy`，因此实现必须带上该请求头。

7. `ok_under_research,<消息>,...` 表示相机已生成待确认消息；官方 App 将
   第二字段交给 UI 并每秒重试。`ok_under_research_no_msg,...` 表示没有生成
   待确认消息。

## 与先前探测的差异

此前脚本将相机 UDN 和客户端名直接转十六进制发送，和官方 App 的新版逻辑
不同，因此得到 `ok_under_research_no_msg`，不能据此否定主动拉取方案。

## 当前实现

`scripts/lumix_probe.py` 已实现上述参数变换，并提供两阶段命令：

```bash
python3 scripts/lumix_probe.py --ip <相机 IP> --begin-pairing
# 在相机上确认后：
python3 scripts/lumix_probe.py --ip <相机 IP> --finish-pairing
```

第一步会把短期认证状态保存到 `.lumix/pairing.json`，第二步必须使用同一状态。
实机验证需要相机保持在“等待 App 连接”界面并且 IP 可达。
